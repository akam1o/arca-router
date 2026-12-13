package vpp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"time"

	fp "github.com/akam1o/arca-router/pkg/vpp/binapi/flowprobe"
	it "github.com/akam1o/arca-router/pkg/vpp/binapi/interface_types"
	"github.com/akam1o/arca-router/pkg/vpp/binapi/ip_types"
	ex "github.com/akam1o/arca-router/pkg/vpp/binapi/ipfix_export"
)

type IPFIXBinding struct {
	Source, Collector string
	Port              uint16
	Index             uint32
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
	row, err := s.Recv()
	if err == io.EOF && v.CollectorAddress.ToIP().IsUnspecified() && v.SrcAddress.ToIP().IsUnspecified() && p.RecordFlags == 0 && p.ActiveTimer == 15 && p.PassiveTimer == 120 {
		return b, nil
	}
	if err != nil {
		return b, fmt.Errorf("IPFIX exporter or flowprobe parameters already in use: %v", err)
	}
	if _, err = s.Recv(); err != io.EOF {
		return b, fmt.Errorf("unexpected additional flowprobe bindings or dump error: %v", err)
	}
	if row.Which != fp.FLOWPROBE_WHICH_IP4 || row.Direction != fp.FLOWPROBE_DIRECTION_RX || p.RecordFlags != recordFlags || p.ActiveTimer != 0 || p.PassiveTimer != 0 || v.VrfID != 0 || v.TemplateInterval != 10 || v.PathMtu != 1450 || v.UDPChecksum {
		return b, errors.New("unmanaged IPFIX exporter or flowprobe settings")
	}
	return IPFIXBinding{v.SrcAddress.String(), v.CollectorAddress.String(), v.CollectorPort, uint32(row.SwIfIndex)}, nil
}

func (a flowAPI) exporter(ctx context.Context, b IPFIXBinding) error {
	r := &ex.SetIpfixExporter{CollectorPort: 4739, PathMtu: 1450, TemplateInterval: 10}
	if b.Index != 0 {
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

func (a flowAPI) bind(ctx context.Context, index uint32, enable bool) error {
	_, err := a.probe.FlowprobeInterfaceAddDel(ctx, &fp.FlowprobeInterfaceAddDel{IsAdd: enable, SwIfIndex: it.InterfaceIndex(index), Which: fp.FLOWPROBE_WHICH_IP4, Direction: fp.FLOWPROBE_DIRECTION_RX})
	return err
}

// ChangeIPFIX owns only a matching default exporter and a single RX probe.
// On startup a matching live configuration needs no writes or undo.
func (c *govppClient) ChangeIPFIX(ctx context.Context, old, next IPFIXBinding, adopt bool) (bool, error) {
	a := flowAPI{ex.NewServiceClient(c.conn), fp.NewServiceClient(c.conn)}
	live, err := a.read(ctx)
	if err != nil {
		return false, err
	}
	if adopt && live == next {
		return false, nil
	}
	if live != old {
		return false, errors.New("IPFIX configuration changed outside arca")
	}
	if old == next {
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
	if old.Index != 0 {
		if _, err = a.export.IpfixFlush(ctx, &ex.IpfixFlush{}); err != nil {
			return false, err
		}
		if err = a.bind(ctx, old.Index, false); err != nil {
			return false, err
		}
		undo = append(undo, func(ctx context.Context) error { return a.bind(ctx, old.Index, true) })
	}
	if err = a.exporter(ctx, next); err != nil {
		return fail(err)
	}
	undo = append(undo, func(ctx context.Context) error { return a.exporter(ctx, old) })
	if old.Index == 0 || next.Index == 0 {
		if err = a.params(ctx, next.Index != 0); err != nil {
			return fail(err)
		}
		undo = append(undo, func(ctx context.Context) error { return a.params(ctx, old.Index != 0) })
	}
	if next.Index != 0 {
		if err = a.bind(ctx, next.Index, true); err != nil {
			return fail(err)
		}
		undo = append(undo, func(ctx context.Context) error { return a.bind(ctx, next.Index, false) })
	}
	got, err := a.read(ctx)
	if err != nil {
		return fail(err)
	}
	if got != next {
		return fail(errors.New("IPFIX read-back mismatch"))
	}
	return true, nil
}
