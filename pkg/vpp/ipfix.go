package vpp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"slices"
	"time"

	fp "github.com/akam1o/arca-router/pkg/vpp/binapi/flowprobe"
	it "github.com/akam1o/arca-router/pkg/vpp/binapi/interface_types"
	"github.com/akam1o/arca-router/pkg/vpp/binapi/ip_types"
	ex "github.com/akam1o/arca-router/pkg/vpp/binapi/ipfix_export"
)

type IPFIXBinding struct {
	Source, Collector string
	Port              uint16
	Interfaces        map[uint32]string
}

func (b IPFIXBinding) sameExporter(other IPFIXBinding) bool {
	return b.Source == other.Source && b.Collector == other.Collector && b.Port == other.Port
}

func (b IPFIXBinding) equal(other IPFIXBinding) bool {
	return b.sameExporter(other) && maps.Equal(b.Interfaces, other.Interfaces)
}

// VPP accepts only one flowprobe variant per port. With L3/L4 recording
// the Ethernet input variant selects separate IPv4 and IPv6 templates.
var probeModes = map[string]fp.FlowprobeWhich{
	"inet": fp.FLOWPROBE_WHICH_IP4, "inet6": fp.FLOWPROBE_WHICH_IP6, "dual": fp.FLOWPROBE_WHICH_L2,
}

type IPFIXClient interface {
	ChangeIPFIX(context.Context, IPFIXBinding, IPFIXBinding, bool) (bool, error)
}

type flowAPI struct {
	export ex.RPCService
	probe  fp.RPCService
}

const recordFlags = fp.FLOWPROBE_RECORD_FLAG_L3 | fp.FLOWPROBE_RECORD_FLAG_L4

func (a flowAPI) read(ctx context.Context) (IPFIXBinding, error) {
	var b IPFIXBinding
	d, err := a.export.IpfixExporterDump(ctx, &ex.IpfixExporterDump{})
	if err != nil {
		return b, err
	}
	v, err := d.Recv()
	if err != nil {
		return b, err
	}
	if _, err = d.Recv(); err != io.EOF {
		return b, fmt.Errorf("unexpected IPFIX exporter dump end: %v", err)
	}
	p, err := a.probe.FlowprobeGetParams(ctx, &fp.FlowprobeGetParams{})
	if err != nil {
		return b, err
	}
	s, err := a.probe.FlowprobeInterfaceDump(ctx, &fp.FlowprobeInterfaceDump{SwIfIndex: ^it.InterfaceIndex(0)})
	if err != nil {
		return b, err
	}
	ports := map[uint32]string{}
	var conflict error
	for {
		row, err := s.Recv()
		if err == io.EOF {
			break
		}
		if err != nil {
			return b, err
		}
		idx := uint32(row.SwIfIndex)
		var mode string
		for family, which := range probeModes {
			if row.Which == which {
				mode = family
				break
			}
		}
		if idx == 0 || mode == "" || row.Direction != fp.FLOWPROBE_DIRECTION_RX || ports[idx] != "" {
			conflict = fmt.Errorf("unmanaged flowprobe on interface %d", idx)
			continue
		}
		ports[idx] = mode
	}
	if conflict != nil {
		return b, conflict
	}
	if len(ports) == 0 && v.CollectorAddress.ToIP().IsUnspecified() && v.SrcAddress.ToIP().IsUnspecified() && p.RecordFlags == 0 && p.ActiveTimer == 15 && p.PassiveTimer == 120 {
		return b, nil
	}
	if len(ports) == 0 || p.RecordFlags != recordFlags || p.ActiveTimer != 0 || p.PassiveTimer != 0 || v.VrfID != 0 || v.TemplateInterval != 10 || v.PathMtu != 1450 || v.UDPChecksum {
		return b, errors.New("unmanaged IPFIX exporter or flowprobe settings")
	}
	return IPFIXBinding{v.SrcAddress.String(), v.CollectorAddress.String(), v.CollectorPort, ports}, nil
}

func (a flowAPI) exporter(ctx context.Context, b IPFIXBinding) error {
	r := &ex.SetIpfixExporter{CollectorPort: 4739, PathMtu: 1450, TemplateInterval: 10}
	if len(b.Interfaces) != 0 {
		r.CollectorAddress = ip_types.NewAddress(net.ParseIP(b.Collector))
		r.SrcAddress = ip_types.NewAddress(net.ParseIP(b.Source))
		r.CollectorPort = b.Port
	}
	_, err := a.export.SetIpfixExporter(ctx, r)
	return err
}

func (a flowAPI) params(ctx context.Context, enable bool) error {
	r := &fp.FlowprobeSetParams{RecordFlags: recordFlags}
	if !enable {
		r = &fp.FlowprobeSetParams{ActiveTimer: 15, PassiveTimer: 120}
	}
	_, err := a.probe.FlowprobeSetParams(ctx, r)
	return err
}

func (a flowAPI) bind(ctx context.Context, index uint32, family string, enable bool) error {
	which, ok := probeModes[family]
	if !ok {
		return fmt.Errorf("unsupported flowprobe mode %q", family)
	}
	_, err := a.probe.FlowprobeInterfaceAddDel(ctx, &fp.FlowprobeInterfaceAddDel{IsAdd: enable, SwIfIndex: it.InterfaceIndex(index), Which: which, Direction: fp.FLOWPROBE_DIRECTION_RX})
	return err
}

// ChangeIPFIX owns only a matching default exporter and its exact RX probe set.
// On startup a matching live configuration needs no writes or undo.
func (c *govppClient) ChangeIPFIX(ctx context.Context, old, next IPFIXBinding, adopt bool) (bool, error) {
	a := flowAPI{ex.NewServiceClient(c.conn), fp.NewServiceClient(c.conn)}
	live, err := a.read(ctx)
	if err != nil {
		return false, err
	}
	if adopt && live.equal(next) {
		return false, nil
	}
	if !live.equal(old) {
		return false, errors.New("IPFIX configuration changed outside arca")
	}
	if old.equal(next) {
		return false, nil
	}
	var undo []func(context.Context) error
	fail := func(cause error) (bool, error) {
		restore, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		for i := len(undo) - 1; i >= 0; i-- {
			cause = errors.Join(cause, undo[i](restore))
		}
		return false, cause
	}
	if len(old.Interfaces) != 0 {
		if _, err = a.export.IpfixFlush(ctx, &ex.IpfixFlush{}); err != nil {
			return false, err
		}
		for _, idx := range slices.Sorted(maps.Keys(old.Interfaces)) {
			mode := old.Interfaces[idx]
			if old.sameExporter(next) && next.Interfaces[idx] == mode {
				continue
			}
			if err = a.bind(ctx, idx, mode, false); err != nil {
				return fail(err)
			}
			undo = append(undo, func(ctx context.Context) error { return a.bind(ctx, idx, mode, true) })
		}
	}
	if !old.sameExporter(next) {
		if err = a.exporter(ctx, next); err != nil {
			return fail(err)
		}
		undo = append(undo, func(ctx context.Context) error { return a.exporter(ctx, old) })
	}
	if len(old.Interfaces) == 0 || len(next.Interfaces) == 0 {
		if err = a.params(ctx, len(next.Interfaces) != 0); err != nil {
			return fail(err)
		}
		undo = append(undo, func(ctx context.Context) error { return a.params(ctx, len(old.Interfaces) != 0) })
	}
	for _, idx := range slices.Sorted(maps.Keys(next.Interfaces)) {
		mode := next.Interfaces[idx]
		if old.sameExporter(next) && old.Interfaces[idx] == mode {
			continue
		}
		if err = a.bind(ctx, idx, mode, true); err != nil {
			return fail(err)
		}
		undo = append(undo, func(ctx context.Context) error { return a.bind(ctx, idx, mode, false) })
	}
	got, err := a.read(ctx)
	if err != nil {
		return fail(err)
	}
	if !got.equal(next) {
		return fail(errors.New("IPFIX read-back mismatch"))
	}
	return true, nil
}
