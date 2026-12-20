package frr

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/akam1o/arca-router/pkg/config"
)

func TestVtyshConcurrentDiagnostics(t *testing.T) {
	const script = `i=0
while [ "$i" -lt 2048 ]; do
    printf 'O'
    printf 'E' >&2
    i=$((i + 1))
done
exit 1`
	out, diagnostics, err := runVtysh(t.Context(), "/bin/sh", "-c", script)
	if err == nil || !bytes.Equal(out, bytes.Repeat([]byte("O"), 2048)) {
		t.Fatalf("expected failure with 2048 stdout bytes, got %d bytes, %v", len(out), err)
	}
	if len(diagnostics) != 4096 || bytes.Count(diagnostics, []byte("O")) != 2048 || bytes.Count(diagnostics, []byte("E")) != 2048 {
		t.Fatalf("incomplete combined diagnostics: %d bytes", len(diagnostics))
	}
}

func TestVtyshOriginRefreshScope(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "vtysh")
	trace := filepath.Join(dir, "trace")
	t.Setenv("TRACE", trace)
	old := vtyshPathCandidates
	vtyshPathCandidates = []string{path}
	t.Cleanup(func() { vtyshPathCandidates = old })
	const fixture = `#!/bin/sh
set -eu
printf 'fixture warning' >&2
case "$*" in
  "-d bgpd -c show rpki prefix-table json")
    echo '{"prefixes":[{"prefix":"192.0.2.0","prefixLenMin":24,"prefixLenMax":24,"asn":65001}]}'
    exit 0 ;;
  "-c show running-config") echo "hostname edge"; exit 0 ;;
  "-c show daemons") echo "zebra bgpd"; exit 0 ;;
  "-c show rpki cache-server json") exit 1 ;;
esac
while test "$#" -gt 0; do
  test "$1" = -c
  echo "$2" >> "$TRACE"
  if test "$2" = "clear bgp ipv4 unicast 192.0.2.1 soft in"; then exit 1; fi
  shift 2
done
`
	if err := os.WriteFile(path, []byte(fixture), 0700); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	if got, err := ShowRunningConfig(ctx); err != nil || got != "hostname edge" {
		t.Fatalf("stderr mixed into configuration: %q, %v", got, err)
	}
	if state, err := OriginValidation(ctx, "192.0.2.0/24", 65001); err != nil || state != "valid" {
		t.Fatalf("origin state: %s, %v", state, err)
	}
	cfg := &Config{BGP: &BGPConfig{IPv6Unicast: true, RPKICache: "127.0.0.1:3323", Neighbors: []BGPNeighbor{
		{IP: "192.0.2.1", SoftReconfigurationInbound: true},
		{IP: "192.0.2.2"},
		{IP: "2001:db8::1", SoftReconfigurationInbound: true},
	}}}
	if err := RefreshOriginPolicies(ctx, cfg); err == nil || !strings.Contains(err.Error(), "192.0.2.1") {
		t.Fatalf("failed peer not identified: %v", err)
	}
	if err := SoftRefreshBGP(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	want := "clear bgp ipv4 unicast 192.0.2.1 soft in\nclear bgp ipv6 unicast 2001:db8::1 soft in\n" +
		"clear bgp ipv4 unicast * soft\nclear bgp ipv6 unicast * soft\n"
	if data, err := os.ReadFile(trace); err != nil || string(data) != want {
		t.Fatalf("refresh scope and continuation after failure: %q, %v", data, err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if err := RefreshOriginPolicies(cancelled, cfg); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled refresh: %v", err)
	}
	r := NewReloader()
	r.ConfigPath = filepath.Join(dir, "frr.conf")
	applier := NewFileApplier(r)
	for want, candidate := range map[string]*Config{
		"RPKI unavailable":  cfg,
		"IS-IS unavailable": {ISIS: &config.ISISConfig{}},
		"LDP unavailable":   {LDP: &config.LDPConfig{}},
	} {
		if err := applier.ApplyConfig(ctx, "hostname new\n", candidate); err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("preflight: got %v, want %q", err, want)
		}
		if _, err := os.Stat(r.ConfigPath); !os.IsNotExist(err) {
			t.Fatal("failed preflight touched the config file")
		}
	}
}

func TestReloaderRecoverySequence(t *testing.T) {
	// Run real file replacement and subprocess handling, but never invoke the
	// machine's FRR tools. Record the config each invocation actually sees.
	const tool = `#!/bin/sh
set -eu
case "$1" in
  --dryrun) test "$2" = --inputfile; action=validate; file=$3 ;;
  --stdout) test "$4" = --reload; action=reload; file=$5 ;;
  -f) action=merge; file=$2 ;;
  -c) test "$2" = "write memory"; echo persist >> "$TRACE"; exit 0 ;;
  *) exit 9 ;;
esac
read -r keyword host < "$file"
test "$keyword" = hostname
echo "$action $host" >> "$TRACE"
case "$FAIL_AT:$action:$host" in
  validate:validate:new|reload:reload:new|both:reload:*) exit 1 ;;
esac
`
	for _, tc := range []struct {
		name, fail, wantErr, final, trace string
	}{
		{"success", "", "", "new", "validate new\nreload new\n"},
		{"invalid", "validate", "validation failed, rolled back", "old", "validate new\nreload old\n"},
		{"reload failed", "reload", "apply failed, rolled back", "old", "validate new\nreload new\nreload old\n"},
		{"rollback failed", "both", "apply failed and rollback failed", "old", "validate new\nreload new\nreload old\n"},
		{"reload absent", "", "", "new", "validate new\nmerge new\npersist\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			trace := filepath.Join(dir, "actions")
			t.Setenv("TRACE", trace)
			t.Setenv("FAIL_AT", tc.fail)
			oldVtysh, oldReload := vtyshPathCandidates, frrReloadScriptPaths
			t.Cleanup(func() { vtyshPathCandidates, frrReloadScriptPaths = oldVtysh, oldReload })
			vtyshPathCandidates = []string{filepath.Join(dir, "vtysh")}
			frrReloadScriptPaths = []string{filepath.Join(dir, "frr-reload.py")}
			if err := os.WriteFile(vtyshPathCandidates[0], []byte(tool), 0700); err != nil {
				t.Fatal(err)
			}
			if tc.name != "reload absent" {
				if err := os.WriteFile(frrReloadScriptPaths[0], []byte(tool), 0700); err != nil {
					t.Fatal(err)
				}
			}
			r := NewReloader()
			r.ConfigPath = filepath.Join(dir, "frr.conf")
			if err := os.WriteFile(r.ConfigPath, []byte("hostname old\n"), 0600); err != nil {
				t.Fatal(err)
			}
			err := r.ApplyConfig(t.Context(), "hostname new\n")
			if tc.wantErr == "" && err != nil || tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)) {
				t.Fatalf("ApplyConfig: %v, want %q", err, tc.wantErr)
			}
			for path, want := range map[string]string{trace: tc.trace, r.ConfigPath: "hostname " + tc.final + "\n"} {
				got, err := os.ReadFile(path)
				if err != nil || string(got) != want {
					t.Errorf("%s: got %q, %v; want %q", path, got, err, want)
				}
			}
		})
	}
}
