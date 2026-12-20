package main

import (
	"encoding/hex"
	"net"
	"net/netip"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/akam1o/arca-router/internal/ipfix"
)

func TestTopTalkersWindow(t *testing.T) {
	ctx := t.Context()
	loop := &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)}
	open := func() *net.UDPConn {
		t.Helper()
		c, err := net.ListenUDP("udp4", loop)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = c.Close() })
		return c
	}
	src, slot := open(), open()
	dst := slot.LocalAddr().(*net.UDPAddr)
	args := []string{"--listen", dst.String(), "--exporter", "127.0.0.1", "--limit", "1", "--bind-vrf", "2=blue", "--duration", "350ms"}
	for _, extra := range [][]string{{"--bind-vrf", "2=red"}, {"--limit", "101"}, {"--duration", "301s"}, {"--exporter", "::1"}, {"--exporter", "224.0.0.1"}} {
		if code := showTopTalkers(ctx, append(args, extra...)); code != ExitUsageError {
			t.Fatalf("%v: code %d", extra, code)
		}
	}
	if code := showTopTalkers(ctx, args); code != ExitOperationError {
		t.Fatalf("busy port: %d", code)
	}
	// Template 256: ingress, IPv4 source, packets and octets. Two sources
	// share ingress 2, and ingress 3 has its own top row.
	msg, err := hex.DecodeString("000a0056000000000000000000000001" +
		"0002001801000004000a0004000800040002000200010004" +
		"0100002e00000002c000020100010000006400000002c00002020005000001f400000003c00002030002000000c8")
	if err != nil {
		t.Fatal(err)
	}
	out, err := os.CreateTemp(t.TempDir(), "talkers")
	if err != nil {
		t.Fatal(err)
	}
	original := os.Stdout
	os.Stdout = out
	defer func() { os.Stdout = original; _ = out.Close() }()
	if err := slot.Close(); err != nil {
		t.Fatal(err)
	}
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		tick := time.NewTicker(10 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-stop:
				return
			case <-tick.C:
				_, _ = src.WriteToUDP(msg, dst)
			}
		}
	}()
	code := showTopTalkers(ctx, args)
	close(stop)
	<-done
	data, err := os.ReadFile(out.Name())
	if err != nil || code != ExitSuccess {
		t.Fatalf("window: code=%d err=%v", code, err)
	}
	text := strings.Join(strings.Fields(string(data)), " ")
	if !strings.Contains(text, "1 2 blue 192.0.2.2 ") || !strings.Contains(text, "1 3 unknown 192.0.2.3 ") || strings.Contains(text, "192.0.2.1") {
		t.Fatal(text)
	}
}

func TestTalkersSeparateOverlappingSources(t *testing.T) {
	table := talkerTable{}
	bindings := map[uint32]string{3: "BLUE"}
	r := ipfix.Record{Domain: 1, Ingress: 3, Source: netip.MustParseAddr("192.0.2.2"), Packets: 1, Octets: 100}
	add := func(r ipfix.Record) {
		t.Helper()
		if err := table.add(r, bindings); err != nil {
			t.Fatal(err)
		}
	}
	add(r)
	add(r)
	r.Source = netip.MustParseAddr("192.0.2.1")
	r.Octets = 150
	add(r)
	r.HasVRF = true
	add(r)
	r.Domain = 2
	add(r)
	r.Ingress = 4
	add(r)
	keys := table.ranked()
	if len(keys) != 5 || keys[0].vrf != "0" || keys[1].vrf != "BLUE" || keys[1].source.String() != "192.0.2.2" || table[keys[1]] != (volume{2, 200}) {
		t.Fatal(keys, table)
	}
}
