package frr

import (
	"context"
	"errors"
	"log/slog"
	"testing"
	"time"

	pkgfrr "github.com/akam1o/arca-router/pkg/frr"
)

func TestVRRPTrackIPv6HoldAndOwnership(t *testing.T) {
	track, err := ParseVRRPTrack("group=10,interface=ge0-0-0,link=ge0-0-1,bfd=2001:db8::2,route=::/0,hold=5s")
	if err != nil {
		t.Fatal(err)
	}
	cfg := &pkgfrr.Config{VRRP: &pkgfrr.VRRPConfig{Groups: []pkgfrr.VRRPGroup{
		{Interface: "ge0-0-0", ID: 10, VirtualAddress: "2001:db8:1::1"},
	}}}
	status, err := pkgfrr.ParseVRRPStatusJSON([]byte(`[{"interface":"ge0-0-0","vrid":10,"shutdown":false,"v4":{"state":"Initialize"},"v6":{"state":"Master"}}]`))
	if err != nil || len(status.Groups) != 1 || status.Groups[0].Shutdown == nil {
		t.Fatalf("%+v %v", status, err)
	}
	p := NewFRRPlugin(slog.Default())
	p.currentFRRConfig, p.statusReader = cfg, fakeVRRPStatusReader{status: status}
	p.SetVRRPTrack(track)
	if !track.configured(cfg) || p.checkVRRPOperationalStatus(t.Context(), cfg).ActiveGroups != 1 {
		t.Fatal("IPv6 master not active")
	}
	var s trackState
	n := 0
	apply := func(_ context.Context, iface string, id int, down bool) error {
		if iface != "ge0-0-0" || id != 10 {
			t.Fatal("wrong group")
		}
		*status.Groups[0].Shutdown = down
		n++
		return nil
	}
	for _, tc := range []struct {
		sec     int
		up      bool
		err     error
		changes int
	}{
		{0, false, errors.New("unavailable"), 0}, {1, false, nil, 1}, {2, true, nil, 1},
		{6, false, nil, 1}, {7, true, nil, 1}, {11, false, errors.New("timeout"), 1},
		{12, true, nil, 1}, {16, true, nil, 1}, {17, true, nil, 2},
	} {
		s.observe(time.Unix(int64(tc.sec), 0), tc.up, tc.err, track.hold)
		if err := p.syncTrackedGroup(t.Context(), cfg, &s, apply); err != nil || n != tc.changes {
			t.Fatalf("at %ds: %v, changes=%d", tc.sec, err, n)
		}
	}
	*status.Groups[0].Shutdown = true
	if err := p.syncTrackedGroup(t.Context(), cfg, &s, apply); err == nil || n != 2 {
		t.Fatal("overrode administrative shutdown")
	}
	p.currentFRRConfig = nil
	s.owned = true
	if err := p.syncTrackedGroup(t.Context(), cfg, &s, apply); err != nil || n != 2 {
		t.Fatal("acted on stale configuration")
	}
}

func TestVRRPTrackRejectsAmbiguousPolicy(t *testing.T) {
	for _, raw := range []string{"group=10,interface=lan", "group=0,interface=lan,link=wan", "group=10,interface=lan\nend,link=wan", "group=1,interface=lan,bfd=bad", "group=1,interface=lan,route=192.0.2.1/24", "group=1,interface=lan,link=a,link=b", "group=1,interface=lan,link=a,hold=-1s"} {
		if _, err := ParseVRRPTrack(raw); err == nil {
			t.Errorf("accepted %q", raw)
		}
	}
}
