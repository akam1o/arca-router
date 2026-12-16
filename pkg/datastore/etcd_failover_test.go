//go:build darwin || linux

package datastore

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Run against disposable children only. No external etcd endpoint is accepted.
func TestEtcdLeaderFailover(t *testing.T) {
	bin := os.Getenv("ARCA_TEST_ETCD")
	if bin == "" {
		t.Skip("set ARCA_TEST_ETCD to an etcd binary to start three loopback members")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	var ports []net.Listener
	url := func() string {
		l, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		ports = append(ports, l)
		return "http://" + l.Addr().String()
	}
	var endpoints, peers, cluster []string
	for i := range 3 {
		endpoints = append(endpoints, url())
		peers = append(peers, url())
		cluster = append(cluster, fmt.Sprintf("m%d=%s", i, peers[i]))
	}
	for _, l := range ports {
		_ = l.Close()
	}
	var members []*os.Process
	for i, endpoint := range endpoints {
		cmd := exec.CommandContext(ctx, bin, "--name", fmt.Sprintf("m%d", i), "--data-dir", t.TempDir(),
			"--listen-peer-urls", peers[i], "--initial-advertise-peer-urls", peers[i],
			"--listen-client-urls", endpoint, "--advertise-client-urls", endpoint,
			"--initial-cluster", strings.Join(cluster, ","), "--log-level", "error")
		cmd.Stderr = os.Stderr
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		})
		members = append(members, cmd.Process)
	}
	var stores []*etcdDatastore
	for _, endpoint := range endpoints {
		ds, err := NewEtcdDatastore(&Config{Backend: BackendEtcd, EtcdEndpoints: []string{endpoint}, EtcdTimeout: 3 * time.Second})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = ds.Close() })
		stores = append(stores, ds.(*etcdDatastore))
	}
	leader := func(skip int) int {
		t.Helper()
		for ctx.Err() == nil {
			var elected uint64
			found := -1
			for i, ds := range stores {
				if i == skip {
					continue
				}
				probe, stop := context.WithTimeout(ctx, time.Second)
				s, err := ds.client.Status(probe, endpoints[i])
				stop()
				if err != nil || s.Leader == 0 || (elected != 0 && elected != s.Leader) {
					found = -1
					break
				}
				elected = s.Leader
				if s.Header.MemberId == elected {
					found = i
				}
			}
			if found >= 0 {
				return found
			}
			time.Sleep(50 * time.Millisecond)
		}
		t.Fatal("no agreed active leader")
		return -1
	}
	signal := func(i int, sig syscall.Signal) {
		t.Helper()
		if err := members[i].Signal(sig); err != nil {
			t.Fatal(err)
		}
	}
	old := leader(-1)
	signal(old, syscall.SIGSTOP)
	next := leader(old)
	other := 3 - old - next
	t.Logf("paused leader m%d; majority elected m%d", old, next)
	const config = "set system host-name majority"
	a, b := stores[next], stores[other]
	if err := a.AcquireLock(ctx, &LockRequest{Target: "candidate", SessionID: "owner", User: "a"}); err != nil {
		t.Fatal(err)
	}
	if err := a.SaveCandidate(ctx, "owner", config); err != nil {
		t.Fatal(err)
	}
	if err := b.SaveCandidate(ctx, "other", "set system host-name competing"); err != nil {
		t.Fatal(err)
	}
	start := make(chan struct{})
	type result struct {
		id  string
		err error
	}
	commit := func(ds *etcdDatastore, session string) <-chan result {
		out := make(chan result, 1)
		go func() {
			<-start
			id, err := ds.Commit(ctx, &CommitRequest{SessionID: session, User: session})
			out <- result{id, err}
		}()
		return out
	}
	owner, rival := commit(a, "owner"), commit(b, "other")
	close(start)
	win, lose := <-owner, <-rival
	var conflict *Error
	if win.err != nil || win.id == "" || !errors.As(lose.err, &conflict) || conflict.Code != ErrCodeConflict {
		t.Fatalf("owner=%v rival=%v", win, lose)
	}
	if err := b.AcquireLock(ctx, &LockRequest{Target: "candidate", SessionID: "other", User: "other"}); err != nil {
		t.Fatal(err)
	}
	signal(next, syscall.SIGSTOP)
	attempt, stop := context.WithTimeout(ctx, 2*time.Second)
	id, err := b.Commit(attempt, &CommitRequest{SessionID: "other", User: "other"})
	stop()
	if err == nil || id != "" {
		t.Fatal("minority committed without quorum")
	}
	signal(next, syscall.SIGCONT)
	signal(old, syscall.SIGCONT)
	leader(-1)
	for i, ds := range stores {
		got, err := ds.GetRunning(ctx)
		if err != nil || got.CommitID != win.id || got.ConfigText != config {
			t.Fatalf("m%d after rejoin: %v %v", i, got, err)
		}
	}
}
