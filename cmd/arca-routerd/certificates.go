package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"sync/atomic"
	"time"

	"github.com/akam1o/arca-router/internal/certstore"
	"github.com/akam1o/arca-router/pkg/auth"
)

type serverIdentity struct {
	active         atomic.Pointer[tls.Certificate]
	failed         atomic.Bool
	path, ca, name string
	// Only the rotation goroutine updates the observed file.
	observed os.FileInfo
}

func newServerIdentity(f *daemonFlags) (*serverIdentity, error) {
	s := &serverIdentity{path: f.grpcTLSCert, ca: f.grpcServerCA, name: f.grpcServerName}
	if s.ca != "" {
		if f.grpcTLSKey != s.path {
			return nil, fmt.Errorf("rotation requires a single 0600 PEM bundle for --grpc-tls-cert and --grpc-tls-key")
		}
		return s, s.refresh()
	}
	pair, err := auth.LoadX509KeyPair(f.grpcTLSCert, f.grpcTLSKey)
	if err != nil {
		return nil, err
	}
	leaf, err := x509.ParseCertificate(pair.Certificate[0])
	if err != nil {
		return nil, err
	}
	pair.Leaf = leaf
	s.active.Store(&pair)
	return s, nil
}

func (s *serverIdentity) get(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	return s.active.Load(), nil
}

func (s *serverIdentity) refresh() error {
	info, err := os.Lstat(s.path)
	if err != nil {
		return err
	}
	if !s.failed.Load() && s.observed != nil && os.SameFile(info, s.observed) &&
		info.ModTime().Equal(s.observed.ModTime()) && info.Mode() == s.observed.Mode() && info.Size() == s.observed.Size() {
		return nil
	}
	data, err := auth.ReadSecretFile(s.path)
	if err != nil {
		return err
	}
	pair, err := tls.X509KeyPair(data, data)
	if err != nil {
		return err
	}
	if err := certstore.Verify(&pair, s.ca, s.name, time.Now()); err != nil {
		return err
	}
	s.active.Store(&pair)
	s.observed = info
	return nil
}

func (s *serverIdentity) watch(ctx context.Context) {
	ticker := time.NewTicker(10 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			err := s.refresh()
			wasFailed := s.failed.Swap(err != nil)
			if err != nil && !wasFailed {
				slog.Error("gRPC certificate reload failed; keeping active identity", "error", err)
			} else if err == nil && wasFailed {
				slog.Info("gRPC certificate reload recovered")
			}
		}
	}
}

func (s *serverIdentity) writeMetrics(b *strings.Builder) {
	if s == nil {
		return
	}
	const expiry = "arca_router_grpc_certificate_not_after_seconds"
	writeMetricHelp(b, expiry, "Expiry of the active gRPC server leaf certificate as Unix time.")
	writeMetricType(b, expiry, "gauge")
	writeMetricValue(b, expiry, float64(s.active.Load().Leaf.NotAfter.Unix()))
	if s.ca != "" {
		const failed = "arca_router_grpc_certificate_reload_failed"
		writeMetricHelp(b, failed, "Whether the latest gRPC certificate reload check failed.")
		writeMetricType(b, failed, "gauge")
		writeMetricBool(b, failed, s.failed.Load())
	}
}
