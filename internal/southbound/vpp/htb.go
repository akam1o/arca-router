package vpp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/akam1o/arca-router/pkg/config"
	pkgvpp "github.com/akam1o/arca-router/pkg/vpp"
)

type htbPolicy struct {
	rate, priority, other uint64
	tos                   uint8
}

func htbPlan(p pkgvpp.QoSProfile) htbPolicy {
	switch p.SchedulerMap {
	case config.LinuxHTBEF:
		return htbPolicy{p.ShapingRate, p.ShapingRate / 4, p.ShapingRate / 4, 46 << 2}
	case config.LinuxHTB:
		dscp, _ := strconv.ParseUint(p.PriorityDSCP, 10, 6) // checked by ValidateScheduler
		return htbPolicy{p.ShapingRate, p.PriorityRate, p.DefaultRate, uint8(dscp << 2)}
	}
	return htbPolicy{}
}

// tcPort is the Linux peer of a non-bypassing VPP AF_PACKET interface.
type tcPort string

func (p tcPort) run(ctx context.Context, result any, object, verb, params string) error {
	args := []string{"-j", object, verb, "dev", string(p)}
	args = append(args, strings.Fields(params)...)
	cmd := exec.CommandContext(ctx, "/usr/sbin/tc", args...)
	out, err := cmd.Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return fmt.Errorf("tc %s %s %s: %w: %s", object, verb, p, err, exit.Stderr)
		}
		return err
	}
	if rows, ok := result.(*[]htbClass); ok && strings.HasPrefix(string(out), "class ") {
		return parseTextClasses(string(out), rows)
	}
	if result != nil {
		return json.Unmarshal(out, result)
	}
	return nil
}

var errForeignHTB = errors.New("unexpected Linux traffic control configuration; refusing to replace it")

type htbClass struct {
	Class, Handle, Parent string
	Root                  bool
	Rate, Ceil, Prio      uint64
}

// Debian 12 iproute2 6.1 prints classes as text even with -j.
// Restrict the accepted rates to exact integer multiples of 1 kbit/s
// for all three classes so the formatted units are lossless.
var textHTB = regexp.MustCompile(`^class htb (a7ca:[0-9]+) (root|parent a7ca:1 leaf a7[12]0: prio ([07])) rate ([0-9]+)([KMG])bit ceil ([0-9]+)([KMG])bit `)

func parseTextClasses(text string, rows *[]htbClass) error {
	bytes := func(value, unit string) (uint64, error) {
		n, err := strconv.ParseUint(value, 10, 32)
		return n * map[string]uint64{"K": 125, "M": 125000, "G": 125000000}[unit], err
	}
	for _, line := range strings.Split(strings.TrimSpace(text), "\n") {
		if strings.HasPrefix(line, "class fq_codel a710:") || strings.HasPrefix(line, "class fq_codel a720:") {
			continue
		}
		m := textHTB.FindStringSubmatch(line)
		if m == nil {
			return errForeignHTB
		}
		rate, err := bytes(m[4], m[5])
		if err != nil {
			return err
		}
		ceil, err := bytes(m[6], m[7])
		if err != nil {
			return err
		}
		c := htbClass{Class: "htb", Handle: m[1], Rate: rate, Ceil: ceil, Root: m[2] == "root"}
		if !c.Root {
			c.Parent = "a7ca:1"
			if m[3] == "7" {
				c.Prio = 7
			}
		}
		*rows = append(*rows, c)
	}
	return nil
}

// read checks the tree, not just its handle. Never adopt a foreign root,
// extra class or altered classifier. tc reports rates in bytes/second.
func (p tcPort) read(ctx context.Context, want htbPolicy) (uint64, error) {
	var qdiscs []struct {
		Kind, Handle, Parent string
		Root                 bool
		Options              struct {
			Default                 string
			Limit, Target, Interval int
			ECN                     bool
		}
	}
	if err := p.run(ctx, &qdiscs, "qdisc", "show", ""); err != nil {
		return 0, err
	}
	seen := map[string]bool{}
	for _, q := range qdiscs {
		if q.Kind == "ingress" || q.Kind == "clsact" {
			continue
		}
		if q.Handle == "0:" {
			continue
		}
		switch q.Handle {
		case "a7ca:":
			if !q.Root || q.Kind != "htb" || q.Options.Default != "0x20" {
				return 0, errForeignHTB
			}
		case "a710:", "a720:":
			parent, target, interval := "a7ca:10", 1000, 4000
			if q.Handle == "a720:" {
				parent, target, interval = "a7ca:20", 3000, 8000
			}
			// iproute2 rounds microseconds down by one on some kernels.
			o := q.Options
			if q.Kind != "fq_codel" || q.Parent != parent || o.Limit != 1000 || o.ECN || o.Target < target-1 || o.Target > target || o.Interval < interval-1 || o.Interval > interval {
				return 0, errForeignHTB
			}
		default:
			return 0, errForeignHTB
		}
		seen[q.Handle] = true
	}
	if len(seen) == 0 {
		return 0, nil
	}
	if len(seen) != 3 {
		return 0, errForeignHTB
	}
	var classes []htbClass
	if err := p.run(ctx, &classes, "class", "show", ""); err != nil {
		return 0, err
	}
	var rate uint64
	priorities := map[string]uint64{"a7ca:10": 0, "a7ca:20": 7}
	for _, c := range classes {
		if c.Root && c.Handle == "a7ca:1" {
			rate = c.Rate * 8
		}
	}
	if rate == 0 || rate != want.rate {
		return 0, errForeignHTB
	}
	for _, c := range classes {
		// fq_codel creates transient flow buckets once packets arrive.
		if c.Class == "fq_codel" && (c.Parent == "a710:" || c.Parent == "a720:") {
			continue
		}
		if c.Class != "htb" || c.Ceil != rate/8 {
			return 0, errForeignHTB
		}
		if c.Handle == "a7ca:1" {
			continue
		}
		reserved := want.other
		if c.Handle == "a7ca:10" {
			reserved = want.priority
		}
		if prio, ok := priorities[c.Handle]; !ok || c.Prio != prio || c.Parent != "a7ca:1" || c.Rate != reserved/8 {
			return 0, errForeignHTB
		}
		delete(priorities, c.Handle)
	}
	if len(priorities) != 0 {
		return 0, errForeignHTB
	}
	var filters []struct {
		Protocol, Kind string
		Pref, Chain    int
		Options        *struct {
			ClassID string
			Keys    map[string]any
			Actions []any
		}
	}
	if err := p.run(ctx, &filters, "filter", "show", "parent a7ca:"); err != nil {
		return 0, err
	}
	protocols := map[string]int{"ip": 1, "ipv6": 2}
	for _, f := range filters {
		if f.Kind != "flower" || f.Chain != 0 || f.Pref != protocols[f.Protocol] || f.Pref == 0 {
			return 0, errForeignHTB
		}
		o := f.Options
		if o == nil {
			continue
		} // tc emits a header before each rule.
		if o.ClassID != "a7ca:10" || len(o.Actions) != 0 || len(o.Keys) != 3 || o.Keys["ip_tos"] != float64(want.tos) || o.Keys["ip_tos_mask"] != "fc" {
			return 0, errForeignHTB
		}
		delete(protocols, f.Protocol)
	}
	if len(protocols) != 0 {
		return 0, errForeignHTB
	}
	return rate, nil
}

func (p tcPort) remove(ctx context.Context) error {
	return p.run(ctx, nil, "qdisc", "del", "root handle a7ca:")
}

func (p tcPort) install(ctx context.Context, plan htbPolicy) error {
	rate := plan.rate
	if rate == 0 {
		return nil
	}
	if err := p.run(ctx, nil, "qdisc", "add", "root handle a7ca: htb default 20"); err != nil {
		return err
	}
	bits := func(n uint64) string { return strconv.FormatUint(n, 10) + "bit" }
	child := func(reserved uint64) string {
		return " htb rate " + bits(reserved) + " ceil " + bits(rate) + " quantum 1514 prio "
	}
	match := fmt.Sprintf(" flower skip_hw ip_tos 0x%02x/0xfc classid a7ca:10", plan.tos)
	steps := [][2]string{
		{"class", "parent a7ca: classid a7ca:1 htb rate " + bits(rate)},
		{"class", "parent a7ca:1 classid a7ca:10" + child(plan.priority) + "0"},
		{"class", "parent a7ca:1 classid a7ca:20" + child(plan.other) + "7"},
		{"qdisc", "parent a7ca:10 handle a710: fq_codel limit 1000 target 1ms interval 4ms noecn"},
		{"qdisc", "parent a7ca:20 handle a720: fq_codel limit 1000 target 3ms interval 8ms noecn"},
		{"filter", "parent a7ca: protocol ip pref 1" + match},
		{"filter", "parent a7ca: protocol ipv6 pref 2" + match},
	}
	var err error
	for _, s := range steps {
		if err = p.run(ctx, nil, s[0], "add", s[1]); err != nil {
			break
		}
	}
	if err == nil {
		var got uint64
		got, err = p.read(ctx, plan)
		if err == nil && got != rate {
			err = fmt.Errorf("HTB rate %d, expected %d", got, rate)
		}
	}
	if err != nil {
		restore, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		return errors.Join(err, p.remove(restore))
	}
	return nil
}

func (p tcPort) change(ctx context.Context, old, next htbPolicy, adopt bool) (bool, error) {
	want := old
	if adopt && old.rate == 0 {
		want = next
	}
	live, err := p.read(ctx, want)
	if err != nil {
		return false, err
	}
	if adopt && old.rate == 0 && live == next.rate {
		return false, nil
	}
	if live != old.rate {
		return false, errForeignHTB
	}
	if old.rate != 0 {
		if err := p.remove(ctx); err != nil {
			return false, err
		}
	}
	if err := p.install(ctx, next); err != nil {
		restore, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		return false, errors.Join(err, p.install(restore, old))
	}
	return true, nil
}
