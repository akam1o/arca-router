package datastore

import (
	"context"
	"net"
	"slices"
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
