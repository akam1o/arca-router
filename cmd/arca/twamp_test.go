package main

import (
	"strings"
	"testing"
)

func TestTWAMPPathOptions(t *testing.T) {
	const dst = "192.0.2.1:862"
	opts, err := parseTWAMP(strings.Fields(dst + " source 192.0.2.2 alternate " + dst + " alternate-source 192.0.2.3 count 5"))
	if err != nil || opts.rounds != 3 || len(opts.paths) != 2 || opts.paths[1].Count != 5 || opts.paths[1].Source.String() != "192.0.2.3" {
		t.Fatalf("%+v: %v", opts, err)
	}
	for _, args := range []string{
		"", "host:862", dst + " count", dst + " rounds 0", dst + " timeout -1s",
		dst + " source ::1", dst + " alternate-source 192.0.2.3", dst + " alternate " + dst,
		dst + " count 1000 interval 1s", dst + " count 3 count 4", dst + " bogus x",
	} {
		if _, err := parseTWAMP(strings.Fields(args)); err == nil {
			t.Errorf("accepted %q", args)
		}
	}
}
