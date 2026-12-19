package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"

	grpcclient "github.com/akam1o/arca-router/internal/northbound/grpc"
	"github.com/akam1o/arca-router/internal/privatefile"
)

// Only cached operational RPCs are needed. Never serialize an RPC response,
// free-form issue, error message or command output directly.
type diagnosticClient interface {
	GetHAStatus(context.Context) (*grpcclient.HAStatusInfo, error)
	GetBFDStatus(context.Context) (*grpcclient.BFDStatusInfo, error)
	GetLCPReconciliation(context.Context) (*grpcclient.LCPReconciliationInfo, error)
}

type diagnosticReport struct {
	Schema   string             `json:"schema"`
	Started  time.Time          `json:"started_at"`
	Finished time.Time          `json:"finished_at"`
	CLI      string             `json:"cli_version"`
	Commit   string             `json:"cli_commit"`
	Packages map[string]string  `json:"installed_packages"`
	HA       map[string]any     `json:"ha,omitempty"`
	BFD      map[string]any     `json:"bfd,omitempty"`
	LCP      map[string]any     `json:"lcp,omitempty"`
	Metrics  map[string]float64 `json:"metrics,omitempty"`
	Failures []string           `json:"failed_sections"`
}

func oneShotDiagnostics(ctx context.Context, f *cliFlags, args []string) int {
	const usage = "usage: arca [-socket path] collect diagnostics <path> [metrics-port <port>] (local only)"
	if (len(args) != 2 && len(args) != 4) || args[0] != "diagnostics" || strings.TrimSpace(args[1]) == "" ||
		f.grpcAddress != "" || f.grpcCAFile != "" || f.grpcClientCert != "" || f.grpcClientKey != "" || f.grpcServerName != "" {
		fmt.Fprintln(os.Stderr, usage)
		return ExitUsageError
	}
	var port uint64
	if len(args) == 4 {
		var err error
		port, err = strconv.ParseUint(args[3], 10, 16)
		if args[2] != "metrics-port" || err != nil || port == 0 {
			fmt.Fprintln(os.Stderr, usage)
			return ExitUsageError
		}
	}
	report := diagnosticReport{
		Schema: "arca.diagnostics.v1", Started: time.Now().UTC(), CLI: Version, Commit: Commit,
		Packages: make(map[string]string), Failures: []string{},
	}
	report.packages(ctx)
	client, err := dialGRPC(f)
	if err != nil {
		report.Failures = append(report.Failures, "grpc")
	} else {
		report.operational(ctx, client)
		_ = client.Close()
	}
	if port != 0 {
		report.collectMetrics(ctx, port)
	}
	report.Finished = time.Now().UTC()
	if err := report.save(args[1]); err != nil {
		fmt.Fprintln(os.Stderr, "cannot save diagnostics:", err)
		return ExitOperationError
	}
	if len(report.Failures) != 0 {
		fmt.Fprintf(os.Stderr, "partial diagnostics saved to %s; failed: %s\n", args[1], strings.Join(report.Failures, ", "))
		return ExitOperationError
	}
	fmt.Println("diagnostics saved to", args[1])
	return ExitSuccess
}

func (r *diagnosticReport) save(path string) error {
	data, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	return privatefile.WriteNew(path, "diagnostics", append(data, '\n'))
}

func (r *diagnosticReport) packages(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	for _, name := range []string{"arca-router", "vpp", "frr"} {
		out, err := exec.CommandContext(ctx, "/usr/bin/dpkg-query", "-W", "-f=${db:Status-Status} ${Version}", name).Output()
		fields := strings.Fields(string(out))
		if err != nil || len(fields) != 2 || fields[0] != "installed" {
			r.Failures = append(r.Failures, "package:"+name)
			continue
		}
		r.Packages[name] = fields[1]
	}
}

func diagnosticTime(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	utc := t.UTC()
	return &utc
}

func (r *diagnosticReport) operational(ctx context.Context, client diagnosticClient) {
	query, cancel := context.WithTimeout(ctx, 2*time.Second)
	h, err := client.GetHAStatus(query)
	cancel()
	if err != nil || h == nil {
		r.Failures = append(r.Failures, "ha")
	} else {
		r.HA = map[string]any{
			"configured": h.Configured, "converged": h.Converged, "issues": len(h.Issues),
			"cluster_nodes": h.ClusterNodes, "etcd_sync": h.ClusterEtcdSync, "sync_aligned": h.ClusterSyncAligned,
			"vrrp_configured": h.FRRVRRPConfiguredGroups, "vrrp_observed": h.FRRVRRPObservedGroups,
			"vrrp_active": h.FRRVRRPActiveGroups, "vrrp_error": h.FRRVRRPLastError != "",
			"vrrp_issues": len(h.FRRVRRPIssues), "vrrp_checked_at": diagnosticTime(h.FRRVRRPLastCheck),
		}
	}
	query, cancel = context.WithTimeout(ctx, 2*time.Second)
	b, err := client.GetBFDStatus(query)
	cancel()
	if err != nil || b == nil {
		r.Failures = append(r.Failures, "bfd")
	} else {
		r.BFD = map[string]any{
			"configured": b.ConfiguredPeers, "observed": b.ObservedPeers, "up": b.UpPeers, "down": b.DownPeers,
			"down_events": b.SessionDownEvents, "rx_failures": b.RxFailPackets, "issues": len(b.Issues),
			"error": b.LastError != "", "checked_at": diagnosticTime(b.LastRun),
		}
	}
	query, cancel = context.WithTimeout(ctx, 2*time.Second)
	l, err := client.GetLCPReconciliation(query)
	cancel()
	if err != nil || l == nil {
		r.Failures = append(r.Failures, "lcp")
		return
	}
	watches := map[string]int{"ok": 0, "pending": 0, "mismatch": 0, "unavailable": 0}
	for _, w := range l.RouteWatches {
		state := w.GetState()
		if _, ok := watches[state]; !ok {
			state = "unavailable"
		}
		watches[state]++
	}
	r.LCP = map[string]any{
		"pairs": l.PairCount, "inconsistencies": len(l.Inconsistencies), "error": l.LastError != "",
		"checked_at": diagnosticTime(l.LastRun), "route_watches": watches,
	}
	if n := l.Netlink; n != nil {
		r.LCP["netlink"] = map[string]any{
			"available": n.Available, "last_sample_unix": n.LastSampleUnix,
			"observed_drops": n.ObservedDrops, "last_drop_unix": n.LastDropUnix,
			"replacements": n.Replacements, "last_replacement_unix": n.LastReplacementUnix,
		}
	}
}

var diagnosticMetric = regexp.MustCompile(`^arca_router(d_(up|uptime_seconds)|_config_(version|sync_(etcd_enabled|etcd_healthy|error))|` +
	`_vpp_(process_exits_total|api_timeouts_total|replay_(successes|failures)_total|last_(pid_to_restore|restore_timestamp)_seconds)|` +
	`_frr_vrrp_((master|backup)_transitions_total|last_(master|backup)_transition_timestamp_seconds)|` +
	`_frr_bgp_(configured_peers|established_peers|received_prefixes|available|last_success_timestamp_seconds)\{family="ipv[46]"\})$`)

func (r *diagnosticReport) collectMetrics(ctx context.Context, port uint64) {
	if !r.readMetrics(ctx, port) {
		r.Failures = append(r.Failures, "metrics")
	}
}

func (r *diagnosticReport) readMetrics(ctx context.Context, port uint64) bool {
	// A dedicated transport bypasses environment proxies; never follow redirects.
	client := http.Client{Transport: &http.Transport{DisableKeepAlives: true}, Timeout: 2 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("http://127.0.0.1:%d/metrics", port), nil)
	if err != nil {
		return false
	}
	res, err := client.Do(req)
	if err != nil {
		return false
	}
	if res.StatusCode != http.StatusOK {
		_ = res.Body.Close()
		return false
	}
	const limit = 2 << 20
	data, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	closeErr := res.Body.Close()
	return err == nil && closeErr == nil && len(data) <= limit && r.parseMetrics(string(data))
}

func (r *diagnosticReport) parseMetrics(text string) bool {
	samples := make(map[string]float64)
	for line := range strings.SplitSeq(text, "\n") {
		key, raw, _ := strings.Cut(line, " ")
		if !diagnosticMetric.MatchString(key) {
			continue
		}
		value, err := strconv.ParseFloat(raw, 64)
		if _, dup := samples[key]; dup || err != nil || math.IsInf(value, 0) || math.IsNaN(value) {
			return false
		}
		samples[key] = value
	}
	if samples["arca_routerd_up"] != 1 {
		return false
	}
	r.Metrics = samples
	return true
}
