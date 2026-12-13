package vpp

import (
	"context"
	"errors"
	"io"
	"testing"

	"github.com/akam1o/arca-router/pkg/config"
	"github.com/akam1o/arca-router/pkg/vpp/binapi/policer"
)

type policyDump struct {
	policer.RPCService_PolicerDumpClient
	rows []*policer.PolicerDetails
}

func (d *policyDump) Recv() (*policer.PolicerDetails, error) {
	if len(d.rows) == 0 {
		return nil, io.EOF
	}
	r := d.rows[0]
	d.rows = d.rows[1:]
	return r, nil
}

type policyAPI struct {
	policer.RPCService
	rows   map[string]*policer.PolicerDetails
	bound  map[string]bool
	writes int
}

func (a *policyAPI) PolicerDump(context.Context, *policer.PolicerDump) (policer.RPCService_PolicerDumpClient, error) {
	d := &policyDump{}
	for _, r := range a.rows {
		d.rows = append(d.rows, r)
	}
	return d, nil
}
func (a *policyAPI) PolicerAdd(_ context.Context, r *policer.PolicerAdd) (*policer.PolicerAddReply, error) {
	a.writes++
	if a.rows[r.Name] != nil {
		return nil, errors.New("already present")
	}
	a.rows[r.Name] = &policer.PolicerDetails{Name: r.Name, Cir: r.Infos.Cir, Cb: r.Infos.Cb, ConformAction: r.Infos.ConformAction}
	return &policer.PolicerAddReply{}, nil
}
func (a *policyAPI) PolicerAddDel(_ context.Context, r *policer.PolicerAddDel) (*policer.PolicerAddDelReply, error) {
	a.writes++
	if r.IsAdd || a.bound[r.Name] {
		return nil, errors.New("unexpected delete")
	}
	delete(a.rows, r.Name)
	return &policer.PolicerAddDelReply{}, nil
}
func (a *policyAPI) PolicerOutput(_ context.Context, r *policer.PolicerOutput) (*policer.PolicerOutputReply, error) {
	a.writes++
	if r.SwIfIndex == 7 && r.Apply {
		return nil, errors.New("injected attachment failure")
	}
	a.bound[r.Name] = r.Apply
	return &policer.PolicerOutputReply{}, nil
}

func TestOutputPolicyTransaction(t *testing.T) {
	ctx := t.Context()
	api := &policyAPI{rows: map[string]*policer.PolicerDetails{}, bound: map[string]bool{}}
	first := config.OutputPolicer{PolicingRate: 1000000, BurstSize: 16000, MarkDSCP: "46"}
	second := config.OutputPolicer{PolicingRate: 2000000, BurstSize: 8000, MarkDSCP: "18"}
	initial := OutputPolicies{2: first, 4: second}
	undo, err := changePolicers(ctx, api, nil, initial, false)
	if err != nil {
		t.Fatal(err)
	}
	writes := api.writes
	if revert, err := changePolicers(ctx, api, nil, initial, true); err != nil || revert != nil || api.writes != writes {
		t.Fatal("adoption rewrote live policies", err)
	}
	if _, err := changePolicers(ctx, api, initial, OutputPolicies{2: second, 7: first}, false); err == nil {
		t.Fatal("expected attachment failure")
	}
	if _, err := checkPolicers(ctx, api, initial, false); err != nil || !api.bound["arca:out:2"] || !api.bound["arca:out:4"] {
		t.Fatal("incomplete undo", err)
	}
	api.rows["external"] = &policer.PolicerDetails{Name: "external"}
	writes = api.writes
	if err := undo(ctx); err == nil || api.writes != writes {
		t.Fatal("modified unmanaged inventory")
	}
	delete(api.rows, "external")
	if err := undo(ctx); err != nil || len(api.rows) != 0 {
		t.Fatal("cleanup failed", err)
	}
}
