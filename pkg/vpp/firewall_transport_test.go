package vpp

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/akam1o/arca-router/pkg/config"
	"github.com/akam1o/arca-router/pkg/vpp/binapi/acl"
	"go.fd.io/govpp/api"
)

func TestGovppACLReplacement(t *testing.T) {
	var old Filters
	old[0][0] = FilterPolicy{Name: "edge", Terms: []config.FilterTerm{{Name: "dns", Protocol: "udp", DestinationPort: "53", Action: "accept"}}}
	old[1][1] = FilterPolicy{Name: "out", Terms: []config.FilterTerm{{Name: "deny", Action: "discard"}}}
	next := old
	next[0][0].Terms = []config.FilterTerm{{Name: "https", Protocol: "tcp", DestinationPort: "443", Action: "accept"}}
	for _, failure := range []string{"none", "attach", "retire", "foreign"} {
		t.Run(failure, func(t *testing.T) {
			c, a := transportFixture(t)
			a.dump(&acl.ACLInterfaceListDetails{SwIfIndex: 8}, &acl.ACLInterfaceListDetails{SwIfIndex: 7, NInput: 1, Acls: []uint32{10, 11}})
			for d, policies := range old {
				prior, err := compileACL("eth0", d, policies)
				if err != nil {
					t.Fatal(err)
				}
				if failure == "foreign" && d == 1 {
					prior.tag = "external"
				}
				a.dump(&acl.ACLDetails{ACLIndex: uint32(10 + d), Tag: prior.tag, R: prior.rules})
			}
			attach, del := &acl.ACLInterfaceSetACLListReply{}, &acl.ACLDelReply{}
			if failure == "attach" {
				attach.Retval = -1
			}
			if failure == "attach" || failure == "retire" {
				del.Retval = -2
			}
			a.MockReply(&acl.ACLStatsIntfCountersEnableReply{})
			a.MockReply(&acl.ACLAddReplaceReply{ACLIndex: 12})
			a.MockReply(attach)
			a.MockReply(del)
			got, err := c.SetFilters(t.Context(), 7, "eth0", old, next)
			if failure == "foreign" {
				if got != nil || err == nil || !strings.Contains(err.Error(), "foreign ACL 11") {
					t.Fatalf("unexpected adoption: %+v %v", got, err)
				}
				return
			}
			var list acl.ACLInterfaceSetACLList
			var removed acl.ACLDel
			a.request(t, 8, &list)
			a.request(t, 9, &removed)
			if list.NInput != 1 || list.SwIfIndex != 7 || !slices.Equal(list.Acls, []uint32{12, 11}) {
				t.Fatalf("binding: %+v", list)
			}
			if failure == "attach" {
				if got != nil || removed.ACLIndex != 12 || !errors.Is(err, api.VPPApiError(-1)) || !errors.Is(err, api.VPPApiError(-2)) {
					t.Fatalf("cleanup: %+v %+v %v", got, removed, err)
				}
				return
			}
			if removed.ACLIndex != 10 || (failure == "none" && err != nil) || (failure == "retire" && !errors.Is(err, api.VPPApiError(-2))) {
				t.Fatalf("retirement: %+v %v", removed, err)
			}
			if len(got) != 2 || got[0].Index != 12 || got[0].Adopted || !got[1].Adopted || got[1].Index != 11 || !slices.Contains(got[0].Labels, "input/inet/edge/https") {
				t.Fatalf("committed state: %+v", got)
			}
		})
	}
}

func TestGovppACLInstallationFailure(t *testing.T) {
	c, a := transportFixture(t)
	var next Filters
	next[0][0].Name = "in"
	next[1][1].Name = "out"
	a.dump(&acl.ACLInterfaceListDetails{SwIfIndex: 7, NInput: 2, Acls: []uint32{3, 4}})
	if _, err := c.SetFilters(t.Context(), 7, "eth0", Filters{}, next); err == nil || !strings.Contains(err.Error(), "unexpected ACL list") {
		t.Fatal(err)
	}
	a.dump()
	if _, err := c.SetFilters(t.Context(), 7, "eth0", next, Filters{}); err == nil || !strings.Contains(err.Error(), "missing managed ACL") {
		t.Fatal(err)
	}
	a.dump()
	a.MockReply(&acl.ACLStatsIntfCountersEnableReply{})
	a.MockReply(&acl.ACLAddReplaceReply{ACLIndex: 9})
	a.MockReply(&acl.ACLAddReplaceReply{Retval: -1})
	a.MockReply(&acl.ACLDelReply{})
	got, err := c.SetFilters(t.Context(), 7, "eth0", Filters{}, next)
	if got != nil || !errors.Is(err, api.VPPApiError(-1)) {
		t.Fatalf("partial install: %+v %v", got, err)
	}
	var del acl.ACLDel
	a.request(t, 9, &del)
	if del.ACLIndex != 9 {
		t.Fatal(del)
	}
}
