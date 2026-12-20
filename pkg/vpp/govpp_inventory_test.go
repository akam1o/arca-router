package vpp

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	vppif "github.com/akam1o/arca-router/pkg/vpp/binapi/interface"
	it "github.com/akam1o/arca-router/pkg/vpp/binapi/interface_types"
	vppip "github.com/akam1o/arca-router/pkg/vpp/binapi/ip"
	"github.com/akam1o/arca-router/pkg/vpp/binapi/ip_types"
	"github.com/akam1o/arca-router/pkg/vpp/binapi/l2"
	"github.com/akam1o/arca-router/pkg/vpp/binapi/lcp"
	"github.com/akam1o/arca-router/pkg/vpp/binapi/vpe"
	"go.fd.io/govpp/api"
)

func TestGovppInventory(t *testing.T) {
	c, a := transportFixture(t)
	ctx := t.Context()
	a.dump(&vppif.SwInterfaceDetails{SwIfIndex: 7, InterfaceName: "eth0", Tag: "qdisc=1;pci=0000:02:00.0;qos=gold", Flags: it.IF_STATUS_API_FLAG_ADMIN_UP | it.IF_STATUS_API_FLAG_LINK_UP},
		&vppif.SwInterfaceDetails{SwIfIndex: 8, InterfaceName: "eth1"})
	for _, cidr := range []string{"192.0.2.5/24", "2001:db8::5/64"} {
		prefix, err := ip_types.ParseAddressWithPrefix(cidr)
		if err != nil {
			t.Fatal(err)
		}
		a.dump(&vppip.IPAddressDetails{SwIfIndex: 7, Prefix: prefix})
	}
	a.dump()
	a.dump()
	rows, err := c.ListInterfaces(ctx)
	if err != nil || len(rows) != 2 {
		t.Fatalf("interfaces: %+v %v", rows, err)
	}
	first := rows[0]
	if !first.AdminUp || !first.LinkUp || first.Name != "eth0" || !first.QDisc || first.PCIAddress != "0000:02:00.0" || first.QoSProfile != "gold" || len(first.Addresses) != 2 || first.Addresses[0].String() != "192.0.2.5/24" || first.Addresses[1].String() != "2001:db8::5/64" || len(rows[1].Addresses) != 0 {
		t.Fatalf("inventory: %+v %+v", first, rows[1])
	}
	for i := range 4 {
		var req vppip.IPAddressDump
		a.request(t, 2+2*i, &req)
		if req.SwIfIndex != it.InterfaceIndex(7+i/2) || req.IsIPv6 != (i%2 == 1) {
			t.Fatalf("address request %d: %+v", i, req)
		}
	}
	a.MockReply(&vpe.ShowVersionReply{Version: "26.10", BuildDate: "2026-10-01"})
	if version, err := c.GetVersion(ctx); err != nil || version != "26.10 (build: 2026-10-01)" {
		t.Fatalf("version after dump: %q %v", version, err)
	}
}

func TestGovppQoSTagPreservation(t *testing.T) {
	c, a := transportFixture(t)
	ctx := t.Context()
	const base = "qdisc=1;pci=0000:02:00.0"
	for i, tc := range []struct{ before, profile, want string }{
		{base, "gold", base + ";qos=gold"},
		{base + ";qos=gold", "", base},
		{"qos=gold", "", ""},
		{"", strings.Repeat("a", 60), "qos=" + strings.Repeat("a", 60)},
	} {
		a.dump(&vppif.SwInterfaceDetails{SwIfIndex: 7, Tag: tc.before})
		a.MockReply(&vppif.SwInterfaceTagAddDelReply{})
		var err error
		if tc.profile == "" {
			err = c.ClearQoSProfile(ctx, 7)
		} else {
			err = c.SetQoSProfile(ctx, 7, QoSProfile{Name: tc.profile})
		}
		if err != nil {
			t.Fatal(err)
		}
		var tag vppif.SwInterfaceTagAddDel
		a.request(t, 3*i+2, &tag)
		if tag.Tag != tc.want || tag.SwIfIndex != 7 || tag.IsAdd != (tc.want != "") {
			t.Fatalf("tag from %q: %+v", tc.before, tag)
		}
	}
	for _, bad := range []string{"", "a;b", "a=b", strings.Repeat("a", 61)} {
		if bad != "" {
			a.dump(&vppif.SwInterfaceDetails{SwIfIndex: 7})
		}
		if err := c.SetQoSProfile(ctx, 7, QoSProfile{Name: bad}); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}

func TestGovppQueueCursors(t *testing.T) {
	c, a := transportFixture(t)
	a.dump(&vppif.SwInterfaceRxPlacementDetails{SwIfIndex: 7, QueueID: 2, WorkerID: 3, Mode: it.RX_MODE_API_ADAPTIVE})
	a.MockReply(&vppif.SwInterfaceTxPlacementDetails{SwIfIndex: 7, QueueID: 4, Shared: 1, Threads: []uint32{1, 3}},
		&vppif.SwInterfaceTxPlacementGetReply{Retval: int32(api.EAGAIN), Cursor: 9})
	a.MockReply(&vppif.SwInterfaceTxPlacementDetails{SwIfIndex: 8, QueueID: 5, Threads: []uint32{2}},
		&vppif.SwInterfaceTxPlacementGetReply{Cursor: 10})
	rows, err := c.ListInterfaceQueuePlacements(t.Context())
	if err != nil || len(rows) != 2 || len(rows[7].Rx) != 1 || len(rows[7].Tx) != 1 || len(rows[8].Tx) != 1 {
		t.Fatalf("queues: %+v %v", rows, err)
	}
	rx, tx := rows[7].Rx[0], rows[7].Tx[0]
	if rx.Mode != "adaptive" || rx.WorkerID != 3 || rx.QueueID != 2 || !tx.Shared || tx.QueueID != 4 || !slices.Equal(tx.Threads, []uint32{1, 3}) || rows[8].Tx[0].Shared {
		t.Fatalf("placement: %+v", rows)
	}
	var page vppif.SwInterfaceTxPlacementGet
	a.request(t, 3, &page)
	if page.Cursor != 9 {
		t.Fatal(page.Cursor)
	}
	for _, cursor := range []uint32{0, ^uint32(0)} {
		a.dump()
		a.MockReply(&vppif.SwInterfaceTxPlacementGetReply{Retval: int32(api.EAGAIN), Cursor: cursor})
		if result, err := c.ListInterfaceQueuePlacements(t.Context()); err == nil || !strings.Contains(err.Error(), "cursor") || result != nil {
			t.Fatalf("invalid cursor %d: %v %v", cursor, result, err)
		}
	}
}

func TestGovppLCPPairPages(t *testing.T) {
	c, a := transportFixture(t)
	ctx := t.Context()
	tap := &lcp.LcpItfPairDetails{PhySwIfIndex: 7, HostIfName: "tap7"}
	tun := &lcp.LcpItfPairDetails{PhySwIfIndex: 8, HostIfName: "tun8", HostIfType: lcp.LCP_API_ITF_HOST_TUN, Netns: "blue"}
	a.MockReply(tap, &lcp.LcpItfPairGetReply{Retval: int32(api.EAGAIN), Cursor: 42})
	a.MockReply(tun, &lcp.LcpItfPairGetReply{Cursor: 43})
	rows, err := c.ListLCPInterfaces(ctx)
	if err != nil || len(rows) != 2 || rows[0].HostIfType != "tap" || rows[1].HostIfType != "tun" || rows[1].Netns != "blue" || rows[1].VPPSwIfIndex != 8 {
		t.Fatalf("LCP inventory: %+v %v", rows, err)
	}
	var next lcp.LcpItfPairGet
	a.request(t, 1, &next)
	if next.Cursor != 42 {
		t.Fatal(next.Cursor)
	}
	a.MockReply(tap, tun, &lcp.LcpItfPairGetReply{})
	if got, err := c.GetLCPInterface(ctx, 8); err != nil || got.LinuxIfName != "tun8" {
		t.Fatalf("lookup: %+v %v", got, err)
	}
	a.MockReply(tap, &lcp.LcpItfPairGetReply{Retval: -1})
	if got, err := c.GetLCPInterface(ctx, 7); err == nil || got != nil {
		t.Fatal("partial inventory returned after failed dump")
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if err := c.CreateLCPInterface(cancelled, 7, "tap7"); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	a.MockReply(&lcp.LcpItfPairAddDelV2Reply{Retval: -1})
	if err := c.CreateLCPInterface(ctx, 7, "tap7"); err == nil {
		t.Fatal("ignored LCP creation failure")
	}
	a.MockReply(&lcp.LcpItfPairAddDelV2Reply{})
	if err := c.DeleteLCPInterface(ctx, 7); err != nil {
		t.Fatal(err)
	}
	for i := range 2 {
		var req lcp.LcpItfPairAddDelV2
		a.request(t, 4+i, &req)
		if req.IsAdd != (i == 0) || req.SwIfIndex != 7 || i == 0 && (req.HostIfType != lcp.LCP_API_ITF_HOST_TAP || req.HostIfName != "tap7") {
			t.Fatalf("pair request: %+v", req)
		}
	}
}

func TestGovppLCPRejectsInvalidContinuation(t *testing.T) {
	for _, cursor := range []uint32{0, 41, 42, ^uint32(0)} {
		c, a := transportFixture(t)
		a.MockReply(&lcp.LcpItfPairDetails{PhySwIfIndex: 7, HostIfName: "tap7"},
			&lcp.LcpItfPairGetReply{Retval: int32(api.EAGAIN), Cursor: 42})
		a.MockReply(&lcp.LcpItfPairGetReply{Retval: int32(api.EAGAIN), Cursor: cursor})
		// Bound the test even if the client retries an invalid cursor.
		a.MockReply(&lcp.LcpItfPairGetReply{})
		if pairs, err := c.ListLCPInterfaces(t.Context()); pairs != nil || err == nil || !strings.Contains(err.Error(), "cursor") {
			t.Errorf("accepted invalid continuation 42 -> %d: %v, %v", cursor, pairs, err)
		}
	}
}

func TestGovppEVPNLearnedMACs(t *testing.T) {
	c, a := transportFixture(t)
	ctx := t.Context()
	mac := [6]byte{2, 0, 0, 0, 0, 1}
	var rows []api.Message
	for i := range 8 {
		row := &l2.L2FibTableDetails{BdID: 42, SwIfIndex: 7, Mac: mac}
		row.Mac[5] = byte(i + 1)
		switch i {
		case 1:
			row.BdID++
		case 2:
			row.SwIfIndex++
		case 3:
			row.StaticMac = true
		case 4:
			row.FilterMac = true
		case 5:
			row.BviMac = true
		case 6:
			row.Mac = [6]byte{}
		case 7:
			row.Mac[0] = 1
		}
		rows = append(rows, row)
	}
	a.dump(rows...)
	got, err := c.LearnedMACs(ctx, 7, 42)
	if err != nil || len(got) != 1 || !got[mac] {
		t.Fatalf("learned: %v %v", got, err)
	}
	for i, movable := range []bool{true, false} {
		a.MockReply(&l2.L2fibAddDelReply{})
		if err := c.SetEVPNMAC(ctx, 7, 42, mac, true, movable); err != nil {
			t.Fatal(err)
		}
		var req l2.L2fibAddDel
		a.request(t, i+2, &req)
		if req.Mac != mac || req.StaticMac == movable || !req.IsAdd || req.BdID != 42 || req.SwIfIndex != 7 {
			t.Fatalf("MAC binding: %+v", req)
		}
	}
	for _, bad := range [][6]byte{{}, {1, 0, 0, 0, 0, 1}} {
		if err := c.SetEVPNMAC(ctx, 7, 42, bad, true, true); err == nil {
			t.Fatalf("accepted MAC %v", bad)
		}
	}
}
