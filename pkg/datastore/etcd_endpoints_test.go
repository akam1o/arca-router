package datastore

import (
	"context"
	"net"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"go.etcd.io/etcd/api/v3/etcdserverpb"
	clientv3 "go.etcd.io/etcd/client/v3"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type probeKV struct {
	etcdserverpb.UnimplementedKVServer
	isolated atomic.Bool
}

func (kv *probeKV) Range(_ context.Context, req *etcdserverpb.RangeRequest) (*etcdserverpb.RangeResponse, error) {
	if req.Serializable || !req.CountOnly || string(req.Key) != "/test/running/current" {
		return nil, status.Error(codes.InvalidArgument, "unexpected probe")
	}
	if kv.isolated.Load() {
		return nil, status.Error(codes.FailedPrecondition, "no leader")
	}
	return &etcdserverpb.RangeResponse{Header: &etcdserverpb.ResponseHeader{Revision: 3}}, nil
}

func (kv *probeKV) serve(t *testing.T) string {
	t.Helper()
	return serveTestKV(t, kv)
}

func serveTestKV(t *testing.T, kv etcdserverpb.KVServer) string {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := grpc.NewServer()
	etcdserverpb.RegisterKVServer(srv, kv)
	t.Cleanup(srv.Stop)
	go func() { _ = srv.Serve(lis) }()
	return "http://" + lis.Addr().String()
}

type startupKV struct {
	etcdserverpb.UnimplementedKVServer
	failIndex atomic.Bool
}

func (s *startupKV) Range(_ context.Context, req *etcdserverpb.RangeRequest) (*etcdserverpb.RangeResponse, error) {
	switch string(req.Key) {
	case "/test/":
		if req.Limit != 1 || string(req.RangeEnd) != clientv3.GetPrefixRangeEnd("/test/") {
			return nil, status.Error(codes.InvalidArgument, "wrong prefix probe")
		}
	case "/test/metadata/commit-history-index-version", "/test/commits/":
	default:
		return nil, status.Error(codes.InvalidArgument, "unexpected startup read")
	}
	return &etcdserverpb.RangeResponse{Header: &etcdserverpb.ResponseHeader{Revision: 1}}, nil
}

func (s *startupKV) Txn(_ context.Context, req *etcdserverpb.TxnRequest) (*etcdserverpb.TxnResponse, error) {
	if s.failIndex.Load() {
		return nil, status.Error(codes.FailedPrecondition, "index offline")
	}
	if len(req.Success) != 1 {
		return nil, status.Error(codes.InvalidArgument, "unexpected write count")
	}
	put := req.Success[0].GetRequestPut()
	if put == nil || string(put.Key) != "/test/metadata/commit-history-index-version" || string(put.Value) != commitHistoryIndexVersion {
		return nil, status.Error(codes.InvalidArgument, "invalid index marker")
	}
	return &etcdserverpb.TxnResponse{Succeeded: true, Header: &etcdserverpb.ResponseHeader{Revision: 2}}, nil
}

func TestEtcdStartupIndexFailureAndRetry(t *testing.T) {
	srv := &startupKV{}
	cfg := &Config{Backend: BackendEtcd, EtcdEndpoints: []string{serveTestKV(t, srv)}, EtcdPrefix: "/test"}
	srv.failIndex.Store(true)
	if ds, err := NewEtcdDatastore(cfg); ds != nil || err == nil || !strings.Contains(err.Error(), "index offline") {
		t.Fatalf("failed index startup: %v", err)
	}
	srv.failIndex.Store(false)
	ds, err := NewEtcdDatastore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := ds.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestEtcdProbesExcludeReachableMinorityAndReadmit(t *testing.T) {
	first, second := &probeKV{}, &probeKV{}
	first.isolated.Store(true)
	endpoints := []string{first.serve(t), second.serve(t)}
	client, err := clientv3.New(clientv3.Config{Endpoints: endpoints, DialTimeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	ds := &etcdDatastore{client: client, endpoints: endpoints, prefix: "/test/", timeout: time.Second}
	t.Cleanup(func() { _ = ds.Close() })
	if err := ds.startEndpointProbes(); err != nil {
		t.Fatal(err)
	}
	if got := client.Endpoints(); !slices.Equal(got, endpoints[1:]) {
		t.Fatalf("isolated endpoint still selected: %v", got)
	}
	first.isolated.Store(false)
	deadline := time.Now().Add(6 * time.Second)
	for !slices.Equal(client.Endpoints(), endpoints) {
		if time.Now().After(deadline) {
			t.Fatalf("member did not rejoin: %v", client.Endpoints())
		}
		time.Sleep(25 * time.Millisecond)
	}
}
