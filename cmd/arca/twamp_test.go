package main

import (
	"fmt"
	"net"
	"strings"
	"testing"
	"time"
)

func TestInteractiveTWAMPRecommendation(t *testing.T) {
	listen := func() *net.UDPConn {
		t.Helper()
		conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = conn.Close() })
		return conn
	}
	primary, alternate := listen(), listen()
	if err := primary.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		for range 2 {
			var request [256]byte
			n, peer, err := primary.ReadFromUDP(request[:])
			if err != nil {
				done <- err
				return
			}
			if n != 41 {
				done <- fmt.Errorf("unexpected TWAMP length %d", n)
				return
			}
			var reply [41]byte
			reply[13] = 1
			copy(reply[24:], request[:14])
			if _, err := primary.WriteToUDP(reply[:], peer); err != nil {
				done <- err
				return
			}
		}
		done <- nil
	}()
	// Keep the alternate socket open without responding to simulate loss.
	cmd := fmt.Sprintf("monitor twamp %s alternate %s count 2 interval 10ms timeout 500ms rounds 1", primary.LocalAddr(), alternate.LocalAddr())
	sh := &interactiveShell{mode: modeOperational}
	got := commandOutput(t, sh, cmd)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Round 1 primary " + primary.LocalAddr().String() + " received 2/2 loss 0.00% RTT", " jitter ", "Round 1 alternate " + alternate.LocalAddr().String() + " received 0/2 loss 100.00%", "Recommendation: primary"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in %q", want, got)
		}
	}
	sh.mode = modeConfiguration
	if err := sh.processCommand(t.Context(), cmd); err == nil {
		t.Fatal("monitor accepted in configuration mode")
	}
}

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
