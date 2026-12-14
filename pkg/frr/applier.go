package frr

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"
)

// RefreshOriginPolicies replays retained Adj-RIB-In entries without
// resetting sessions or refreshing unrelated peers and outbound policies.
func RefreshOriginPolicies(ctx context.Context, cfg *Config) error {
	if cfg == nil || cfg.BGP == nil || cfg.BGP.RPKICache == "" {
		return nil
	}
	var failures []error
	for _, peer := range cfg.BGP.Neighbors {
		if !peer.SoftReconfigurationInbound {
			continue
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		addr, err := netip.ParseAddr(peer.IP)
		if err != nil || addr.Zone() != "" {
			return fmt.Errorf("invalid RPKI peer %q", peer.IP)
		}
		family := "ipv4"
		if addr.Is6() {
			family = "ipv6"
		}
		if _, err := runVtyshCommand(ctx, fmt.Sprintf("clear bgp %s unicast %s soft in", family, addr)); err != nil {
			failures = append(failures, fmt.Errorf("revalidate %s: %w", addr, err))
		}
	}
	return errors.Join(failures...)
}

// SoftRefreshBGP asks every BGP peer to resend its routes and re-advertises
// ours, so import and export policy changes take effect immediately as they do
// on Junos. FRR does not re-evaluate updates it already discarded, for example
// while `bgp ebgp-requires-policy` was in effect.
func SoftRefreshBGP(ctx context.Context, cfg *Config) error {
	commands := bgpSoftRefreshCommands(cfg)
	if len(commands) == 0 {
		return nil
	}
	if _, err := runVtyshSession(ctx, commands); err != nil {
		return fmt.Errorf("soft refresh BGP peers: %w", err)
	}
	return nil
}

func bgpSoftRefreshCommands(cfg *Config) []string {
	if cfg == nil || cfg.BGP == nil {
		return nil
	}
	instances := []string{""}
	for _, vrf := range cfg.VRFs {
		if vrf.ASN != 0 {
			instances = append(instances, "vrf "+vrf.Name+" ")
		}
	}
	var commands []string
	for _, instance := range instances {
		commands = append(commands, "clear bgp "+instance+"ipv4 unicast * soft")
		if cfg.BGP.IPv6Unicast {
			commands = append(commands, "clear bgp "+instance+"ipv6 unicast * soft")
		}
	}
	return commands
}

// Applier applies a generated FRR config through a concrete backend.
type Applier interface {
	ApplyConfig(ctx context.Context, configContent string, cfg *Config) error
}

// FileApplier writes frr.conf and applies it with frr-reload.py.
type FileApplier struct {
	reloader     *Reloader
	vrrpPreparer VRRPSystemPreparer
}

// NewFileApplier creates an applier backed by the existing Reloader.
func NewFileApplier(reloader *Reloader) *FileApplier {
	return NewFileApplierWithPreparer(reloader, NewIPVRRPSystemPreparer(nil))
}

// NewFileApplierWithPreparer creates a file applier with a custom VRRP preparer.
func NewFileApplierWithPreparer(reloader *Reloader, preparer VRRPSystemPreparer) *FileApplier {
	if reloader == nil {
		reloader = NewReloader()
	}
	return &FileApplier{reloader: reloader, vrrpPreparer: preparer}
}

// ApplyConfig writes, validates, and reloads the generated FRR config file.
func (a *FileApplier) ApplyConfig(ctx context.Context, configContent string, cfg *Config) error {
	if cfg != nil && (cfg.ISIS != nil || cfg.LDP != nil || cfg.hasEthernetSegments()) {
		out, err := runVtyshCommand(ctx, "show daemons")
		if err != nil {
			return fmt.Errorf("check core routing daemons: %w", err)
		}
		daemons := strings.Fields(string(out))
		if cfg.hasEthernetSegments() {
			for _, daemon := range []string{"mgmtd", "zebra", "bgpd"} {
				if !slices.Contains(daemons, daemon) {
					return fmt.Errorf("EVPN multihoming requires %s", daemon)
				}
			}
		}
		if cfg.ISIS != nil && !slices.Contains(daemons, "isisd") {
			return fmt.Errorf("IS-IS unavailable: enable isisd in /etc/frr/daemons")
		}
		if cfg.LDP != nil && !slices.Contains(daemons, "ldpd") {
			return fmt.Errorf("LDP unavailable: enable ldpd in /etc/frr/daemons")
		}
	}
	legacyRPKI := false
	// vtysh's offline syntax check knows RPKI commands even when bgpd
	// has not loaded the optional module. Check before overwriting frr.conf.
	if cfg != nil && cfg.BGP != nil && cfg.BGP.RPKICache != "" {
		if _, err := runVtyshCommand(ctx, "show rpki cache-server json"); err != nil {
			return fmt.Errorf("RPKI unavailable: enable the bgpd rpki module (-M rpki): %w", err)
		}
		version, err := runVtyshCommand(ctx, "show version")
		if err != nil {
			return fmt.Errorf("detect FRR cache syntax: %w", err)
		}
		adapted := adaptRPKICacheSyntax(configContent, string(version))
		legacyRPKI = adapted != configContent
		configContent = adapted
	}
	if err := prepareVRRPSystem(ctx, a.vrrpPreparer, cfg); err != nil {
		return err
	}
	if err := a.reloader.ApplyConfig(ctx, configContent); err != nil {
		return err
	}
	// FRR 8.4 can install the cache without firing the node-exit
	// callback. "rpki start" is a no-op if already running.
	if legacyRPKI {
		if _, err := runVtyshCommand(ctx, "rpki start"); err != nil {
			return fmt.Errorf("start FRR RPKI client: %w", err)
		}
	}
	return nil
}

// FRR 8.4 predates the explicit TCP transport keyword. Keep the canonical
// generated config intact so rollback uses the same runtime adaptation.
func adaptRPKICacheSyntax(content, version string) string {
	fields := strings.Fields(version)
	if len(fields) >= 2 && fields[0] == "FRRouting" && (fields[1] == "8.4" || strings.HasPrefix(fields[1], "8.4.")) {
		return strings.Replace(content, "\nrpki\n rpki cache tcp ", "\nrpki\n rpki cache ", 1)
	}
	return content
}

func prepareVRRPSystem(ctx context.Context, preparer VRRPSystemPreparer, cfg *Config) error {
	if cfg == nil {
		return nil
	}
	if err := validateVRRPConfig(cfg.VRRP); err != nil {
		return err
	}
	if preparer == nil {
		return nil
	}
	if err := preparer.Prepare(ctx, cfg); err != nil {
		return NewApplyError("prepare VRRP Linux interfaces", err)
	}
	return nil
}
