package vpp

import (
	"errors"
	"maps"
	"strings"
	"testing"

	"github.com/akam1o/arca-router/pkg/vpp/binapi/bond"
	vppif "github.com/akam1o/arca-router/pkg/vpp/binapi/interface"
	it "github.com/akam1o/arca-router/pkg/vpp/binapi/interface_types"
	"github.com/akam1o/arca-router/pkg/vpp/binapi/l2"
	"github.com/akam1o/arca-router/pkg/vpp/binapi/lacp"
	"go.fd.io/govpp/api"
)

func TestGovppVLANLifecycle(t *testing.T) {
	for _, tc := range []struct {
		name        string
		inner       uint16
		id, rewrite uint32
		flags       it.SubIfFlags
	}{
		{"dot1q", 0, 100, 3, it.SUB_IF_API_FLAG_ONE_TAG | it.SUB_IF_API_FLAG_EXACT_MATCH},
		{"qinq", 200, 100*4096 + 200, 4, it.SUB_IF_API_FLAG_TWO_TAGS | it.SUB_IF_API_FLAG_DOT1AD | it.SUB_IF_API_FLAG_EXACT_MATCH},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, a := transportFixture(t)
			ctx := t.Context()
			v := AccessVLAN{Parent: 9, Outer: 100, Inner: tc.inner}
			const owner = "arca:l3:eth0.1"
			a.MockReply(&vppif.CreateSubifReply{SwIfIndex: 17})
			a.MockReply(&vppif.SwInterfaceTagAddDelReply{})
			idx, err := c.CreateAccessVLAN(ctx, v, owner)
			if err != nil || idx != 17 {
				t.Fatalf("create: %d %v", idx, err)
			}
			var create vppif.CreateSubif
			a.request(t, 0, &create)
			if create.SwIfIndex != 9 || create.SubID != tc.id || create.SubIfFlags != tc.flags || create.OuterVlanID != 100 || create.InnerVlanID != tc.inner {
				t.Fatalf("subinterface: %+v", create)
			}
			var tag vppif.SwInterfaceTagAddDel
			a.request(t, 1, &tag)
			if tag.Tag != owner || tag.SwIfIndex != 17 || !tag.IsAdd {
				t.Fatalf("ownership: %+v", tag)
			}
			a.MockReply(&l2.L2InterfaceVlanTagRewriteReply{})
			a.MockReply(&vppif.SwInterfaceSetFlagsReply{})
			if err := c.EnableAccessVLAN(ctx, idx, v); err != nil {
				t.Fatal(err)
			}
			var rewrite l2.L2InterfaceVlanTagRewrite
			a.request(t, 2, &rewrite)
			if rewrite.VtrOp != tc.rewrite || rewrite.SwIfIndex != 17 {
				t.Fatalf("rewrite: %+v", rewrite)
			}
			row := &vppif.SwInterfaceDetails{Type: it.IF_API_TYPE_SUB, SwIfIndex: 17, SupSwIfIndex: 9, SubID: tc.id, SubIfFlags: tc.flags, SubOuterVlanID: 100, SubInnerVlanID: tc.inner, Flags: it.IF_STATUS_API_FLAG_ADMIN_UP, Tag: owner, VtrOp: tc.rewrite}
			a.dump(&vppif.SwInterfaceDetails{SwIfIndex: 9}, row)
			if got, err := c.FindAccessVLAN(ctx, v, owner); err != nil || got != idx {
				t.Fatalf("adopt: %d %v", got, err)
			}
			a.dump(row)
			if _, err := c.FindRoutedVLAN(ctx, v, owner); err == nil || !strings.Contains(err.Error(), "conflicting") {
				t.Fatalf("adopted access rewrite for routed VLAN: %v", err)
			}
			a.MockReply(&l2.L2fibFlushIntReply{})
			if err := c.FlushAccessVLAN(ctx, idx); err != nil {
				t.Fatal(err)
			}
			a.MockReply(&vppif.DeleteSubifReply{})
			if err := c.DeleteAccessVLAN(ctx, idx); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestGovppVLANFailedOwnership(t *testing.T) {
	c, a := transportFixture(t)
	for _, v := range []AccessVLAN{{Outer: 1}, {Parent: 9}, {Parent: 9, Outer: 4095}, {Parent: 9, Outer: 1, Inner: 4095}} {
		if _, err := c.CreateAccessVLAN(t.Context(), v, "owner"); err == nil {
			t.Fatalf("accepted %+v", v)
		}
	}
	a.MockReply(&vppif.CreateSubifReply{SwIfIndex: 31})
	a.MockReply(&vppif.SwInterfaceTagAddDelReply{Retval: -1})
	a.MockReply(&vppif.DeleteSubifReply{Retval: -2})
	idx, err := c.CreateAccessVLAN(t.Context(), AccessVLAN{Parent: 9, Outer: 4094}, "owner")
	if idx != 0 || !errors.Is(err, api.VPPApiError(-1)) || !errors.Is(err, api.VPPApiError(-2)) {
		t.Fatalf("tag and cleanup failures: %d %v", idx, err)
	}
	var del vppif.DeleteSubif
	a.request(t, 2, &del)
	if del.SwIfIndex != 31 {
		t.Fatalf("deleted wrong subinterface: %+v", del)
	}
}

func TestGovppLACPCreateAndRecover(t *testing.T) {
	for _, fail := range []bool{true, false} {
		c, a := transportFixture(t)
		ctx := t.Context()
		system := [6]byte{2, 0, 0, 0, 0, 7}
		a.dump(&bond.SwBondInterfaceDetails{ID: 8, SwIfIndex: 18})
		a.MockReply(&bond.BondCreate2Reply{SwIfIndex: 17})
		a.MockReply(&vppif.SwInterfaceTagAddDelReply{})
		a.MockReply(&bond.BondAddMemberReply{})
		if fail {
			a.MockReply(&bond.BondAddMemberReply{Retval: -1})
			a.MockReply(&bond.BondDeleteReply{})
		} else {
			a.MockReply(&bond.BondAddMemberReply{})
			a.MockReply(&vppif.SwInterfaceSetFlagsReply{})
		}
		idx, created, err := c.EnsureSegmentLACP(ctx, 7, []uint32{2, 5}, true, system)
		if fail {
			if err == nil || idx != 0 || created {
				t.Fatalf("partial bond accepted: %d %t %v", idx, created, err)
			}
			var del bond.BondDelete
			a.request(t, 6, &del)
			if del.SwIfIndex != 17 {
				t.Fatalf("deleted unrelated bond: %+v", del)
			}
			continue
		}
		if err != nil || idx != 17 || !created {
			t.Fatalf("bond: %d %t %v", idx, created, err)
		}
		var create bond.BondCreate2
		a.request(t, 2, &create)
		if !create.UseCustomMac || create.MacAddress != system || create.Mode != bond.BOND_API_MODE_LACP || create.Lb != bond.BOND_API_LB_ALGO_L34 || create.ID != 7 {
			t.Fatalf("actor: %+v", create)
		}
		for i, member := range []it.InterfaceIndex{2, 5} {
			var add bond.BondAddMember
			a.request(t, 4+i, &add)
			if add.SwIfIndex != member || add.BondSwIfIndex != 17 || !add.IsPassive {
				t.Fatalf("attach: %+v", add)
			}
		}
		a.MockReply(&bond.BondDetachMemberReply{})
		if err := c.DetachLACP(ctx, 5); err != nil {
			t.Fatal(err)
		}
	}
}

func TestGovppLACPAdoption(t *testing.T) {
	for _, tc := range []struct{ name, problem string }{
		{"match", ""}, {"wrong mode", "incompatible"}, {"foreign", "ownership"}, {"missing", "member mismatch"}, {"passive", "unexpected LACP"}, {"actor", "different actor"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, a := transportFixture(t)
			row := &bond.SwBondInterfaceDetails{ID: 7, SwIfIndex: 17, Mode: bond.BOND_API_MODE_LACP, Lb: bond.BOND_API_LB_ALGO_L34}
			if tc.name == "wrong mode" {
				row.Mode = 0
			}
			a.dump(row)
			info := &vppif.SwInterfaceDetails{SwIfIndex: 17, Tag: "arca:ae7"}
			if tc.name == "foreign" {
				info.Tag = "external"
			}
			a.dump(info)
			a.dump(&bond.SwMemberInterfaceDetails{SwIfIndex: 5, IsPassive: tc.name == "passive"}, &bond.SwMemberInterfaceDetails{SwIfIndex: 2})
			members := []uint32{2, 5}
			if tc.name == "missing" {
				members = append(members, 9)
			}
			var idx uint32
			var created bool
			var err error
			if tc.name == "actor" {
				a.dump(info)
				idx, created, err = c.EnsureSegmentLACP(t.Context(), 7, members, false, [6]byte{2, 0, 0, 0, 0, 7})
			} else {
				a.MockReply(&vppif.SwInterfaceSetFlagsReply{})
				idx, created, err = c.EnsureLACP(t.Context(), 7, members, false)
			}
			if tc.problem != "" {
				if err == nil || !strings.Contains(err.Error(), tc.problem) || created || idx != 0 {
					t.Fatalf("adoption: %d %t %v", idx, created, err)
				}
			} else if err != nil || created || idx != 17 {
				t.Fatalf("unexpected recreation: %d %t %v", idx, created, err)
			}
		})
	}
}

func TestGovppLACPPartnerState(t *testing.T) {
	c, a := transportFixture(t)
	a.dump(&lacp.SwInterfaceLacpDetails{SwIfIndex: 2, ActorState: 0x39, PartnerState: 0x38},
		&lacp.SwInterfaceLacpDetails{SwIfIndex: 5, ActorState: 0x39, PartnerState: 0x18},
		&lacp.SwInterfaceLacpDetails{SwIfIndex: 8})
	got, err := c.LACPState(t.Context())
	if err != nil || !maps.Equal(got, map[uint32]string{2: "distributing", 5: "negotiating", 8: "passive-wait"}) {
		t.Fatalf("%v %v", got, err)
	}
}
