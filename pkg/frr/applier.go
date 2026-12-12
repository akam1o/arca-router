package frr

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
)

// BackendMode selects how arca-router applies generated FRR configuration.
type BackendMode string

const (
	// BackendModeTransactional applies FRR changes through FRR's management
	// transaction commands. Experimental: FRR mgmtd does not manage bgpd,
	// ospfd, bfdd, or vrrpd.
	BackendModeTransactional BackendMode = "transactional"

	// BackendModeFile writes frr.conf and applies it with frr-reload.py. This is
	// the default backend.
	BackendModeFile BackendMode = "file"
)

// ParseBackendMode validates a user-facing FRR apply mode.
func ParseBackendMode(mode string) (BackendMode, error) {
	switch BackendMode(mode) {
	case BackendModeTransactional:
		return BackendModeTransactional, nil
	case BackendModeFile:
		return BackendModeFile, nil
	default:
		return "", fmt.Errorf("unsupported FRR apply mode %q (valid: transactional, file)", mode)
	}
}

// firstFRRVersionWithTransactionalSupport is the first FRR major release with
// mgmtd and `configure terminal file-lock`. Debian 12 ships FRR 8.4, which has
// no mgmtd. Even on FRR 9+, mgmtd only manages staticd, zebra, and RIP, so the
// transactional backend cannot apply BGP, OSPF, BFD, or VRRP and is
// experimental; the file backend is the default.
const firstFRRVersionWithTransactionalSupport = 9

var frrVersionPattern = regexp.MustCompile(`FRRouting (\d+)\.(\d+)`)

// FRRVersion is the major/minor version reported by vtysh.
type FRRVersion struct {
	Major int
	Minor int
}

func (v FRRVersion) String() string {
	return fmt.Sprintf("%d.%d", v.Major, v.Minor)
}

// SupportsTransactionalBackend reports whether this FRR release has the mgmtd
// candidate datastore the experimental transactional backend needs.
func (v FRRVersion) SupportsTransactionalBackend() bool {
	return v.Major >= firstFRRVersionWithTransactionalSupport
}

// ParseFRRVersion extracts the FRR version from `vtysh -c "show version"` output.
func ParseFRRVersion(output string) (FRRVersion, error) {
	match := frrVersionPattern.FindStringSubmatch(output)
	if match == nil {
		return FRRVersion{}, fmt.Errorf("FRR version not found in vtysh output")
	}
	major, err := strconv.Atoi(match[1])
	if err != nil {
		return FRRVersion{}, fmt.Errorf("parse FRR major version: %w", err)
	}
	minor, err := strconv.Atoi(match[2])
	if err != nil {
		return FRRVersion{}, fmt.Errorf("parse FRR minor version: %w", err)
	}
	return FRRVersion{Major: major, Minor: minor}, nil
}

// DetectFRRVersion asks the running FRR instance for its version through vtysh.
func DetectFRRVersion(ctx context.Context) (FRRVersion, error) {
	output, err := runVtyshMgmtCommand(ctx, "show version")
	if err != nil {
		return FRRVersion{}, fmt.Errorf("query FRR version: %w", err)
	}
	return ParseFRRVersion(string(output))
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
	if _, err := runVtyshMgmtSession(ctx, commands); err != nil {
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

// NewApplier creates an FRR applier for the selected backend.
func NewApplier(mode BackendMode) Applier {
	switch mode {
	case BackendModeFile:
		return NewFileApplier(NewReloader())
	case BackendModeTransactional:
		return NewTransactionalApplier(NewVtyshMgmtClient())
	default:
		return NewTransactionalApplier(NewVtyshMgmtClient())
	}
}

// FileApplier preserves the legacy config-file reload backend.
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
