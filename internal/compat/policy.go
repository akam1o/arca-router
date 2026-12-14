// Package compat centralizes the compatibility policy that is shown by
// CLI preflight commands and mirrored in release documentation.
package compat

const (
	PolicyPhase               = "v0.20.x VPP 26.10"
	CurrentSQLiteSchema       = 2
	TelemetryEventSchema      = "arca.telemetry.v1"
	NMSOperationalSchema      = "arca.nms.operational.v1"
	NMSTelemetryCatalogSchema = "arca.nms.telemetry-catalog.v1"
	NMSTelemetrySchemaCatalog = "arca.nms.telemetry-schemas.v1"
	NMSTelemetrySnapshot      = "arca.nms.telemetry-snapshot.v1"
	AuditSchema               = "arca.audit.v1"
	GRPCAPIPackage            = "arca.router.v1"
	DeferredGateDocument      = "docs/v0.11-deferred-gates.md"
)

// Policy describes the release compatibility guarantees for this build line.
type Policy struct {
	Phase                         string
	SupportedDirectUpgradeSources []string
	UnsupportedDirectUpgradeNote  string
	ConfigCompatibility           string
	CLICompatibility              string
	APIVersioning                 string
	DeprecationPolicy             string
}

// ComponentSupport describes one external compatibility dependency.
type ComponentSupport struct {
	Component string
	Supported string
	Required  string
	Notes     string
}

// CurrentPolicy returns the current compatibility policy.
func CurrentPolicy() Policy {
	return Policy{
		Phase:                         PolicyPhase,
		SupportedDirectUpgradeSources: []string{"v0.10.x", "v0.11.x", "v0.12.x", "v0.13.x", "v0.14.x", "v0.15.x", "v0.16.x", "v0.17.x", "v0.18.x", "v0.19.x"},
		UnsupportedDirectUpgradeNote:  "v0.9.x and older require an intermediate upgrade to v0.11.x before entering v0.20.x",
		ConfigCompatibility:           "documented set-command syntax and NETCONF configuration XML remain backward-compatible within v0.x unless a release note explicitly calls out a change",
		CLICompatibility:              "documented operational commands remain scriptable; automation should prefer gRPC, NETCONF, or schema-versioned NMS JSON where available",
		APIVersioning:                 "gRPC uses arca.router.v1; telemetry and NMS JSON schemas are additive within their v1 schema IDs",
		DeprecationPolicy:             "removals require release-note documentation and at least one minor release with a deprecation warning or compatibility alias",
	}
}

// ComponentMatrix returns the supported external dependency matrix.
func ComponentMatrix() []ComponentSupport {
	return []ComponentSupport{
		{
			Component: "Operating system",
			Supported: "Debian 12 (bookworm), Debian 13 (trixie), amd64; RHEL 10 family (AlmaLinux 10, Rocky Linux 10, RHEL 10), x86_64",
			Required:  "systemd, dpkg or rpm",
			Notes:     "packages are also published for Ubuntu 24.04 and the RHEL 9 family (el9)",
		},
		{
			Component: "VPP",
			Supported: "26.10 release series",
			Required:  "vpp, vpp-plugin-core (DEB) or vpp-plugins (RPM), linux-cp plugin; vpp-drivers for avf",
			Notes:     "binapi is generated from VPP 26.10; other release series need regenerated binapi; MPLS requires the linux_nl last-label fix (FD.io 02ee58d565); SR-MPLS requires srmpls_plugin.so",
		},
		{
			Component: "FRR",
			Supported: "8.4+",
			Required:  "bgpd, ospfd, ospf6d, zebra, staticd, vrrpd, bfdd, frr-reload.py (frr-pythontools on Debian, frr on RHEL)",
			Notes:     "verified with Debian 12 FRR 8.4.4, Debian 13 FRR 10.3 and AlmaLinux 10.3 FRR 10.6.1; use FRR 10.3 for MPLS L3VPN and enable isisd and ldpd for the core",
		},
		{
			Component: "SQLite datastore",
			Supported: "schema 1-2",
			Required:  "current schema 2",
			Notes:     "newer schemas are rejected so older binaries do not silently open a future datastore",
		},
		{
			Component: "NETCONF",
			Supported: "base:1.0 and base:1.1",
			Required:  "candidate, validate, rollback-on-error, standard :xpath",
			Notes:     "standard :xpath is advertised by default with verified ncclient/libnetconf2 evidence; startup datastore is intentionally unsupported and unadvertised",
		},
	}
}

// DeferredCompatibilityGates returns the release gates intentionally left out of
// v0.10 compatibility guarantees.
func DeferredCompatibilityGates() []string {
	return []string{
		"HA failover soak, FRR/VPP restart recovery, and 24-hour churn lab evidence",
	}
}
