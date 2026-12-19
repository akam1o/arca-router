package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestGenerationRetentionAndRestore(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	other := filepath.Join(dir, "manual.conf")
	if err := os.WriteFile(other, []byte("manual"), 0600); err != nil {
		t.Fatal(err)
	}
	var last string
	for i, host := range []string{"first", "second", "third"} {
		id, err := saveGeneration(dir, "set system host-name "+host, 2, now.Add(time.Duration(i)*time.Second))
		if err != nil {
			t.Fatal(err)
		}
		last = id
	}
	ids, err := generations(dir)
	if err != nil || len(ids) != 2 || ids[0] != last {
		t.Fatalf("%v %v", ids, err)
	}
	if _, err := os.Stat(other); err != nil {
		t.Fatal(err)
	}
	client := &fakeInteractiveClient{}
	sh := interactiveShell{client: client, mode: modeConfiguration, sessionID: "test"}
	args := []string{"configuration", "managed", dir, last}
	if err := sh.cmdRestore(t.Context(), args); err != nil {
		t.Fatal(err)
	}
	if len(client.replaceTexts) != 1 || client.replaceTexts[0] != "set system host-name third\n" {
		t.Fatal("candidate mismatch")
	}
	if err := os.WriteFile(filepath.Join(dir, last), []byte("set system host-name changed\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := sh.cmdRestore(t.Context(), args); err == nil || len(client.replaceTexts) != 1 {
		t.Fatal("restored damaged generation")
	}
	if _, err := saveGeneration(dir, "set system host-name fourth", 1, now.Add(time.Minute)); err == nil {
		t.Fatal("missing retention warning")
	}
	if _, err := verifiedGeneration(dir, ids[1]); err != nil {
		t.Fatal(err)
	}
}

func TestGenerationRefusals(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	const text = "set system host-name router"
	id, err := saveGeneration(dir, text, 1, now)
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"", "set system services snmp community <redacted>", "bad input"} {
		if _, err := saveGeneration(dir, bad, 1, now.Add(time.Hour)); err == nil {
			t.Fatal("accepted invalid backup")
		}
	}
	if _, err := saveGeneration(dir, text, 1, now); err == nil {
		t.Fatal("timestamp collision")
	}
	if _, err := verifiedGeneration(dir, "../"+id); err == nil {
		t.Fatal("accepted path")
	}
	if err := os.Chmod(dir, 0755); err != nil {
		t.Fatal(err)
	}
	if _, err := verifiedGeneration(dir, id); err == nil {
		t.Fatal("accepted public directory")
	}
}
