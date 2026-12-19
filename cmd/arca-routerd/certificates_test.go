package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/akam1o/arca-router/internal/certstore"
	"github.com/akam1o/arca-router/pkg/auth"
)

func TestVerifiedCertificateRotation(t *testing.T) {
	c1, k1, a1 := writeTestCertificateFiles(t)
	c2, k2, a2 := writeTestCertificateFiles(t)
	dir := t.TempDir()
	bundle := filepath.Join(dir, "active.pem")
	roots := filepath.Join(dir, "roots.pem")
	var data []byte
	for _, path := range []string{a1, a2} {
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		data = append(data, b...)
	}
	if err := os.WriteFile(roots, data, 0600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][4]string{{c1, k2, roots, "localhost"}, {c1, k1, a2, "localhost"}, {c1, k1, roots, "other"}} {
		if err := certstore.Stage(args[0], args[1], args[2], args[3], bundle); err == nil {
			t.Fatal("accepted invalid identity")
		}
	}
	if err := certstore.Stage(c1, k1, roots, "localhost", bundle); err != nil {
		t.Fatal(err)
	}
	if err := certstore.Stage(c2, k2, roots, "localhost", bundle); err == nil {
		t.Fatal("overwrote bundle")
	}
	f := &daemonFlags{grpcTLSKey: bundle, grpcTLSCert: bundle, grpcClientCA: a1, grpcServerCA: roots, grpcServerName: "localhost"}
	cfg, err := buildGRPCServerTLSConfig(f)
	if err != nil {
		t.Fatal(err)
	}
	old, err := cfg.GetCertificate(nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bundle, []byte("invalid"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := f.serverIdentity.refresh(); err == nil {
		t.Fatal("accepted malformed bundle")
	}
	if current, _ := cfg.GetCertificate(nil); current != old {
		t.Fatal("lost active identity")
	}
	next := filepath.Join(dir, "next.pem")
	if err := certstore.Stage(c2, k2, roots, "localhost", next); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(next, bundle); err != nil {
		t.Fatal(err)
	}
	if err := f.serverIdentity.refresh(); err != nil {
		t.Fatal(err)
	}
	current, err := cfg.GetCertificate(nil)
	if err != nil || bytes.Equal(old.Leaf.Raw, current.Leaf.Raw) {
		t.Fatal("failed to reload")
	}
	var b strings.Builder
	f.serverIdentity.writeMetrics(&b)
	if !strings.Contains(b.String(), "arca_router_grpc_certificate_reload_failed 0") || !strings.Contains(b.String(), "arca_router_grpc_certificate_not_after_seconds ") {
		t.Fatal(b.String())
	}
	pair, err := auth.LoadX509KeyPair(c1, k1)
	if err != nil {
		t.Fatal(err)
	}
	if err := certstore.Verify(&pair, roots, "localhost", time.Now().Add(2*time.Hour)); err == nil {
		t.Fatal("accepted expired certificate")
	}
}
