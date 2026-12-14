package datastore

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"time"

	"go.etcd.io/etcd/api/v3/etcdserverpb"
	"google.golang.org/grpc"
)

// An isolated member can keep accepting gRPC connections long after it loses
// quorum. Probe a linearizable read against each configured endpoint rather
// than retrying a lease or commit whose outcome might be unknown.
func (ds *etcdDatastore) startEndpointProbes() error {
	var conns []*grpc.ClientConn
	closeConns := func() {
		for _, conn := range conns {
			_ = conn.Close()
		}
	}
	for _, endpoint := range ds.endpoints {
		conn, err := ds.client.Dial(endpoint)
		if err != nil {
			closeConns()
			return fmt.Errorf("prepare etcd endpoint probe: %w", err)
		}
		conns = append(conns, conn)
	}
	ctx, cancel := context.WithCancel(ds.client.Ctx())
	done := make(chan struct{})
	ds.stopProbes = func() {
		cancel()
		<-done
		closeConns()
	}
	probe := func() {
		check, stop := context.WithTimeout(ctx, min(ds.timeout, time.Second))
		defer stop()
		ready := make([]bool, len(conns))
		var wg sync.WaitGroup
		for i, conn := range conns {
			wg.Go(func() {
				_, err := etcdserverpb.NewKVClient(conn).Range(check, &etcdserverpb.RangeRequest{
					Key: []byte(ds.key("running", "current")), CountOnly: true,
				}, grpc.WaitForReady(true))
				ready[i] = err == nil
			})
		}
		wg.Wait()
		var active []string
		for i, ok := range ready {
			if ok {
				active = append(active, ds.endpoints[i])
			}
		}
		// With no successful read, leave the last set in place: etcd itself
		// must still authorize every operation. Continue probing all members.
		if ctx.Err() == nil && len(active) != 0 && !slices.Equal(active, ds.client.Endpoints()) {
			ds.client.SetEndpoints(active...)
		}
	}
	probe()
	go func() {
		defer close(done)
		ticker := time.NewTicker(2 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				probe()
			}
		}
	}()
	return nil
}
