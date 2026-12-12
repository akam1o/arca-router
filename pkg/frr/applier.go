package frr

import (
	"context"
	"fmt"
)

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
