package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	apiv1 "github.com/akam1o/arca-router/api/v1"
	grpcclient "github.com/akam1o/arca-router/internal/northbound/grpc"
	"github.com/chzyer/readline"
)

func TestInteractiveCompletionAndHelp(t *testing.T) {
	completer := createCompleter()
	for prefix, want := range map[string]string{
		"show system dat":                       "database",
		"run show configuration | dis":          "display",
		"show configuration | ex":               "except",
		"set system configuration-database max": "max-configurations",
		"commit conf":                           "confirmed",
		"restore configuration man":             "managed",
		"rollback lo":                           "load",
	} {
		line := []rune(prefix)
		suffix, offset := completer.Do(line, len(line))
		if len(suffix) != 1 || strings.TrimSpace(string(line[len(line)-offset:])+string(suffix[0])) != want {
			t.Errorf("completion for %q: %q offset %d", prefix, suffix, offset)
		}
	}
	for _, key := range []rune{'界', '\t', readline.CharCtrlZ} {
		if got, ok := filterInput(key); got != key || ok != (key != readline.CharCtrlZ) {
			t.Errorf("input %q: %q %t", key, got, ok)
		}
	}
	sh := &interactiveShell{client: &fakeInteractiveClient{}, mode: modeOperational}
	for _, tc := range []struct{ cmd, want string }{
		{"help", "Operational mode commands:"}, {"show system ?", "configuration backups"},
		{"show configuration ?", "match <regex>"},
	} {
		if got := commandOutput(t, sh, tc.cmd); !strings.Contains(got, tc.want) || strings.Contains(got, "commit and-quit") {
			t.Errorf("%s: unexpected operational help: %s", tc.cmd, got)
		}
	}
	commandOutput(t, sh, "configure")
	commandOutput(t, sh, "edit system")
	for _, tc := range []struct{ cmd, want string }{
		{"help", "Current edit path: [edit system]"}, {"commit confirmed ?", "default 10"},
		{"rollback load ?", "without changing running configuration"}, {"run show ospf3 ?", "neighbor"},
		{"run show system ?", "database"}, {"run show bgp ?", "summary"}, {"run ping ?", "source: CLI host"},
	} {
		if got := commandOutput(t, sh, tc.cmd); !strings.Contains(got, tc.want) {
			t.Errorf("%s: %s", tc.cmd, got)
		}
	}
}

type operationalDisplayClient struct {
	*fakeInteractiveClient
	prefix string
	asn    uint32
	err    error
}

func (c *operationalDisplayClient) GetOriginValidation(_ context.Context, prefix string, asn uint32) (string, error) {
	c.prefix, c.asn = prefix, asn
	return "invalid", c.err
}

func (c *operationalDisplayClient) GetInterfaces(_ context.Context, name string) ([]grpcclient.InterfaceInfo, error) {
	if name != "ae0" {
		return nil, fmt.Errorf("unexpected interface %q", name)
	}
	return []grpcclient.InterfaceInfo{{Name: name, LACPMembers: map[string]string{"eth2": "down", "eth1": "distributing"}, FilterPackets: map[string]uint64{"out": 0, "in": 4294967296}}}, c.err
}

func TestInteractiveRoutingAndEthernet(t *testing.T) {
	c := &operationalDisplayClient{fakeInteractiveClient: &fakeInteractiveClient{}}
	sh := &interactiveShell{client: c, mode: modeOperational}
	const validation = "show bgp validation 2001:db8::/32"
	for _, tail := range []string{"", " 0", " -1", " 4294967296", " 1 extra"} {
		if err := sh.processCommand(t.Context(), validation+tail); err == nil || c.prefix != "" {
			t.Errorf("malformed request reached RPC: %q", tail)
		}
	}
	if got := commandOutput(t, sh, validation+" 4294967295"); got != "2001:db8::/32 AS4294967295: invalid\n" || c.asn != 4294967295 || c.prefix != "2001:db8::/32" {
		t.Fatal(got)
	}
	c.err = errors.New("unavailable")
	if err := sh.processCommand(t.Context(), validation+" 1"); !errors.Is(err, c.err) {
		t.Fatal(err)
	}
	c.err = nil
	commandOutput(t, sh, "configure")
	commandOutput(t, sh, "edit interfaces")
	before := sh.buildPrompt()
	got := commandOutput(t, sh, "run show interfaces ae0")
	const want = "  LACP member eth1: distributing\n  LACP member eth2: down\n  Filter in: 4294967296 packets\n  Filter out: 0 packets\n"
	if !strings.HasSuffix(got, want) || sh.buildPrompt() != before || sh.mode != modeConfiguration {
		t.Fatalf("run changed mode or lost ordered counters: %s", got)
	}
}

func TestOneShotShowExitCodes(t *testing.T) {
	ctx := t.Context()
	cli := &cliFlags{}
	base := &fakeInteractiveClient{runningText: "set system host-name edge"}
	c := &natDisplayClient{fakeInteractiveClient: base}
	for _, cmd := range []string{
		"configuration", "interfaces", "nat44 pool", "nat64 sessions", "bgp validation 192.0.2.0/24 65000",
		"bgp summary", "bgp neighbor 192.0.2.1 received-routes", "forwarding-path source 192.0.2.1 destination 198.51.100.1",
	} {
		if got := oneShotShow(ctx, c, strings.Fields(cmd), cli); got != ExitSuccess {
			t.Errorf("%q: exit %d", cmd, got)
		}
	}
	for _, cmd := range []string{
		"unknown", "configuration bad", "system database extra", "routing-instances a b", "routes prefix",
		"bgp", "bgp unknown", "bgp neighbors extra", "bgp neighbor", "ospf summary", "ospf3 neighbor extra",
		"bfd status extra", "bfd peer", "route inet bad", "forwarding-path source 192.0.2.1",
	} {
		if got := oneShotShow(ctx, c, strings.Fields(cmd), cli); got != ExitUsageError {
			t.Errorf("%q: exit %d, expected usage error", cmd, got)
		}
	}
	c.err = errors.New("state unavailable")
	base.cosErr = c.err
	for _, cmd := range []string{"class-of-service", "nat44 sessions", "nat64 pool", "configuration rollback 99"} {
		if got := oneShotShow(ctx, c, strings.Fields(cmd), cli); got != ExitOperationError {
			t.Errorf("%q: exit %d, expected operation error", cmd, got)
		}
	}
}

func TestClassOfServiceShapingRates(t *testing.T) {
	c := &fakeInteractiveClient{cosInfo: &grpcclient.ClassOfServiceInfo{TrafficControlProfiles: []grpcclient.ClassOfServiceTrafficControlProfileInfo{
		{Name: "uplink", ShapingRate: 10000000000, SchedulerMap: "queues", EnforcementStatus: "active"},
		{Name: "default"},
	}}}
	sh := &interactiveShell{client: c, mode: modeOperational}
	got := strings.Join(strings.Fields(commandOutput(t, sh, "show class-of-service")), " ")
	if !strings.Contains(got, "uplink 10000000000 queues active") || !strings.Contains(got, "default - - -") {
		t.Fatal(got)
	}
}

// CLI commands write directly to stdout. Keep these tests serial.
func commandOutput(t *testing.T, sh *interactiveShell, line string) string {
	t.Helper()
	out, err := os.CreateTemp(t.TempDir(), "output")
	if err != nil {
		t.Fatal(err)
	}
	original := os.Stdout
	os.Stdout = out
	defer func() { os.Stdout = original }()
	err = sh.processCommand(t.Context(), line)
	if closeErr := out.Close(); closeErr != nil {
		t.Fatal(closeErr)
	}
	if err != nil {
		t.Fatalf("%s: %v", line, err)
	}
	data, err := os.ReadFile(out.Name())
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestCLIFlagParsing(t *testing.T) {
	oldFlags, oldArgs, oldUsage := flag.CommandLine, os.Args, flag.Usage
	defer func() { flag.CommandLine, os.Args, flag.Usage = oldFlags, oldArgs, oldUsage }()
	flag.CommandLine = flag.NewFlagSet("arca", flag.PanicOnError)
	os.Args = []string{"arca", "-socket", "local.sock", "-grpc-address", "localhost:443", "-grpc-ca", "ca.pem",
		"-grpc-server-name", "edge", "-grpc-client-cert", "client.pem", "-grpc-client-key", "key.pem", "show", "system", "database"}
	f := parseFlags()
	if f.grpcSocket != "local.sock" || f.grpcAddress != "localhost:443" || f.grpcCAFile != "ca.pem" ||
		f.grpcServerName != "edge" || f.grpcClientCert != "client.pem" || f.grpcClientKey != "key.pem" ||
		!slices.Equal(flag.Args(), []string{"show", "system", "database"}) {
		t.Fatal("transport flags or command arguments lost")
	}
}

func TestInteractiveEditPaths(t *testing.T) {
	c := &fakeInteractiveClient{}
	sh := &interactiveShell{client: c, mode: modeOperational, hostname: "edge"}
	if sh.buildPrompt() != "edge> " {
		t.Fatal(sh.buildPrompt())
	}
	for _, cmd := range []string{"edit system", "up", "top", "compare", "delete system"} {
		if err := sh.processCommand(t.Context(), cmd); err == nil {
			t.Errorf("accepted %q outside configuration mode", cmd)
		}
	}
	commandOutput(t, sh, "configure")
	if err := sh.processCommand(t.Context(), "edit"); err == nil {
		t.Fatal("empty edit path accepted")
	}
	for _, step := range []struct{ cmd, prompt string }{
		{"edit system", "edge# [edit system] "},
		{"edit configuration-database", "edge# [edit system configuration-database] "},
		{"set max-configurations 5", "edge# [edit system configuration-database] "},
		{"delete max-configurations", "edge# [edit system configuration-database] "},
		{"up", "edge# [edit system] "},
		{"delete host-name", "edge# [edit system] "},
		{"top", "edge# "},
		{"up", "edge# "},
	} {
		commandOutput(t, sh, step.cmd)
		if got := sh.buildPrompt(); got != step.prompt {
			t.Errorf("%s: got %q, want %q", step.cmd, got, step.prompt)
		}
	}
	want := []string{"set system configuration-database max-configurations 5", "delete system configuration-database max-configurations", "delete system host-name"}
	if !slices.Equal(c.editTexts, want) {
		t.Fatalf("edits: %q", c.editTexts)
	}
	if got := commandOutput(t, sh, "compare"); got != "No changes\n" {
		t.Fatal(got)
	}
	c.diffText, c.diffHasChanges = "- set system host-name edge", true
	if got := commandOutput(t, sh, "show compare"); got != c.diffText+"\n" {
		t.Fatal(got)
	}
	c.diffErr = errors.New("diff unavailable")
	if err := sh.processCommand(t.Context(), "compare"); !errors.Is(err, c.diffErr) {
		t.Fatalf("diff error lost: %v", err)
	}
}

func TestInteractiveManagedBackup(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	c := &fakeInteractiveClient{runningText: "set system host-name current\n",
		runningUnredactedText: "set system host-name saved\nset system services snmp community fixture-community\n"}
	sh := &interactiveShell{mode: modeOperational, client: c}
	save := fmt.Sprintf("backup configuration managed %q retain ", dir)
	show := fmt.Sprintf("show system configuration backups %q", dir)
	for _, invalid := range []string{"0", "bad", "-1"} {
		if err := sh.processCommand(t.Context(), save+invalid); err == nil {
			t.Errorf("accepted retention %s", invalid)
		}
	}
	id := strings.TrimSpace(commandOutput(t, sh, save+"1"))
	if !generationName.MatchString(id) || commandOutput(t, sh, show) != id+"\n" {
		t.Fatal("new generation missing from listing")
	}
	if text, err := verifiedGeneration(dir, id); err != nil || !strings.Contains(text, "fixture-community") {
		t.Fatal("backup did not preserve full configuration")
	}
	if got := commandOutput(t, sh, show+" verify "+id); !strings.Contains(got, "checksum and configuration valid") {
		t.Fatal("verification missing")
	}
	diff := commandOutput(t, sh, show+" diff "+id)
	if strings.Contains(diff, "fixture-community") || !strings.Contains(diff, "saved") || !strings.Contains(diff, "current") {
		t.Fatal("backup comparison leaked the community or omitted the hostname change")
	}
	if err := os.WriteFile(filepath.Join(dir, id), []byte("set system host-name corrupted\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, action := range []string{"verify", "diff"} {
		if err := sh.processCommand(t.Context(), show+" "+action+" "+id); err == nil || !strings.Contains(err.Error(), "checksum") {
			t.Errorf("%s: %v", action, err)
		}
	}
}

type natDisplayClient struct {
	*fakeInteractiveClient
	detail bool
	err    error
}

func (c *natDisplayClient) GetNAT44(_ context.Context, detail bool) (*grpcclient.NAT44Info, error) {
	c.detail = detail
	return &grpcclient.NAT44Info{
		SessionLimitPerThread: 512, UdpTimeout: 90, Truncated: true,
		Pool:     []*apiv1.NAT44PoolAddress{{Address: "192.0.2.1", ActiveSessions: 3, Packets: 42, Bytes: 1024}},
		Sessions: []*apiv1.NAT44Session{{Protocol: 17, Inside: "10.0.0.1:80", Outside: "192.0.2.1:81", Remote: "203.0.113.1:82", Packets: 42, Bytes: 1024, IdleSeconds: 8}},
	}, c.err
}

func (c *natDisplayClient) GetNAT64(_ context.Context, detail bool) (*grpcclient.NAT64Info, error) {
	c.detail = detail
	return &grpcclient.NAT64Info{
		UdpTimeout: 60, Truncated: true,
		Pool:     []*apiv1.NAT64PoolAddress{{Address: "192.0.2.2", Bindings: 5, Sessions: 7}},
		Sessions: []*apiv1.NAT64Session{{Protocol: 6, Inside: "[2001:db8::1]:80", Translated: "192.0.2.2:81", RemoteAddress: "203.0.113.2"}},
	}, c.err
}

func TestInteractiveNATViews(t *testing.T) {
	c := &natDisplayClient{fakeInteractiveClient: &fakeInteractiveClient{}}
	sh := &interactiveShell{client: c, mode: modeOperational}
	for _, tc := range []struct {
		command, row string
		detail       bool
	}{
		{"show nat44 pool", "192.0.2.1 3 42 1024", false},
		{"show nat44 sessions", "17 10.0.0.1:80 192.0.2.1:81 203.0.113.1:82 42 1024 8", true},
		{"show nat64 pool", "192.0.2.2 5 7", false},
		{"show nat64 sessions", "6 [2001:db8::1]:80 192.0.2.2:81 203.0.113.2", true},
	} {
		got := strings.Join(strings.Fields(commandOutput(t, sh, tc.command)), " ")
		if c.detail != tc.detail || !strings.Contains(got, tc.row) || strings.Contains(got, "Showing first 256") != tc.detail {
			t.Errorf("%s: %s", tc.command, got)
		}
	}
	c.err = errors.New("state unavailable")
	for _, cmd := range []string{"show nat44", "show nat64"} {
		if err := sh.processCommand(t.Context(), cmd+" pool"); !errors.Is(err, c.err) {
			t.Errorf("%s: %v", cmd, err)
		}
		if err := sh.processCommand(t.Context(), cmd+" unknown"); err == nil || !strings.Contains(err.Error(), "usage") {
			t.Errorf("%s: %v", cmd, err)
		}
	}
	sh.client = c.fakeInteractiveClient
	if commandOutput(t, sh, "show nat44 pool") != "NAT44 disabled\n" || commandOutput(t, sh, "show nat64 pool") != "NAT64 pool not configured\n" {
		t.Fatal("empty NAT state not explained")
	}
}
