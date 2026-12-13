package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/netip"
	"os"
	"sort"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/akam1o/arca-router/internal/ipfix"
)

type talker struct {
	domain  uint32
	ingress uint32
	vrf     string
	source  netip.Addr
}
type volume struct{ packets, octets uint64 }
type talkerTable map[talker]volume

func (table talkerTable) add(r ipfix.Record, bindings map[uint32]string) error {
	vrf := bindings[r.Ingress]
	if r.HasVRF {
		vrf = strconv.FormatUint(uint64(r.VRF), 10)
	}
	if vrf == "" {
		vrf = "unknown"
	}
	k := talker{r.Domain, r.Ingress, vrf, r.Source}
	v, ok := table[k]
	if !ok && len(table) >= 65536 {
		return errors.New("too many sources; shorten --duration")
	}
	if v.octets+r.Octets < v.octets || v.packets+r.Packets < v.packets {
		return errors.New("IPFIX counter overflow")
	}
	table[k] = volume{v.packets + r.Packets, v.octets + r.Octets}
	return nil
}

func (table talkerTable) ranked() []talker {
	keys := make([]talker, 0, len(table))
	for k := range table {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		a, b := keys[i], keys[j]
		if a.domain != b.domain {
			return a.domain < b.domain
		}
		if a.ingress != b.ingress {
			return a.ingress < b.ingress
		}
		if a.vrf != b.vrf {
			return a.vrf < b.vrf
		}
		if table[a].octets != table[b].octets {
			return table[a].octets > table[b].octets
		}
		return a.source.Less(b.source)
	})
	return keys
}

func showTopTalkers(ctx context.Context, args []string) int {
	f := flag.NewFlagSet("show top-talkers", flag.ContinueOnError)
	listen := f.String("listen", "", "local collector IP:port")
	exporter := f.String("exporter", "", "allowed exporter IP")
	duration := f.Duration("duration", 30*time.Second, "collection window (maximum 5m)")
	limit := f.Int("limit", 10, "rows per ingress/VRF (1-100)")
	bindings := map[uint32]string{}
	f.Func("bind-vrf", "ingress-index=VRF for records without ingressVRFID (repeatable)", func(s string) error {
		idx, name, ok := strings.Cut(s, "=")
		n, err := strconv.ParseUint(idx, 10, 32)
		if !ok || err != nil || name == "" || strings.ContainsAny(name, " \n\r\t") || bindings[uint32(n)] != "" {
			return fmt.Errorf("invalid or duplicate binding %q", s)
		}
		bindings[uint32(n)] = name
		return nil
	})
	if err := f.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return ExitSuccess
		}
		return ExitUsageError
	}
	addr, err := netip.ParseAddrPort(*listen)
	src, e := netip.ParseAddr(*exporter)
	if err != nil || e != nil || addr.Port() == 0 || src.IsUnspecified() || src.IsMulticast() || addr.Addr().BitLen() != src.BitLen() || *duration <= 0 || *duration > 5*time.Minute || *limit < 1 || *limit > 100 || f.NArg() != 0 {
		f.Usage()
		return ExitUsageError
	}
	sock, err := net.ListenUDP("udp", net.UDPAddrFromAddrPort(addr))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return ExitOperationError
	}
	defer func() { _ = sock.Close() }()
	stop := context.AfterFunc(ctx, func() { _ = sock.Close() })
	defer stop()
	if err = sock.SetReadDeadline(time.Now().Add(*duration)); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return ExitOperationError
	}
	table := talkerTable{}
	var decoder ipfix.Decoder
	var peer netip.AddrPort
	buf := make([]byte, 65535)
	invalid := 0
	for {
		n, from, err := sock.ReadFromUDPAddrPort(buf)
		if errors.Is(err, os.ErrDeadlineExceeded) {
			break
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return ExitOperationError
		}
		if from.Addr().Unmap() != src.Unmap() || (peer.IsValid() && peer != from) {
			continue
		}
		records, err := decoder.Decode(buf[:n])
		if err != nil {
			invalid++
			continue
		}
		peer = from
		for _, r := range records {
			if err := table.add(r, bindings); err != nil {
				fmt.Fprintln(os.Stderr, err)
				return ExitOperationError
			}
		}
	}
	if invalid != 0 || decoder.Unresolved != 0 {
		fmt.Fprintf(os.Stderr, "Incomplete IPFIX window: %d invalid messages, %d unresolved data sets\n", invalid, decoder.Unresolved)
	}
	if len(table) == 0 {
		fmt.Fprintln(os.Stderr, "No usable IPFIX records; check the exporter and template interval")
		return ExitOperationError
	}
	w := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	if _, err := fmt.Fprintln(w, "DOMAIN\tINGRESS\tVRF\tSOURCE\tPACKETS\tOCTETS"); err != nil {
		return ExitOperationError
	}
	type group struct {
		domain uint32
		index  uint32
		vrf    string
	}
	seen := map[group]int{}
	for _, k := range table.ranked() {
		g := group{k.domain, k.ingress, k.vrf}
		if seen[g] >= *limit {
			continue
		}
		seen[g]++
		if _, err := fmt.Fprintf(w, "%d\t%d\t%s\t%s\t%d\t%d\n", k.domain, k.ingress, k.vrf, k.source, table[k].packets, table[k].octets); err != nil {
			return ExitOperationError
		}
	}
	if err := w.Flush(); err != nil {
		return ExitOperationError
	}
	return ExitSuccess
}
