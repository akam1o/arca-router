// Package certstore validates gRPC server identities before publication.
package certstore

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"os"
	"time"

	"github.com/akam1o/arca-router/internal/privatefile"
	"github.com/akam1o/arca-router/pkg/auth"
)

// Verify checks the server identity against explicit server trust roots.
// These are independent of the CAs authorizing inbound mTLS clients.
func Verify(pair *tls.Certificate, caPath, name string, now time.Time) error {
	if name == "" || caPath == "" || len(pair.Certificate) == 0 {
		return fmt.Errorf("server certificate, trust roots and server name required")
	}
	data, err := os.ReadFile(caPath)
	if err != nil {
		return err
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(data) {
		return fmt.Errorf("invalid server CA")
	}
	chain := x509.NewCertPool()
	for i, der := range pair.Certificate {
		cert, err := x509.ParseCertificate(der)
		if err != nil {
			return err
		}
		if i == 0 {
			pair.Leaf = cert
		} else {
			chain.AddCert(cert)
		}
	}
	_, err = pair.Leaf.Verify(x509.VerifyOptions{DNSName: name, Roots: roots, Intermediates: chain, CurrentTime: now})
	return err
}

// Stage writes a single private PEM bundle so the operator can activate both
// halves of the pair with one rename, after reviewing the new identity.
func Stage(certPath, keyPath, caPath, name, destination string) error {
	pair, err := auth.LoadX509KeyPair(certPath, keyPath)
	if err != nil {
		return err
	}
	if err := Verify(&pair, caPath, name, time.Now()); err != nil {
		return err
	}
	var bundle []byte
	for _, der := range pair.Certificate {
		bundle = append(bundle, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})...)
	}
	key, err := x509.MarshalPKCS8PrivateKey(pair.PrivateKey)
	if err != nil {
		return err
	}
	bundle = append(bundle, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: key})...)
	return privatefile.WriteNew(destination, "certificate", bundle)
}
