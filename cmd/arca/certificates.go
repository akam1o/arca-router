package main

import (
	"crypto/sha256"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"os"
	"time"

	"github.com/akam1o/arca-router/internal/certstore"
)

func certificateCommand(args []string) (bool, error) {
	if len(args) < 3 || args[1] != "security" {
		return false, nil
	}
	if args[0] == "request" && args[2] == "certificate" {
		if len(args) != 9 || args[3] != "import" {
			return true, fmt.Errorf("usage: request security certificate import <chain> <key> <ca> <name> <new-bundle>")
		}
		return true, certstore.Stage(args[4], args[5], args[6], args[7], args[8])
	}
	if args[0] != "show" || args[2] != "certificates" {
		return false, nil
	}
	if len(args) < 4 || len(args) > 5 || len(args) == 5 && args[4] != "detail" {
		return true, fmt.Errorf("usage: show security certificates <pem> [detail]")
	}
	data, err := os.ReadFile(args[3])
	if err != nil {
		return true, err
	}
	now := time.Now()
	count := 0
	for {
		block, rest := pem.Decode(data)
		if block == nil {
			break
		}
		data = rest
		if block.Type != "CERTIFICATE" {
			continue
		}
		cert, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			return true, err
		}
		count++
		status := "valid time window"
		switch {
		case now.Before(cert.NotBefore):
			status = "not yet valid"
		case !now.Before(cert.NotAfter):
			status = "expired"
		case cert.NotAfter.Sub(now) <= 30*24*time.Hour:
			status = "expires within 30 days"
		}
		fmt.Printf("%d subject=%q expires=%s (%s)\n", count, cert.Subject.String(), cert.NotAfter.UTC().Format(time.RFC3339), status)
		if len(args) == 5 {
			fmt.Printf("  issuer=%q serial=%s valid-from=%s DNS=%q IP=%v SHA256=%x\n", cert.Issuer.String(), cert.SerialNumber, cert.NotBefore.UTC().Format(time.RFC3339), cert.DNSNames, cert.IPAddresses, sha256.Sum256(cert.Raw))
		}
	}
	if count == 0 {
		return true, fmt.Errorf("no PEM certificates found")
	}
	return true, nil
}
