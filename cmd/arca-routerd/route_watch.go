package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/netip"
	"os/exec"
	"slices"
	"strings"
	"time"

	apiv1 "github.com/akam1o/arca-router/api/v1"
)

type prefixReader interface {
	LookupPrefix(context.Context, netip.Addr, netip.Prefix) (netip.Prefix, error)
}

func parseRouteWatch(raw string) ([]netip.Addr, error) {
	var targets []netip.Addr
	for _, part := range strings.Split(raw, ",") {
		addr, err := netip.ParseAddr(strings.TrimSpace(part))
		if err != nil || addr.Is4In6() || addr.Zone() != "" || !addr.IsGlobalUnicast() || slices.Contains(targets, addr) || len(targets) >= 8 {
			return nil, fmt.Errorf("route-watch requires 1–8 distinct unicast IP addresses")
		}
		targets = append(targets, addr)
	}
	return targets, nil
}

func (m *routeMonitor) routes() []*apiv1.RouteWatchStatus {
	if m != nil {
		if rows := m.watches.Load(); rows != nil {
			return *rows
		}
	}
	return nil
}

func matchedPrefix(dst netip.Addr, raw string) string {
	if raw == "default" {
		return netip.PrefixFrom(dst, 0).Masked().String()
	}
	if raw == dst.String() {
		return netip.PrefixFrom(dst, dst.BitLen()).String()
	}
	if p, err := netip.ParsePrefix(raw); err == nil && p.Contains(dst) {
		return p.Masked().String()
	}
	return ""
}

func zebraMatch(dst netip.Addr, data []byte) string {
	var routes map[string][]struct {
		Selected bool `json:"selected"`
	}
	if json.Unmarshal(data, &routes) != nil {
		return ""
	}
	var match string
	for prefix, entries := range routes {
		for _, r := range entries {
			if r.Selected {
				if match != "" {
					return ""
				}
				match = matchedPrefix(dst, prefix)
			}
		}
	}
	return match
}

func linuxMatch(dst netip.Addr, data []byte) string {
	var rows []struct {
		Dst   string          `json:"dst"`
		Table json.RawMessage `json:"table"`
	}
	if json.Unmarshal(data, &rows) != nil || len(rows) != 1 {
		return ""
	}
	switch string(rows[0].Table) {
	case "", "254", `"main"`:
		return matchedPrefix(dst, rows[0].Dst)
	}
	return ""
}

func sampleRoute(ctx context.Context, dst netip.Addr, reader prefixReader) *apiv1.RouteWatchStatus {
	family, flag := "ip", "-4"
	if dst.Is6() {
		family, flag = "ipv6", "-6"
	}
	row := &apiv1.RouteWatchStatus{Destination: dst.String()}
	cmd := "show " + family + " route " + dst.String() + " json"
	if data, err := exec.CommandContext(ctx, "/usr/bin/vtysh", "-d", "zebra", "-c", cmd).Output(); err == nil {
		row.ZebraPrefix = zebraMatch(dst, data)
	}
	if data, err := exec.CommandContext(ctx, "/usr/sbin/ip", "-j", flag, "route", "get", "fibmatch", dst.String()).Output(); err == nil {
		row.KernelPrefix = linuxMatch(dst, data)
	}
	var cover netip.Prefix
	if row.ZebraPrefix != "" && row.ZebraPrefix == row.KernelPrefix {
		cover, _ = netip.ParsePrefix(row.ZebraPrefix)
	}
	if p, err := reader.LookupPrefix(ctx, dst, cover); err == nil && p.Contains(dst) {
		row.VppPrefix = p.Masked().String()
	}
	row.CheckedUnix = time.Now().Unix()
	return row
}

// Require two consecutive differences. A failed query neither proves a
// difference nor clears an incident that has already been confirmed.
func classifyRoute(row, prev *apiv1.RouteWatchStatus) {
	row.LastMismatchUnix = prev.GetLastMismatchUnix()
	row.LastRecoveryUnix = prev.GetLastRecoveryUnix()
	open := row.LastMismatchUnix > row.LastRecoveryUnix
	switch {
	case row.ZebraPrefix == "" || row.KernelPrefix == "" || row.VppPrefix == "":
		row.State = "unavailable"
	case row.ZebraPrefix == row.KernelPrefix && row.KernelPrefix == row.VppPrefix:
		row.State = "ok"
		if open {
			row.LastRecoveryUnix = row.CheckedUnix
		}
	case open:
		row.State = "mismatch"
	case prev.GetState() == "pending":
		row.State = "mismatch"
		row.LastMismatchUnix = prev.CheckedUnix
	default:
		row.State = "pending"
	}
}

func (m *routeMonitor) watchRoutes(ctx context.Context, targets []netip.Addr, reader prefixReader) {
	m.runRouteWatch(ctx, targets, func(ctx context.Context, dst netip.Addr) *apiv1.RouteWatchStatus {
		return sampleRoute(ctx, dst, reader)
	})
}

func (m *routeMonitor) runRouteWatch(ctx context.Context, targets []netip.Addr, sample func(context.Context, netip.Addr) *apiv1.RouteWatchStatus) {
	const period = 5 * time.Second
	firstTick := time.Now().Add(period)
	ticker := time.NewTicker(period)
	defer ticker.Stop()
	// Zebra may not have learned the connected IPv6 prefix at daemon startup.
	// Keep the regular ticker anchored and serialize all queries.
	retries := 3
	retrying := false
	for ctx.Err() == nil {
		prev := m.routes()
		rows := make([]*apiv1.RouteWatchStatus, len(targets))
		unavailable := false
		for i, dst := range targets {
			if ctx.Err() != nil {
				return
			}
			var last *apiv1.RouteWatchStatus
			if i < len(prev) {
				last = prev[i]
			}
			// Published rows are immutable. Reuse skipped rows without
			// advancing their timestamps or confirming a pending mismatch.
			if retrying && (last.GetState() != "unavailable" || time.Until(firstTick) < time.Second) {
				rows[i] = last
				continue
			}
			query, cancel := context.WithTimeout(ctx, time.Second)
			rows[i] = sample(query, dst)
			cancel()
			classifyRoute(rows[i], last)
			unavailable = unavailable || rows[i].State == "unavailable"
		}
		if ctx.Err() != nil {
			return
		}
		m.watches.Store(&rows)
		var retry <-chan time.Time
		if retries > 0 && unavailable && time.Until(firstTick) >= 2*time.Second {
			retry = time.After(time.Second)
		}
		select {
		case <-ctx.Done():
			return
		case <-retry:
			retries--
			retrying = true
		case <-ticker.C:
			retries = 0
			retrying = false
		}
	}
}

func writeRouteWatchMetrics(b *strings.Builder, rows []*apiv1.RouteWatchStatus) {
	if len(rows) == 0 {
		return
	}
	const available = "arca_router_route_watch_prefix_available"
	const equal = "arca_router_route_watch_prefix_equal"
	names := [...]string{"zebra", "linux", "vpp"}
	for _, key := range []string{available, equal} {
		if key == available {
			writeMetricHelp(b, key, "Whether the source returned a usable covering prefix.")
		} else {
			writeMetricHelp(b, key, "Whether two available covering prefixes agree. Absent if either is unavailable.")
		}
		writeMetricType(b, key, "gauge")
		for _, row := range rows {
			prefixes := [...]string{row.ZebraPrefix, row.KernelPrefix, row.VppPrefix}
			for i, prefix := range prefixes {
				if key == available {
					writeMetricBool(b, fmt.Sprintf(`%s{destination=%q,source=%q}`, key, row.Destination, names[i]), prefix != "")
					continue
				}
				for j := range i {
					if prefix != "" && prefixes[j] != "" {
						writeMetricBool(b, fmt.Sprintf(`%s{destination=%q,pair="%s_%s"}`, key, row.Destination, names[j], names[i]), prefix == prefixes[j])
					}
				}
			}
		}
	}
	for _, metric := range []struct {
		name, help string
		value      func(*apiv1.RouteWatchStatus) int64
	}{
		{"checked_timestamp_seconds", "Last attempted prefix comparison.", (*apiv1.RouteWatchStatus).GetCheckedUnix},
		{"last_mismatch_timestamp_seconds", "First sample of the last confirmed mismatch.", (*apiv1.RouteWatchStatus).GetLastMismatchUnix},
		{"last_recovery_timestamp_seconds", "Last confirmed return to matching prefixes.", (*apiv1.RouteWatchStatus).GetLastRecoveryUnix},
		{"state", "Current prefix comparison state.", nil},
	} {
		key := "arca_router_route_watch_" + metric.name
		writeMetricHelp(b, key, metric.help)
		writeMetricType(b, key, "gauge")
		for _, row := range rows {
			if metric.value != nil {
				writeMetricValue(b, fmt.Sprintf(`%s{destination=%q}`, key, row.Destination), float64(metric.value(row)))
				continue
			}
			for _, state := range []string{"ok", "pending", "mismatch", "unavailable"} {
				writeMetricBool(b, fmt.Sprintf(`%s{destination=%q,state=%q}`, key, row.Destination, state), row.State == state)
			}
		}
	}
}
