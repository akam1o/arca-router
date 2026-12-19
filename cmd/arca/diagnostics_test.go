package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	apiv1 "github.com/akam1o/arca-router/api/v1"
	grpcclient "github.com/akam1o/arca-router/internal/northbound/grpc"
)

type bfdFailure struct{ *fakeInteractiveClient }

func (bfdFailure) GetBFDStatus(context.Context) (*grpcclient.BFDStatusInfo, error) {
	return nil, errors.New("private-value")
}

func TestDiagnosticsPrivatePartialReport(t *testing.T) {
	const secret = "private-value"
	client := &fakeInteractiveClient{
		haInfo: &grpcclient.HAStatusInfo{
			Issues: []string{secret}, FRRVRRPLastError: secret, FRRVRRPLastCheck: time.Unix(100, 0),
		},
		bfdInfo: &grpcclient.BFDStatusInfo{LastError: secret, Peers: []grpcclient.BFDPeerInfo{{Peer: secret}}},
		lcpInfo: &grpcclient.LCPReconciliationInfo{
			Inconsistencies: []string{secret}, PairCount: 2,
			Netlink: &apiv1.RouteNetlinkStatus{ObservedDrops: 5},
			RouteWatches: []*apiv1.RouteWatchStatus{
				{Destination: secret, State: "mismatch", KernelPrefix: secret}, {State: secret},
			},
		},
	}
	var complete diagnosticReport
	complete.operational(t.Context(), client)
	data, err := json.Marshal(complete)
	if err != nil || strings.Contains(string(data), secret) || complete.BFD["error"] != true {
		t.Fatalf("unsafe or incomplete status: %s, %v", data, err)
	}
	var partial diagnosticReport
	partial.operational(t.Context(), bfdFailure{client})
	if strings.Join(partial.Failures, ",") != "bfd" || partial.HA["issues"] != 1 || partial.LCP["pairs"] != 2 {
		t.Fatalf("did not retain independent results: %+v", partial)
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "report.json")
	if err := partial.save(path); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("unexpected mode: %v %v", info, err)
	}
	if err := complete.save(path); !errors.Is(err, os.ErrExist) {
		t.Fatalf("overwrite: %v", err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink("missing", link); err != nil {
		t.Fatal(err)
	}
	if err := complete.save(link); !errors.Is(err, os.ErrExist) {
		t.Fatalf("dangling link: %v", err)
	}
	data, err = os.ReadFile(path)
	if err != nil || !json.Valid(data) || strings.Contains(string(data), secret) ||
		!strings.Contains(string(data), `"observed_drops": 5`) || !strings.Contains(string(data), `"mismatch": 1`) {
		t.Fatalf("unexpected export: %s %v", data, err)
	}
}

func TestDiagnosticMetricsAllowlist(t *testing.T) {
	const up = "arca_routerd_up 1\n"
	var report diagnosticReport
	if !report.parseMetrics(up+`# HELP arca_router_config_version private-value
arca_router_vpp_last_pid_to_restore_seconds 0.125
arca_router_frr_bgp_received_prefixes{family="ipv4"} 0
arca_router_frr_bgp_received_prefixes{family="private-value"} 4
arca_router_vpp_replay_failures_total{description="private-value"} 1
arca_router_route_watch_state{destination="private-value",state="ok"} 1
arca_router_private_value 1
`) || len(report.Metrics) != 3 || report.Metrics["arca_router_vpp_last_pid_to_restore_seconds"] != 0.125 {
		t.Fatalf("unexpected metric set: %+v", report.Metrics)
	}
	if _, ok := report.Metrics[`arca_router_frr_bgp_received_prefixes{family="ipv4"}`]; !ok {
		t.Fatal("zero prefixes omitted")
	}
	for _, invalid := range []string{"", up + up, up + "arca_router_config_version NaN", up + "arca_router_config_version +Inf", up + "arca_router_config_version private-value"} {
		var bad diagnosticReport
		if bad.parseMetrics(invalid) || bad.Metrics != nil {
			t.Fatal("accepted invalid sample")
		}
	}
}

func TestDiagnosticsRejectRedirectAndOversize(t *testing.T) {
	for _, mode := range []string{"redirect", "large", "valid"} {
		t.Run(mode, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/metrics" || r.Method != http.MethodGet {
					t.Error("unexpected request")
				}
				switch mode {
				case "redirect":
					http.Redirect(w, r, "/other", http.StatusFound)
				case "large":
					// The client can close early when it reaches the response limit.
					_, _ = fmt.Fprint(w, "arca_routerd_up 1\n#", strings.Repeat("x", 2<<20))
				default:
					if _, err := fmt.Fprint(w, "arca_routerd_up 1\n"); err != nil {
						t.Error(err)
					}
				}
			}))
			defer server.Close()
			var report diagnosticReport
			report.collectMetrics(t.Context(), uint64(server.Listener.Addr().(*net.TCPAddr).Port))
			if (len(report.Failures) == 0) != (mode == "valid") || (report.Metrics != nil) != (mode == "valid") {
				t.Fatalf("unexpected report: %+v", report)
			}
		})
	}
}

func TestDiagnosticsUsage(t *testing.T) {
	for _, args := range [][]string{{"collect"}, {"collect", "diagnostics"}, {"collect", "diagnostics", "path", "metrics-port", "65536"}, {"collect", "diagnostics", "path", "metrics-port", "0"}, {"collect", "diagnostics", "path", "url", "http://example.com"}} {
		if got := runOneShotCommand(t.Context(), &cliFlags{}, args); got != ExitUsageError {
			t.Fatalf("accepted %v", args)
		}
	}
	if got := runOneShotCommand(t.Context(), &cliFlags{grpcAddress: "example.com:443"}, []string{"collect", "diagnostics", "path"}); got != ExitUsageError {
		t.Fatal("mixed local and remote sources")
	}
}
