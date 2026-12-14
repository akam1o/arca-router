package frr

import (
	"fmt"
	"maps"
	"net/netip"
	"strings"
	"testing"
)

func TestLocalSegmentElection(t *testing.T) {
	const esi = "03:02:00:00:00:00:01:00:00:64"
	const data = `[{"esi":"` + esi + `","accessPort":"ara10100","flags":["local","remote","df","readyForBgp","bridgePort","operUp"],"vniCount":1,"dfPreference":500,"vteps":[{"vtep":"192.0.2.2"}]}]`
	read := func(s string) (LocalSegment, error) { return localSegment([]byte(s), 10100, esi, 500) }
	for _, tc := range []struct {
		json   string
		up, df bool
	}{
		{data, true, true},
		{strings.Replace(data, `"df"`, `"nonDF"`, 1), true, false},
		{strings.Replace(data, `,"operUp"`, "", 1), false, false},
	} {
		got, err := read(tc.json)
		if err != nil || got.Up != tc.up || got.DF != tc.df || len(got.Peers) != 1 || got.Peers[0].String() != "192.0.2.2" {
			t.Fatalf("segment %+v: %v", got, err)
		}
	}
	for _, invalid := range []string{"[]", "null", strings.Replace(data, "ara10100", "ara10101", 1),
		strings.Replace(data, "500", "400", 1), strings.Replace(data, "remote", "bypass", 1),
		strings.Replace(data, "remote", "nonDF", 1), strings.Replace(data, "readyForBgp", "remote", 1)} {
		if _, err := read(invalid); err == nil {
			t.Errorf("accepted stale or unsafe election %s", invalid)
		}
	}
}

func TestEVPNPeerOnlyMACs(t *testing.T) {
	const esi = "03:02:00:00:00:00:01:00:00:64"
	state, err := queryEVPNState(10100, netip.MustParseAddr("192.0.2.2"), esi, func(cmd string) ([]byte, error) {
		switch cmd {
		case "show evpn vni 10100 json":
			return []byte(`{"vni":10100,"type":"L2","vtepIp":"192.0.2.2","numMacs":5}`), nil
		case "show evpn mac vni 10100 detail json":
			return []byte(`{"numMacs":5,"macs":{
				"02:fe:00:00:12:3d":{"type":"local","intf":"ara10100","esi":"` + esi + `","peerActive":true,"localInactive":true},
				"02:fe:00:00:12:3e":{"type":"local","intf":"ara10100","esi":"` + esi + `","peerProxy":true},
				"02:fe:00:00:12:3f":{"type":"local","intf":"ara10100","esi":"` + esi + `","peerActive":true,"isDuplicate":true},
				"02:fe:00:00:12:40":{"type":"local","intf":"ara10100","esi":"03:02:00:00:00:00:01:00:00:65","peerActive":true},
				"02:fe:00:00:12:41":{"type":"local","intf":"ara10101","esi":"` + esi + `","peerActive":true}}}`), nil
		}
		return nil, fmt.Errorf("unexpected query %q", cmd)
	})
	if err != nil || len(state.Aliases) != 1 || !state.Aliases[[6]byte{2, 254, 0, 0, 18, 61}] || len(state.Duplicates) != 1 {
		t.Fatalf("unexpected peer MACs: %+v, %v", state, err)
	}
}

func TestEVPNMassWithdrawal(t *testing.T) {
	const esi = "03:02:00:00:00:00:01:00:00:64"
	const first = `{"vtep_ip":"192.0.2.1","flags":["ead-per-es","ead-per-evi"]}`
	const second = `{"vtep_ip":"192.0.2.2","flags":["ead-per-es","ead-per-evi"]}`
	var entries []string
	for i := range 64 {
		entries = append(entries, fmt.Sprintf(`"02:fe:00:00:12:%02x":{"type":"remote","remoteEs":"%s"}`, i, esi))
	}
	table := `{"numMacs":64,"macs":{` + strings.Join(entries, ",") + `}}`
	read := func(paths string) EVPNState {
		t.Helper()
		queries := 0
		state, err := QueryEVPNState(10100, netip.MustParseAddr("192.0.2.3"), func(cmd string) ([]byte, error) {
			switch cmd {
			case "show evpn vni 10100 json":
				return []byte(`{"vni":10100,"type":"L2","vtepIp":"192.0.2.3","numMacs":64,"numRemoteVteps":2,"remoteVteps":[{"ip":"192.0.2.1","flood":"HER"},{"ip":"192.0.2.2","flood":"HER"}]}`), nil
			case "show evpn mac vni 10100 json":
				return []byte(table), nil
			case "show bgp l2vpn evpn es-evi vni 10100 json detail":
				queries++
				return []byte(`[{"esi":"` + esi + `","vni":10100,"type":["remote"],"vteps":[` + paths + `]}]`), nil
			}
			return nil, fmt.Errorf("unexpected command %q", cmd)
		})
		if err != nil || queries != 1 {
			t.Fatalf("ES-EVI reads %d: %v", queries, err)
		}
		return state
	}
	before := read(first + "," + second)
	used := make(map[netip.Addr]bool)
	for _, peer := range before.MACs {
		used[peer] = true
	}
	if len(before.MACs) != 64 || !maps.Equal(used, before.Peers) || !maps.Equal(before.MACs, read(second+","+first).MACs) {
		t.Fatal("expected stable distribution across both active PEs")
	}
	// FRR retains EAD-per-EVI and IMET when just the CE link fails.
	failed := strings.Replace(first, `"ead-per-es",`, "", 1)
	after := read(failed + "," + second)
	for mac := range before.MACs {
		if after.MACs[mac] != netip.MustParseAddr("192.0.2.2") {
			t.Fatalf("MAC %x not moved to surviving PE", mac)
		}
	}
	if len(read(failed+","+strings.Replace(second, `,"ead-per-evi"`, "", 1)).MACs) != 0 {
		t.Fatal("partial advertisements retained stale MACs")
	}
}
