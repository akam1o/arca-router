package main

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/akam1o/arca-router/internal/compat"
	"github.com/akam1o/arca-router/internal/model"
	grpcclient "github.com/akam1o/arca-router/internal/northbound/grpc"
)

func upgradePreflightLines(ctx context.Context, client showClient) ([]string, error) {
	return upgradePreflightLinesWithOptions(ctx, client, upgradePreflightOptions{})
}

type upgradePreflightOptions struct {
	BackupPath  string
	Remote      bool
	RmemMaxPath string
	VPPFeatures func(context.Context) ([]byte, error)
}

func parseUpgradePreflightOptions(flags *cliFlags, args []string) (upgradePreflightOptions, error) {
	options := upgradePreflightOptions{
		Remote:      flags != nil && strings.TrimSpace(flags.grpcAddress) != "",
		RmemMaxPath: "/proc/sys/net/core/rmem_max",
		VPPFeatures: localVPPFeatures,
	}
	if len(args) == 1 && args[0] == "upgrade" {
		return options, nil
	}
	if len(args) == 3 && args[0] == "upgrade" && args[1] == "backup" {
		options.BackupPath = args[2]
		return options, nil
	}
	return upgradePreflightOptions{}, errors.New(checkUpgradeUsage)
}

func upgradePreflightLinesWithOptions(ctx context.Context, client showClient, options upgradePreflightOptions) ([]string, error) {
	runningText, runningVersion, err := client.GetRunning(ctx)
	if err != nil {
		return nil, fmt.Errorf("load running configuration: %w", err)
	}

	lines := []string{"upgrade preflight:"}
	warnings := 0
	var runningACLs, archiveACLs []string
	if strings.TrimSpace(runningText) == "" {
		lines, warnings = appendUpgradePreflightWarning(lines, warnings, "running configuration is empty")
	} else {
		lines = append(lines, fmt.Sprintf("  running config: version %d, %d bytes", runningVersion, len(runningText)))
		if cfg, err := parseValidatedConfiguration(runningText); err != nil {
			lines, warnings = appendUpgradePreflightWarning(lines, warnings, "running configuration validation failed: "+err.Error())
		} else {
			lines = append(lines, "  running validation: ok")
			for _, requirement := range coreUpgradeRequirements(cfg) {
				lines, warnings = appendUpgradePreflightWarning(lines, warnings, requirement)
			}
			runningACLs = ipv6OutputFilterUnits(cfg)
			// The CLI can run remotely. Never infer the router's sysctls
			// from the client host or assume which driver backs the port.
			if cfg.Protocols != nil && cfg.Protocols.VRRP != nil {
				ports := map[string]bool{}
				ports6 := map[string]bool{}
				for _, group := range cfg.Protocols.VRRP.Groups {
					ip, err := netip.ParseAddr(group.VirtualAddress)
					if err != nil {
						continue
					}
					if ip.Unmap().Is4() {
						ports[group.Interface] = true
					} else {
						ports6[group.Interface] = true
					}
				}
				if len(ports) > 0 {
					lines, warnings = appendUpgradePreflightWarning(lines, warnings,
						"IPv4 VRRP on "+strings.Join(slices.Sorted(maps.Keys(ports)), ", ")+": if using AF_PACKET, verify tc flower/mirred, effective LCP parent arp_ignore=1 and non-strict macvlan rp_filter on both routers before upgrade")
				}
				if len(ports6) > 0 {
					lines, warnings = appendUpgradePreflightWarning(lines, warnings,
						"IPv6 VRRP on "+strings.Join(slices.Sorted(maps.Keys(ports6)), ", ")+": if using AF_PACKET, verify IPv6 on LCP parents and reserve tc flower/mirred ingress preferences 43000+VRID and 44000+VRID on both routers")
				}
			}
		}
	}
	lines = append(lines, upgradeCompatibilityPreflightLines()...)

	rollbackCommitID, rollbackConfigText, ok, err := latestRollbackArchiveText(ctx, client)
	if err != nil {
		lines, warnings = appendUpgradePreflightWarning(lines, warnings, "rollback archive check failed: "+err.Error())
	} else if !ok {
		lines, warnings = appendUpgradePreflightWarning(lines, warnings, "no rollback archive entries available")
	} else if strings.TrimSpace(rollbackConfigText) == "" {
		lines, warnings = appendUpgradePreflightWarning(lines, warnings, "latest rollback archive has no config text")
	} else {
		lines = append(lines, fmt.Sprintf("  rollback archive: latest commit %s available", shortCommitID(rollbackCommitID)))
		if cfg, err := parseRestorableConfiguration(rollbackConfigText); err != nil {
			lines, warnings = appendUpgradePreflightWarning(lines, warnings, "latest rollback archive validation failed: "+err.Error())
		} else {
			lines = append(lines, "  rollback archive validation: ok")
			archiveACLs = ipv6OutputFilterUnits(cfg)
		}
	}
	if len(runningACLs) > 0 || len(archiveACLs) > 0 {
		var targets []string
		if len(runningACLs) > 0 {
			targets = append(targets, strings.Join(runningACLs, ", "))
		}
		archiveACLs = slices.DeleteFunc(archiveACLs, func(unit string) bool {
			_, found := slices.BinarySearch(runningACLs, unit)
			return found
		})
		if len(archiveACLs) > 0 {
			targets = append(targets, "latest rollback archive: "+strings.Join(archiveACLs, ", "))
		}
		label := "IPv6 output ACL on " + strings.Join(targets, "; ") + ": "
		status := ""
		if !options.Remote && options.VPPFeatures != nil {
			features, err := options.VPPFeatures(ctx)
			status = ipv6PuntStatus(features, err)
		}
		if status == "ok" {
			lines = append(lines, "  "+label+"local ip6-punt order: ok")
		} else {
			if status != "" {
				label += "local ip6-punt order: " + status + "; "
			}
			lines, warnings = appendUpgradePreflightWarning(lines, warnings,
				label+"check 'vppctl show features': under ip6-punt, expect ip6-punt-acl before ip6-punt-policer, then ip6-punt-redirect and error-punt last")
		}
	}

	catalog, err := client.GetTelemetryCatalog(ctx)
	if err != nil {
		lines, warnings = appendUpgradePreflightWarning(lines, warnings, "telemetry catalog check failed: "+err.Error())
	} else if catalog.EventSchemaVersion == "" || catalog.Encoding == "" || len(catalog.Paths) == 0 {
		lines, warnings = appendUpgradePreflightWarning(lines, warnings, "telemetry catalog is incomplete")
	} else {
		lines = append(lines, fmt.Sprintf("  telemetry catalog: %d paths, schema %s, encoding %s",
			len(catalog.Paths), catalog.EventSchemaVersion, catalog.Encoding))
		for _, issue := range upgradeTelemetryIssues(catalog) {
			lines, warnings = appendUpgradePreflightWarning(lines, warnings, issue)
		}
	}

	cosInfo, err := client.GetClassOfService(ctx)
	if err != nil {
		lines, warnings = appendUpgradePreflightWarning(lines, warnings, "qos capability check failed: "+err.Error())
	} else if cosInfo == nil || cosInfo.Capabilities == nil {
		lines, warnings = appendUpgradePreflightWarning(lines, warnings, "qos capability snapshot unavailable")
	} else {
		capabilities := cosInfo.Capabilities
		lines = append(lines,
			fmt.Sprintf("  qos metadata binding: %s", yesNo(capabilities.MetadataBindingSupported)),
			fmt.Sprintf("  qos scheduler: %s", yesNo(capabilities.QueueSchedulerSupported)),
			fmt.Sprintf("  qos policer: %s", yesNo(capabilities.PolicerSupported)),
			fmt.Sprintf("  qos counters: %s", yesNo(capabilities.CountersSupported)),
		)
		if capabilities.LastError != "" {
			lines, warnings = appendUpgradePreflightWarning(lines, warnings, "qos capability detector reported: "+capabilities.LastError)
		}
	}

	if options.BackupPath != "" {
		lines, warnings = appendUpgradeBackupPathCheck(lines, warnings, options.BackupPath)
	}
	if options.Remote {
		lines, warnings = appendUpgradePreflightWarning(lines, warnings,
			"package preflight skipped over TCP; run 'arca check upgrade' via the router's local Unix socket")
	} else {
		packageLines, packageWarnings := upgradePackagePreflightLines()
		lines = append(lines, packageLines...)
		warnings += packageWarnings
		if options.RmemMaxPath != "" {
			lines, warnings = appendNetlinkBufferCheck(lines, warnings, options.RmemMaxPath)
		}
	}
	lines = append(lines, upgradeReleaseReadinessLines()...)
	lines = append(lines, upgradeRollbackGuidanceLines()...)

	if warnings == 0 {
		lines = append(lines, "  status: ready for package-specific upgrade checks")
	} else {
		lines = append(lines, fmt.Sprintf("  status: %d warning(s), review before upgrade", warnings))
	}
	lines = append(lines, "  next step: keep a fresh configuration backup and verify release-specific package notes")
	return lines, nil
}

func localVPPFeatures(ctx context.Context) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	return exec.CommandContext(ctx, "/usr/bin/vppctl", "-s", "/run/vpp/cli.sock", "show", "features").Output()
}

// Match the standard Ethernet profile in scripts/irb-lab.py. Other plugins
// may insert nodes, but error-punt must terminate this arc.
func ipv6PuntStatus(features []byte, err error) string {
	if err != nil {
		return "unavailable"
	}
	required := []string{"ip6-punt-acl", "ip6-punt-policer", "ip6-punt-redirect", "error-punt"}
	var observed []string
	var last string
	var active, found bool
	for line := range strings.SplitSeq(string(features), "\n") {
		node := strings.TrimSpace(line)
		if node == "" {
			continue
		}
		if line[0] != ' ' && line[0] != '\t' {
			active = node == "ip6-punt:"
			if active && found {
				return "unavailable"
			}
			found = found || active
		} else if active {
			last = node
			if slices.Contains(required, node) {
				observed = append(observed, node)
			}
		}
	}
	if last == "" {
		return "unavailable"
	}
	if last != "error-punt" || !slices.Equal(observed, required) {
		return "invalid"
	}
	return "ok"
}

func upgradeTelemetryIssues(live grpcclient.TelemetryCatalog) []string {
	target := grpcclient.NewTelemetryCatalog()
	var issues []string
	if live.EventSchemaVersion != target.EventSchemaVersion || live.Encoding != target.Encoding {
		issues = append(issues, fmt.Sprintf("telemetry event format differs from target %s (%s)", target.EventSchemaVersion, target.Encoding))
	}
	// Additive paths in either version are fine. Require the three paths
	// used by the readiness probes and compare contracts for shared paths.
	paths := make(map[string]grpcclient.TelemetryPathInfo, len(live.Paths))
	for _, path := range live.Paths {
		if _, exists := paths[path.Path]; exists {
			issues = append(issues, fmt.Sprintf("duplicate telemetry path %q", path.Path))
		}
		paths[path.Path] = path
	}
	for _, want := range target.Paths {
		got, ok := paths[want.Path]
		if !ok {
			switch want.Path {
			case "/system", "/interfaces", "/config/running":
				issues = append(issues, "missing telemetry path "+want.Path)
			}
			continue
		}
		if got.PayloadSchema != want.PayloadSchema || got.Cardinality != want.Cardinality {
			issues = append(issues, fmt.Sprintf("telemetry %s advertises %q (%q); target expects %s (%s)",
				want.Path, got.PayloadSchema, got.Cardinality, want.PayloadSchema, want.Cardinality))
		}
	}
	return issues
}

// The version string cannot identify a vendor backport. Report only the
// prerequisites selected by the validated running configuration.
func coreUpgradeRequirements(cfg *model.RouterConfig) []string {
	p := cfg.Protocols
	if p == nil {
		return nil
	}
	var checks []string
	if p.ISIS != nil {
		checks = append(checks, "IS-IS: verify isisd is enabled on the target router")
	}
	if p.LDP != nil {
		checks = append(checks, "LDP: verify ldpd is enabled on the target router")
	}
	if p.MPLS != nil && len(p.MPLS.Interfaces) > 0 {
		checks = append(checks, "MPLS: verify the target VPP linux_nl plugin includes the last-label withdrawal fix (FD.io 02ee58d565); the 26.10 version alone is insufficient")
	}
	if sr := p.SegmentRouting; sr != nil && len(sr.Labels) > 0 {
		checks = append(checks, "SR-MPLS: verify srmpls_plugin.so is enabled on the target router")
	}
	return checks
}

func ipv6OutputFilterUnits(cfg *model.RouterConfig) []string {
	var units []string
	for name, iface := range cfg.Interfaces {
		for unit, logical := range iface.Units {
			if inet6 := logical.Family["inet6"]; inet6 != nil && inet6.Output != "" {
				units = append(units, fmt.Sprintf("%s.%d", name, unit))
			}
		}
	}
	slices.Sort(units)
	return units
}

type upgradePackageCheck struct {
	Path        string
	Description string
	Directory   bool
	Executable  bool
}

func upgradePackagePreflightLines() ([]string, int) {
	return upgradePackagePreflightLinesWithRoot("")
}

func upgradePackagePreflightLinesWithRoot(root string) ([]string, int) {
	checks := []upgradePackageCheck{
		{Path: "/usr/sbin/arca-routerd", Description: "daemon binary", Executable: true},
		{Path: "/usr/bin/arca", Description: "CLI binary", Executable: true},
		{Path: "/usr/lib/systemd/system/arca-routerd.service", Description: "systemd unit"},
		{Path: "/etc/arca-router", Description: "configuration directory", Directory: true},
		{Path: "/var/lib/arca-router", Description: "state directory", Directory: true},
	}

	lines := []string{"  package preflight:"}
	if !packagedInstallDetected(root, checks) {
		return append(lines, "    packaged install paths: not detected; run package manager dry-run checks before deployment"), 0
	}

	warnings := 0
	for _, check := range checks {
		fullPath := rootedPackagePath(root, check.Path)
		info, err := os.Stat(fullPath)
		if err != nil {
			lines, warnings = appendUpgradePreflightWarning(lines, warnings, fmt.Sprintf("%s missing at %s", check.Description, check.Path))
			continue
		}
		kind := "file"
		if check.Directory {
			kind = "directory"
		}
		if (check.Directory && !info.IsDir()) || (!check.Directory && !info.Mode().IsRegular()) {
			lines, warnings = appendUpgradePreflightWarning(lines, warnings, fmt.Sprintf("%s at %s must be a %s", check.Description, check.Path, kind))
			continue
		}
		if check.Executable && info.Mode().Perm()&0111 == 0 {
			lines, warnings = appendUpgradePreflightWarning(lines, warnings, fmt.Sprintf("%s has no execute bits at %s", check.Description, check.Path))
			continue
		}
		lines = append(lines, fmt.Sprintf("    %s: %s present", check.Description, kind))
	}
	return lines, warnings
}

func packagedInstallDetected(root string, checks []upgradePackageCheck) bool {
	for _, check := range checks {
		if _, err := os.Stat(rootedPackagePath(root, check.Path)); err == nil {
			return true
		}
	}
	return false
}

func rootedPackagePath(root, path string) string {
	if strings.TrimSpace(root) == "" {
		return path
	}
	return filepath.Join(root, strings.TrimPrefix(path, string(os.PathSeparator)))
}

func upgradeRollbackGuidanceLines() []string {
	return []string{
		"  rollback guidance:",
		"    keep the pre-upgrade package artifact or repository pin available until post-upgrade validation passes",
		"    keep a fresh configuration backup and verify at least one rollback archive entry before replacing packages",
		"    a configuration export does not include history; for SQLite, save a consistent database snapshot before upgrading (scripts/backup-sqlite.py)",
		"    keep arca-routerd stopped while restoring the previous package and matching datastore; see docs/operations/maintenance.md",
	}
}

func upgradeReleaseReadinessLines() []string {
	return []string{
		"  release readiness:",
		fmt.Sprintf("    review measured scale, restart and HA limits in %s or docs/operations/readiness.ja.md", compat.DeferredGateDocument),
		"    attach package, compatibility, NETCONF and resource evidence before release sign-off",
		"    release sign-off must list owner, date, commit/tag, accepted warnings, and deferred gates",
	}
}

func upgradeCompatibilityPreflightLines() []string {
	policy := compat.CurrentPolicy()
	return []string{
		fmt.Sprintf("  compatibility phase: %s", policy.Phase),
		fmt.Sprintf("  supported direct upgrade sources: %s", strings.Join(policy.SupportedDirectUpgradeSources, ", ")),
		fmt.Sprintf("  unsupported direct upgrades: %s", policy.UnsupportedDirectUpgradeNote),
		fmt.Sprintf("  downgrade: %s", policy.DowngradeNote),
		fmt.Sprintf("  API compatibility: %s, %s", compat.GRPCAPIPackage, compat.TelemetryEventSchema),
		fmt.Sprintf("  datastore schema guard: SQLite schema 1-%d accepted", compat.CurrentSQLiteSchema),
		"  SQLite upgrade: stop all clients; allow 3x source size free (4x for schema 1) plus WAL headroom; downgrade requires a pre-upgrade backup",
		"  SQLite retention: 100 revisions including current by default; set --datastore-max-configurations=0 before startup to keep all",
	}
}

func appendNetlinkBufferCheck(lines []string, warnings int, path string) ([]string, int) {
	// Linux doubles SO_RCVBUF after applying rmem_max. Target 16 MiB effective.
	const request = 8 << 20
	raw, err := os.ReadFile(path)
	if err != nil {
		return appendUpgradePreflightWarning(lines, warnings, "cannot read net.core.rmem_max: "+err.Error())
	}
	limit, err := strconv.ParseUint(strings.TrimSpace(string(raw)), 10, 64)
	if err != nil {
		return appendUpgradePreflightWarning(lines, warnings, "invalid net.core.rmem_max")
	}
	msg := fmt.Sprintf("net.core.rmem_max=%d bytes (kernel ceiling, not the live VPP socket)", limit)
	if limit < request {
		return appendUpgradePreflightWarning(lines, warnings, msg+fmt.Sprintf(
			"; for bulk route changes test a ceiling of at least %d and VPP nl-rx-buffer-size %d; see docs/getting-started/vpp-setup-debian.md", request, request))
	}
	return append(lines, "  "+msg), warnings
}

func appendUpgradePreflightWarning(lines []string, warnings int, message string) ([]string, int) {
	return append(lines, "  warning: "+message), warnings + 1
}

func appendUpgradeBackupPathCheck(lines []string, warnings int, path string) ([]string, int) {
	if strings.TrimSpace(path) == "" {
		return appendUpgradePreflightWarning(lines, warnings, "backup path must not be empty")
	}
	if _, err := os.Lstat(path); err == nil {
		return appendUpgradePreflightWarning(lines, warnings, "backup path already exists: "+path)
	} else if !errors.Is(err, os.ErrNotExist) {
		return appendUpgradePreflightWarning(lines, warnings, "backup path cannot be checked: "+err.Error())
	}

	dir, name := filepath.Split(path)
	if name == "" {
		return appendUpgradePreflightWarning(lines, warnings, "backup path must name a file: "+path)
	}
	if dir == "" {
		dir = "."
	}
	if info, err := os.Stat(dir); err != nil {
		return appendUpgradePreflightWarning(lines, warnings, "backup directory unavailable: "+err.Error())
	} else if !info.IsDir() {
		return appendUpgradePreflightWarning(lines, warnings, "backup directory is not a directory: "+dir)
	}

	file, err := os.CreateTemp(dir, ".arca-upgrade-preflight-*.tmp")
	if err != nil {
		return appendUpgradePreflightWarning(lines, warnings, "backup directory is not writable: "+err.Error())
	}
	closeErr := file.Close()
	probePath := file.Name()
	linkErr := os.Link(probePath, probePath+".link")
	removeErr := os.Remove(probePath)
	if linkErr == nil {
		removeErr = errors.Join(removeErr, os.Remove(probePath+".link"))
	}
	if closeErr != nil {
		return appendUpgradePreflightWarning(lines, warnings, "backup path probe close failed: "+closeErr.Error())
	}
	if removeErr != nil {
		return appendUpgradePreflightWarning(lines, warnings, "backup path probe cleanup failed: "+removeErr.Error())
	}
	if linkErr != nil {
		return appendUpgradePreflightWarning(lines, warnings, "backup directory must support hard links: "+linkErr.Error())
	}

	return append(lines, "  backup path: writable "+path), warnings
}

func commitRollbackArchiveWarnings(ctx context.Context, client showClient) []string {
	_, configText, ok, err := latestRollbackArchiveText(ctx, client)
	if err != nil {
		return []string{"commit safety warning: rollback archive check failed: " + err.Error()}
	}
	if !ok {
		return []string{"commit safety warning: no rollback archive entry is available before commit"}
	}
	if strings.TrimSpace(configText) == "" {
		return []string{"commit safety warning: latest rollback archive has no config text"}
	}
	if err := validateRestorableConfigurationText(configText); err != nil {
		return []string{"commit safety warning: latest rollback archive validation failed: " + err.Error()}
	}
	return nil
}

func latestRollbackArchiveText(ctx context.Context, client showClient) (commitID, configText string, ok bool, err error) {
	history, err := client.ListHistory(ctx, 1, 0)
	if err != nil {
		return "", "", false, err
	}
	if len(history) == 0 {
		return "", "", false, nil
	}
	entry := history[0]
	detail, err := client.GetCommit(ctx, entry.CommitID)
	if err != nil {
		return "", "", true, err
	}
	commitID = detail.CommitID
	if commitID == "" {
		commitID = entry.CommitID
	}
	return commitID, detail.ConfigText, true, nil
}
