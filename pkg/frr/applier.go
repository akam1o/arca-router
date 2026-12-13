package frr

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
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
	// vtysh's offline syntax check knows RPKI commands even when bgpd
	// has not loaded the optional module. Check before overwriting frr.conf.
	if cfg != nil && cfg.BGP != nil && cfg.BGP.RPKICache != "" {
		if _, err := runVtyshCommand(ctx, "show rpki configuration"); err != nil {
			return fmt.Errorf("RPKI unavailable: enable the bgpd rpki module (-M rpki): %w", err)
		}
	}
	if err := prepareVRRPSystem(ctx, a.vrrpPreparer, cfg); err != nil {
		return err
	}
	return a.reloader.ApplyConfig(ctx, configContent)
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
