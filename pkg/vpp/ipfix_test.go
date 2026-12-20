package vpp

import (
	"errors"
	"net"
	"strings"
	"testing"

	fp "github.com/akam1o/arca-router/pkg/vpp/binapi/flowprobe"
	"github.com/akam1o/arca-router/pkg/vpp/binapi/ip_types"
	ex "github.com/akam1o/arca-router/pkg/vpp/binapi/ipfix_export"
	"go.fd.io/govpp/api"
)

func (a *recordingAdapter) emptyExporter() {
	a.dump(&ex.IpfixExporterDetails{})
	a.MockReply(&fp.FlowprobeGetParamsReply{ActiveTimer: 15, PassiveTimer: 120})
	a.dump()
}

func (a *recordingAdapter) liveExporter(port uint16, probes ...api.Message) {
	a.dump(&ex.IpfixExporterDetails{
		SrcAddress:       ip_types.NewAddress(net.ParseIP("192.0.2.1")),
		CollectorAddress: ip_types.NewAddress(net.ParseIP("192.0.2.9")),
		CollectorPort:    port, TemplateInterval: 10, PathMtu: 1450,
	})
	a.MockReply(&fp.FlowprobeGetParamsReply{RecordFlags: fp.FLOWPROBE_RECORD_FLAG_L3 | fp.FLOWPROBE_RECORD_FLAG_L4})
	a.dump(probes...)
}

func TestIPFIXExporterLifecycle(t *testing.T) {
	c, a := transportFixture(t)
	ctx := t.Context()
	want := IPFIXBinding{Source: "192.0.2.1", Collector: "192.0.2.9", Port: 9999, Interfaces: map[uint32]string{7: "dual"}}
	row := &fp.FlowprobeInterfaceDetails{SwIfIndex: 7, Which: fp.FLOWPROBE_WHICH_L2, Direction: fp.FLOWPROBE_DIRECTION_RX}
	a.emptyExporter()
	a.MockReply(&ex.SetIpfixExporterReply{})
	a.MockReply(&fp.FlowprobeSetParamsReply{})
	a.MockReply(&fp.FlowprobeInterfaceAddDelReply{})
	a.liveExporter(want.Port, row)
	if changed, err := c.ChangeIPFIX(ctx, IPFIXBinding{}, want, false); err != nil || !changed {
		t.Fatalf("enable: %t %v", changed, err)
	}
	var set ex.SetIpfixExporter
	a.request(t, 5, &set)
	if set.SrcAddress.String() != want.Source || set.CollectorAddress.String() != want.Collector || set.CollectorPort != want.Port || set.TemplateInterval != 10 || set.PathMtu != 1450 {
		t.Fatalf("exporter: %+v", set)
	}
	var bind fp.FlowprobeInterfaceAddDel
	a.request(t, 7, &bind)
	if !bind.IsAdd || bind.SwIfIndex != 7 || bind.Which != fp.FLOWPROBE_WHICH_L2 || bind.Direction != fp.FLOWPROBE_DIRECTION_RX {
		t.Fatalf("dual-stack probe: %+v", bind)
	}
	a.liveExporter(want.Port, row)
	if changed, err := c.ChangeIPFIX(ctx, IPFIXBinding{}, want, true); err != nil || changed {
		t.Fatalf("startup adoption: %t %v", changed, err)
	}
	a.liveExporter(want.Port, row)
	a.MockReply(&ex.IpfixFlushReply{})
	a.MockReply(&fp.FlowprobeInterfaceAddDelReply{})
	a.MockReply(&ex.SetIpfixExporterReply{})
	a.MockReply(&fp.FlowprobeSetParamsReply{})
	a.emptyExporter()
	if changed, err := c.ChangeIPFIX(ctx, want, IPFIXBinding{}, false); err != nil || !changed {
		t.Fatalf("disable: %t %v", changed, err)
	}
	a.request(t, 23, &ex.IpfixFlush{})
	a.request(t, 24, &bind)
	if bind.IsAdd || bind.SwIfIndex != 7 {
		t.Fatalf("detach: %+v", bind)
	}
	var params fp.FlowprobeSetParams
	a.request(t, 26, &params)
	if params.ActiveTimer != 15 || params.PassiveTimer != 120 || params.RecordFlags != 0 {
		t.Fatalf("defaults: %+v", params)
	}
}

func TestIPFIXRestoreAfterReadbackMismatch(t *testing.T) {
	c, a := transportFixture(t)
	old := IPFIXBinding{Source: "192.0.2.1", Collector: "192.0.2.9", Port: 4739, Interfaces: map[uint32]string{7: "inet"}}
	next := old
	next.Port = 9999
	next.Interfaces = map[uint32]string{8: "inet6"}
	prior := &fp.FlowprobeInterfaceDetails{SwIfIndex: 7, Which: fp.FLOWPROBE_WHICH_IP4, Direction: fp.FLOWPROBE_DIRECTION_RX}
	a.liveExporter(old.Port, prior)
	a.MockReply(&ex.IpfixFlushReply{})
	a.MockReply(&fp.FlowprobeInterfaceAddDelReply{})
	a.MockReply(&ex.SetIpfixExporterReply{})
	a.MockReply(&fp.FlowprobeInterfaceAddDelReply{})
	// VPP acknowledged the changes, but the old observation point remains.
	a.liveExporter(next.Port, prior)
	a.MockReply(&fp.FlowprobeInterfaceAddDelReply{Retval: -1})
	a.MockReply(&ex.SetIpfixExporterReply{})
	a.MockReply(&fp.FlowprobeInterfaceAddDelReply{})
	changed, err := c.ChangeIPFIX(t.Context(), old, next, false)
	if changed || !errors.Is(err, api.VPPApiError(-1)) || !strings.Contains(err.Error(), "read-back mismatch") {
		t.Fatalf("missing failure: %t %v", changed, err)
	}
	var remove, restore fp.FlowprobeInterfaceAddDel
	var exporter ex.SetIpfixExporter
	a.request(t, 14, &remove)
	a.request(t, 15, &exporter)
	a.request(t, 16, &restore)
	if remove.IsAdd || remove.SwIfIndex != 8 || remove.Which != fp.FLOWPROBE_WHICH_IP6 || exporter.CollectorPort != old.Port || !restore.IsAdd || restore.SwIfIndex != 7 || restore.Which != fp.FLOWPROBE_WHICH_IP4 {
		t.Fatalf("undo: %+v %+v %+v", remove, exporter, restore)
	}
}

func TestIPFIXRefusesUnmanagedProbes(t *testing.T) {
	c, a := transportFixture(t)
	rx := &fp.FlowprobeInterfaceDetails{SwIfIndex: 7, Which: fp.FLOWPROBE_WHICH_IP4, Direction: fp.FLOWPROBE_DIRECTION_RX}
	for _, tc := range []struct {
		rows    []api.Message
		problem string
	}{
		{nil, "unmanaged IPFIX"},
		{[]api.Message{rx, rx}, "unmanaged flowprobe"},
		{[]api.Message{rx}, "changed outside arca"},
	} {
		a.liveExporter(4739, tc.rows...)
		if changed, err := c.ChangeIPFIX(t.Context(), IPFIXBinding{}, IPFIXBinding{}, true); changed || err == nil || !strings.Contains(err.Error(), tc.problem) {
			t.Fatalf("expected %q, got %t %v", tc.problem, changed, err)
		}
	}
}
