package frr

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/netip"
	"os/exec"
	"time"
)

// OriginValidation checks the current RTR data independently of the BGP
// Loc-RIB. Filtered paths are absent from that RIB. FRR's "show rpki prefix"
// omits covering records with a shorter maxLength, so stream the full table.
func OriginValidation(ctx context.Context, prefix string, asn uint32) (string, error) {
	p, err := netip.ParsePrefix(prefix)
	if err != nil || p != p.Masked() || p.Addr().Is4In6() || asn == 0 {
		return "", fmt.Errorf("expected a network prefix and nonzero origin AS")
	}
	path, err := lookupVtyshPath()
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, "-d", "bgpd", "-c", "show rpki prefix-table json")
	r, err := cmd.StdoutPipe()
	if err != nil {
		return "", err
	}
	if err = cmd.Start(); err != nil {
		return "", err
	}
	state, err := readOriginState(r, p, asn)
	if err != nil {
		cancel()
	}
	waitErr := cmd.Wait()
	if err != nil {
		return "", fmt.Errorf("read RPKI cache: %w", err)
	}
	if waitErr != nil {
		return "", fmt.Errorf("query RPKI cache: %w", waitErr)
	}
	return state, nil
}

func readOriginState(r io.Reader, p netip.Prefix, asn uint32) (string, error) {
	d := json.NewDecoder(r)
	if tok, err := d.Token(); err != nil || tok != json.Delim('{') {
		return "", fmt.Errorf("missing RPKI table")
	}
	state := ""
	for d.More() {
		key, err := d.Token()
		if err != nil {
			return "", err
		}
		if key != "prefixes" {
			var v json.RawMessage
			if err := d.Decode(&v); err != nil {
				return "", err
			}
			if key == "error" {
				return "", fmt.Errorf("FRR: %s", v)
			}
			continue
		}
		if tok, err := d.Token(); err != nil || tok != json.Delim('[') || state != "" {
			return "", fmt.Errorf("invalid RPKI table")
		}
		state = "unknown"
		for d.More() {
			var rec struct {
				Prefix                     netip.Addr
				PrefixLenMin, PrefixLenMax *int
				ASN                        *uint32
			}
			if err := d.Decode(&rec); err != nil {
				return "", err
			}
			if rec.ASN == nil || rec.PrefixLenMin == nil || rec.PrefixLenMax == nil || !rec.Prefix.IsValid() || *rec.PrefixLenMin < 0 || *rec.PrefixLenMax < *rec.PrefixLenMin || *rec.PrefixLenMax > rec.Prefix.BitLen() {
				return "", fmt.Errorf("malformed RPKI record")
			}
			if state == "valid" || *rec.PrefixLenMin > p.Bits() || !netip.PrefixFrom(rec.Prefix, *rec.PrefixLenMin).Contains(p.Addr()) {
				continue
			}
			state = "invalid"
			if *rec.ASN == asn && p.Bits() <= *rec.PrefixLenMax {
				state = "valid"
			}
		}
		if _, err := d.Token(); err != nil {
			return "", err
		}
	}
	if _, err := d.Token(); err != nil {
		return "", err
	}
	if _, err := d.Token(); err != io.EOF || state == "" {
		return "", fmt.Errorf("missing or invalid RPKI data")
	}
	return state, nil
}
