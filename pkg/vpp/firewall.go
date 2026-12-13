package vpp

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"math"
	"slices"
	"strconv"
	"time"

	"github.com/akam1o/arca-router/pkg/config"
	"github.com/akam1o/arca-router/pkg/vpp/binapi/acl"
	"github.com/akam1o/arca-router/pkg/vpp/binapi/acl_types"
	it "github.com/akam1o/arca-router/pkg/vpp/binapi/interface_types"
	"github.com/akam1o/arca-router/pkg/vpp/binapi/ip_types"
	"go.fd.io/govpp/adapter"
	"go.fd.io/govpp/adapter/statsclient"
)

// Each direction gets one ACL. VPP implicitly denies unmatched packets
// across both IP families, so explicitly permit any unfiltered family.
type FilterPolicy struct {
	Name        string
	Terms       []config.FilterTerm
	Flow        []config.FilterTerm
	RecoverFlow bool
}
type Filters [2][2]FilterPolicy // input/output, inet/inet6
type AppliedFilter struct {
	Offset    map[string]uint64
	Index     uint32
	Labels    []string
	Direction int
	Adopted   bool
}
type FirewallClient interface {
	SetFilters(context.Context, uint32, string, Filters, Filters) ([]AppliedFilter, error)
	FilterCounters([]AppliedFilter) (map[string]uint64, error)
}

type compiledACL struct {
	tag    string
	rules  []acl_types.ACLRule
	labels []string
}

func compileACL(name string, dir int, policies [2]FilterPolicy) (compiledACL, error) {
	var result compiledACL
	if policies[0].Name == "" && policies[1].Name == "" {
		return result, nil
	}
	direction := []string{"input", "output"}[dir]
	for i, p := range policies {
		family := []string{"inet", "inet6"}[i]
		anyPrefix := []string{"0.0.0.0/0", "::/0"}[i]
		fallback := config.FilterTerm{Name: "default", Action: "discard"}
		if p.Name == "" {
			fallback.Action = "accept"
		}
		for j, t := range append(slices.Concat(p.Flow, p.Terms), fallback) {
			if j < len(p.Flow) && (dir != 0 || i != 0 || t.Action != "discard") {
				return result, fmt.Errorf("invalid FlowSpec ACL")
			}
			if err := t.Validate(family); err != nil {
				return result, err
			}
			if t.Source == "" {
				t.Source = anyPrefix
			}
			if t.Destination == "" {
				t.Destination = anyPrefix
			}
			src, err := ip_types.ParsePrefix(t.Source)
			if err != nil {
				return result, err
			}
			dst, err := ip_types.ParsePrefix(t.Destination)
			if err != nil {
				return result, err
			}
			rule := acl_types.ACLRule{SrcPrefix: src, DstPrefix: dst, Proto: map[string]ip_types.IPProto{"tcp": 6, "udp": 17, "icmp": 1, "icmp6": 58}[t.Protocol], SrcportOrIcmptypeLast: 65535, DstportOrIcmpcodeLast: 65535}
			if t.Action == "accept" {
				rule.IsPermit = acl_types.ACL_ACTION_API_PERMIT
			}
			if t.SourcePort != "" {
				n, _ := strconv.ParseUint(t.SourcePort, 10, 16)
				rule.SrcportOrIcmptypeFirst, rule.SrcportOrIcmptypeLast = uint16(n), uint16(n)
			}
			if t.DestinationPort != "" {
				n, _ := strconv.ParseUint(t.DestinationPort, 10, 16)
				rule.DstportOrIcmpcodeFirst, rule.DstportOrIcmpcodeLast = uint16(n), uint16(n)
			}
			label := ""
			if j < len(p.Flow) {
				label = "input/inet/@flowspec/" + t.Name
			} else if j < len(p.Flow)+len(p.Terms) {
				label = direction + "/" + family + "/" + p.Name + "/" + t.Name
			}
			result.labels = append(result.labels, label)
			result.rules = append(result.rules, rule)
		}
	}
	result.tag = fmt.Sprintf("arca:%x", sha256.Sum256([]byte(fmt.Sprintf("%s/%d/%v/%v", name, dir, result.rules, result.labels))))[:45]
	if len(policies[0].Flow) > 0 {
		result.tag = flowTag(name, result.rules)
	}
	return result, nil
}

func flowTag(name string, rules []acl_types.ACLRule) string {
	return fmt.Sprintf("arca-fs:%x", sha256.Sum256([]byte(fmt.Sprintf("%s/%v", name, rules))))[:48]
}

// On daemon restart only retire a verifiable overlay above the exact
// configured static ACL. An unrelated binding must still block adoption.
func recoverableFlow(name, tag string, rules, static []acl_types.ACLRule) bool {
	n := len(rules) - len(static)
	if n <= 0 || len(static) == 0 || tag != flowTag(name, rules) || !slices.Equal(rules[n:], static) {
		return false
	}
	for _, r := range rules[:n] {
		if r.IsPermit != 0 || r.DstPrefix.Address.Af != ip_types.ADDRESS_IP4 {
			return false
		}
	}
	return true
}

func aclBindings(ctx context.Context, svc acl.RPCService, idx uint32) ([2]uint32, error) {
	indices := [2]uint32{math.MaxUint32, math.MaxUint32}
	stream, err := svc.ACLInterfaceListDump(ctx, &acl.ACLInterfaceListDump{SwIfIndex: it.InterfaceIndex(idx)})
	if err != nil {
		return indices, err
	}
	for {
		row, err := stream.Recv()
		if err == io.EOF {
			return indices, nil
		}
		if err != nil {
			return indices, err
		}
		if uint32(row.SwIfIndex) != idx {
			continue
		}
		n := int(row.NInput)
		if n > 1 || n > len(row.Acls) || len(row.Acls)-n > 1 {
			return indices, fmt.Errorf("unexpected ACL list on interface %d", idx)
		}
		if n == 1 {
			indices[0] = row.Acls[0]
		}
		if len(row.Acls) > n {
			indices[1] = row.Acls[n]
		}
	}
}

func (c *govppClient) SetFilters(ctx context.Context, idx uint32, name string, old, next Filters) ([]AppliedFilter, error) {
	svc := acl.NewServiceClient(c.conn)
	current, err := aclBindings(ctx, svc, idx)
	if err != nil {
		return nil, err
	}
	var want [2]compiledACL
	var keep [2]bool
	for d, id := range current {
		want[d], err = compileACL(name, d, next[d])
		if err != nil {
			return nil, err
		}
		before, err := compileACL(name, d, old[d])
		if err != nil {
			return nil, err
		}
		if id == math.MaxUint32 {
			if before.tag != "" {
				return nil, fmt.Errorf("missing managed ACL on %s", name)
			}
			continue
		}
		dump, err := svc.ACLDump(ctx, &acl.ACLDump{ACLIndex: id})
		if err != nil {
			return nil, err
		}
		row, err := dump.Recv()
		if err != nil {
			return nil, err
		}
		if _, err := dump.Recv(); err != io.EOF {
			return nil, fmt.Errorf("incomplete ACL dump for %s: %v", name, err)
		}
		keep[d] = row.Tag == want[d].tag && want[d].tag != "" && slices.Equal(row.R, want[d].rules)
		if d == 0 && next[0][0].RecoverFlow && before.tag == "" && recoverableFlow(name, row.Tag, row.R, want[d].rules) {
			continue
		}
		if !keep[d] && (before.tag == "" || row.Tag != before.tag || !slices.Equal(row.R, before.rules)) {
			return nil, fmt.Errorf("foreign ACL %d on %s", id, name)
		}
	}
	if _, err = svc.ACLStatsIntfCountersEnable(ctx, &acl.ACLStatsIntfCountersEnable{Enable: true}); err != nil {
		return nil, err
	}
	var created []uint32
	cleanup := func(ids []uint32) error {
		var result error
		for _, id := range ids {
			_, e := svc.ACLDel(context.WithoutCancel(ctx), &acl.ACLDel{ACLIndex: id})
			result = errors.Join(result, e)
		}
		return result
	}
	list := &acl.ACLInterfaceSetACLList{SwIfIndex: it.InterfaceIndex(idx)}
	// A non-nil result indicates the binding was committed, even if
	// subsequent retirement of an unused ACL fails.
	installed := make([]AppliedFilter, 0, 2)
	var retired []uint32
	for d, w := range want {
		id := current[d]
		if !keep[d] && id != math.MaxUint32 {
			retired = append(retired, id)
		}
		if w.tag == "" {
			continue
		}
		if !keep[d] {
			reply, e := svc.ACLAddReplace(ctx, &acl.ACLAddReplace{ACLIndex: math.MaxUint32, Tag: w.tag, R: w.rules, Count: uint32(len(w.rules))})
			if e != nil {
				return nil, errors.Join(e, cleanup(created))
			}
			id = reply.ACLIndex
			created = append(created, id)
		}
		list.Acls = append(list.Acls, id)
		list.Count++
		if d == 0 {
			list.NInput = 1
		}
		installed = append(installed, AppliedFilter{Index: id, Labels: w.labels, Direction: d, Adopted: keep[d]})
	}
	if len(created)+len(retired) > 0 {
		if _, err = svc.ACLInterfaceSetACLList(ctx, list); err != nil {
			return nil, errors.Join(err, cleanup(created))
		}
	}
	return installed, cleanup(retired)
}

func (c *govppClient) FilterCounters(filters []AppliedFilter) (map[string]uint64, error) {
	client := statsclient.NewStatsClient(c.statsSocketPath, statsclient.SetSocketRetryTimeout(time.Second))
	if err := client.Connect(); err != nil {
		return nil, err
	}
	defer func() { _ = client.Disconnect() }()
	result := map[string]uint64{}
	for _, filter := range filters {
		rows, err := client.DumpStats(fmt.Sprintf("^/acl/%d/matches$", filter.Index))
		if err != nil {
			return nil, err
		}
		if len(rows) != 1 {
			return nil, fmt.Errorf("missing ACL %d stats", filter.Index)
		}
		stats, ok := rows[0].Data.(adapter.CombinedCounterStat)
		if !ok {
			return nil, fmt.Errorf("unexpected ACL stats type %T", rows[0].Data)
		}
		for i, label := range filter.Labels {
			if label == "" {
				continue
			}
			result[label] = filter.Offset[label]
			for _, worker := range stats {
				if i < len(worker) {
					result[label] += worker[i].Packets()
				}
			}
		}
	}
	return result, nil
}
