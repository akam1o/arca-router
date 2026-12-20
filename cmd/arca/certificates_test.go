package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCertificateWindowDisplay(t *testing.T) {
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	const day = 24 * time.Hour
	var bundle []byte
	bundle = append(bundle, pem.EncodeToMemory(&pem.Block{Type: "COMMENT", Bytes: []byte("ignored")})...)
	for i, days := range []int{-1, 7, 90, 180} {
		start := now.Add(-10 * day)
		if i == 3 {
			start = now.Add(day)
		}
		cert := &x509.Certificate{SerialNumber: big.NewInt(int64(i + 1)), Subject: pkix.Name{CommonName: "router"}, DNSNames: []string{"router.example"}, NotBefore: start, NotAfter: now.Add(time.Duration(days) * day)}
		der, err := x509.CreateCertificate(rand.Reader, cert, cert, pub, key)
		if err != nil {
			t.Fatal(err)
		}
		bundle = append(bundle, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})...)
	}
	path := filepath.Join(t.TempDir(), "chain.pem")
	if err := os.WriteFile(path, bundle, 0600); err != nil {
		t.Fatal(err)
	}
	sh := &interactiveShell{mode: modeOperational}
	cmd := "show security certificates " + path
	brief := commandOutput(t, sh, cmd)
	detail := commandOutput(t, sh, cmd+" detail")
	for i, label := range []string{"expired", "expires within 30 days", "valid time window", "not yet valid"} {
		lines := strings.Split(strings.TrimSpace(brief), "\n")
		if len(lines) != 4 || !strings.HasSuffix(lines[i], "("+label+")") || !strings.Contains(detail, lines[i]) {
			t.Fatalf("unexpected certificate summary: %s", brief)
		}
	}
	if strings.Contains(brief, "SHA256=") || strings.Count(detail, "SHA256=") != 4 || !strings.Contains(detail, `DNS=["router.example"]`) {
		t.Errorf("certificate details: %s", detail)
	}
	if code := runOneShotCommand(t.Context(), &cliFlags{}, []string{"show", "security", "certificates", path}); code != ExitSuccess {
		t.Errorf("exit %d", code)
	}
}

func TestCertificateCommandErrors(t *testing.T) {
	path := filepath.Join(t.TempDir(), "invalid.pem")
	for _, args := range [][]string{
		{"show", "security", "certificates"},
		{"show", "security", "certificates", path, "unknown"},
		{"show", "security", "certificates", path},
		{"request", "security", "certificate", "import"},
		{"request", "security", "certificate", "import", path, path, path, "router", path + ".out"},
	} {
		if handled, err := certificateCommand(args); !handled || err == nil {
			t.Errorf("%v: handled=%t err=%v", args, handled, err)
		}
	}
	for _, kind := range []string{"PUBLIC KEY", "CERTIFICATE"} {
		if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: kind, Bytes: []byte("invalid")}), 0600); err != nil {
			t.Fatal(err)
		}
		if code := runOneShotCommand(t.Context(), &cliFlags{}, []string{"show", "security", "certificates", path}); code != ExitOperationError {
			t.Errorf("%s: exit %d", kind, code)
		}
	}
}
