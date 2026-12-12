package frr

import (
	"errors"
	"net/netip"
	"strings"
	"testing"
)

func TestEVPNSnapshotVersions(t *testing.T) {
	local := netip.MustParseAddr("10.0.13.1")
	peer := netip.MustParseAddr("10.0.13.2")
	const info = `{"vni":10020,"type":"L2","vtepIp":"10.0.13.1","numMacs":4,`
	const table = `{"numMacs":4,"macs":{
		"02:00:00:00:20:01":{"type":"local","intf":"access0"},
		"02:00:00:00:20:02":{"type":"remote","remoteVtep":"10.0.13.2"},
		"02:00:00:00:20:03":{"type":"remote","remoteVtep":"10.0.13.3"},
		"02:00:00:00:20:04":{"type":"remote","remoteVtep":"10.0.13.2","isDuplicate":true}}}`
	for version, data := range map[string]string{
		"8.4":  `"numRemoteVteps":["10.0.13.2"]}`,
		"10.3": `"numRemoteVteps":1,"remoteVteps":[{"ip":"10.0.13.2","flood":"HER"}]}`,
	} {
		t.Run(version, func(t *testing.T) {
			state, err := QueryEVPNState(10020, local, func(cmd string) ([]byte, error) {
				switch cmd {
				case "show evpn vni 10020 json":
					return []byte(info + data), nil
				case "show evpn mac vni 10020 json":
					return []byte(table), nil
				}
				return nil, errors.New("unexpected command")
			})
			if err != nil || !state.Peers[peer] || len(state.MACs) != 1 || state.MACs[[6]byte{2, 0, 0, 0, 32, 2}] != peer || !state.Duplicates[[6]byte{2, 0, 0, 0, 32, 4}] {
				t.Fatalf("unexpected state %+v: %v", state, err)
			}
		})
	}
}

func TestEVPNEmptyVersusInvalidSnapshot(t *testing.T) {
	const empty = `{"vni":10020,"type":"L2","vtepIp":"10.0.13.1","numMacs":0}`
	for _, data := range []string{empty, "", "{}", "null",
		strings.Replace(empty, "10020", "10021", 1),
		strings.Replace(empty, "13.1", "13.2", 1),
		empty[:len(empty)-1] + `,"numRemoteVteps":1}`,
		empty[:len(empty)-1] + `,"numRemoteVteps":["224.0.0.1"]}`,
		strings.Replace(empty, `"numMacs":0`, `"numMacs":1`, 1),
	} {
		_, err := QueryEVPNState(10020, netip.MustParseAddr("10.0.13.1"), func(cmd string) ([]byte, error) {
			if strings.Contains(cmd, "mac vni") {
				return nil, errors.New("zebra disconnected")
			}
			return []byte(data), nil
		})
		if (err == nil) != (data == empty) {
			t.Errorf("snapshot %q: %v", data, err)
		}
	}
}
