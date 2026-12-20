package frr

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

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
