// Package compat centralizes the compatibility policy that is shown by
// CLI preflight commands and mirrored in release documentation.
package compat

const (
	PolicyPhase               = "v1.8.x VPP 26.10"
	CurrentSQLiteSchema       = 3
	TelemetryEventSchema      = "arca.telemetry.v1"
	NMSOperationalSchema      = "arca.nms.operational.v1"
	NMSTelemetryCatalogSchema = "arca.nms.telemetry-catalog.v1"
	NMSTelemetrySchemaCatalog = "arca.nms.telemetry-schemas.v1"
	NMSTelemetrySnapshot      = "arca.nms.telemetry-snapshot.v1"
	AuditSchema               = "arca.audit.v1"
	GRPCAPIPackage            = "arca.router.v1"
	DeferredGateDocument      = "docs/operations/readiness.md"
)

// Policy describes the release compatibility guarantees for this build line.
type Policy struct {
	Phase                         string
	SupportedDirectUpgradeSources []string
	UnsupportedDirectUpgradeNote  string
	DowngradeNote                 string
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
		SupportedDirectUpgradeSources: []string{"v0.10.x", "v0.11.x", "v0.12.x", "v0.13.x", "v0.14.x", "v0.15.x", "v0.16.x", "v0.17.x", "v0.18.x", "v0.19.x", "v0.20.x", "v1.0.x", "v1.1.x", "v1.2.x", "v1.3.x", "v1.4.x", "v1.5.0", "v1.5.1", "v1.5.2", "v1.6.x", "v1.7.x"},
		UnsupportedDirectUpgradeNote:  "v0.9.x and older require an intermediate upgrade to v0.11.x before entering v1.x",
		DowngradeNote:                 "v1.7.x and older cannot read a configuration committed by v1.8.0 or later; restore the pre-upgrade datastore backup before downgrading",
		ConfigCompatibility:           "set-command syntax documented in earlier v1.x releases is still accepted and, since v1.8.0, stored in the Junos MX hierarchy; NETCONF configuration XML is unchanged; check feature prerequisites before upgrading",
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
			Supported: "Debian 12 (bookworm), Debian 13 (trixie), amd64",
			Required:  "systemd, dpkg",
			Notes:     "Debian amd64 packages only",
		},
		{
			Component: "VPP",
			Supported: "26.10 release series",
			Required:  "vpp, vpp-plugin-core, linux-cp plugin; vpp-drivers for avf",
			Notes:     "binapi is generated from VPP 26.10; other release series need regenerated binapi; MPLS requires the linux_nl last-label fix (FD.io 02ee58d565); SR-MPLS requires srmpls_plugin.so",
		},
		{
			Component: "FRR",
			Supported: "8.4+",
			Required:  "bgpd, ospfd, ospf6d, zebra, staticd, vrrpd, bfdd, frr-reload.py (frr-pythontools)",
			Notes:     "verified with Debian 12 FRR 8.4.4, Debian 13 FRR 10.3; use FRR 10.3 for MPLS L3VPN and enable isisd and ldpd for the core",
		},
		{
			Component: "SQLite datastore",
			Supported: "schema 1-3",
			Required:  "current schema 3",
			Notes:     "startup rebuilds schema 1-2; newer schemas are rejected; restore the matching pre-upgrade backup before downgrade",
		},
		{
			Component: "NETCONF",
			Supported: "base:1.0 and base:1.1",
			Required:  "candidate, validate, rollback-on-error, standard :xpath",
			Notes:     "standard :xpath is advertised by default with verified ncclient/libnetconf2 evidence; startup datastore is intentionally unsupported and unadvertised",
		},
	}
}

// DeferredCompatibilityGates lists checks not covered by the current lab evidence.
func DeferredCompatibilityGates() []string {
	return []string{
		"Debian 12: verify uninterrupted forwarding and clean Netlink delivery during 10,000-route changes with dynamic ARP",
	}
}
