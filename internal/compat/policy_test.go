package compat

import (
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// The policy went unchanged from v1.6.0 to v1.8.0, so tie it to the release
// that CHANGELOG.md names first.
func TestCurrentPolicyMatchesLatestRelease(t *testing.T) {
	changelog, err := os.ReadFile("../../CHANGELOG.md")
	if err != nil {
		t.Fatal(err)
	}
	release := regexp.MustCompile(`(?m)^## v(\d+)\.(\d+)\.\d+`).FindSubmatch(changelog)
	if release == nil {
		t.Fatal("CHANGELOG.md names no release")
	}
	major, minor := string(release[1]), string(release[2])
	if want := fmt.Sprintf("v%s.%s.x ", major, minor); !strings.HasPrefix(PolicyPhase, want) {
		t.Errorf("PolicyPhase = %q, want prefix %q", PolicyPhase, want)
	}
	previous, err := strconv.Atoi(minor)
	if err != nil || previous == 0 {
		return
	}
	want := fmt.Sprintf("v%s.%d.", major, previous-1)
	for _, source := range CurrentPolicy().SupportedDirectUpgradeSources {
		if strings.HasPrefix(source, want) {
			return
		}
	}
	t.Errorf("direct upgrade sources %v omit %sx", CurrentPolicy().SupportedDirectUpgradeSources, want)
}

func TestCurrentPolicyAdvertisesV1Compatibility(t *testing.T) {
	policy := CurrentPolicy()
	if policy.Phase != PolicyPhase {
		t.Fatalf("CurrentPolicy().Phase = %q, want %q", policy.Phase, PolicyPhase)
	}
	gotSources := strings.Join(policy.SupportedDirectUpgradeSources, ",")
	for _, want := range []string{"v0.10.x", "v0.11.x", "v0.12.x", "v0.13.x", "v0.14.x", "v0.15.x", "v0.16.x", "v0.17.x", "v0.18.x", "v0.19.x", "v0.20.x", "v1.0.x", "v1.1.x", "v1.2.x", "v1.3.x", "v1.4.x", "v1.5.0", "v1.5.1", "v1.5.2", "v1.6.x", "v1.7.x"} {
		if !strings.Contains(gotSources, want) {
			t.Fatalf("supported direct upgrade sources = %q, want %s", gotSources, want)
		}
	}
	if !strings.Contains(policy.DowngradeNote, "pre-upgrade datastore backup") {
		t.Fatalf("DowngradeNote = %q, want the backup requirement", policy.DowngradeNote)
	}
	for _, want := range []string{GRPCAPIPackage, "v1", "deprecation"} {
		if !strings.Contains(policy.APIVersioning+policy.DeprecationPolicy, want) {
			t.Fatalf("policy = %#v, want compatibility text containing %q", policy, want)
		}
	}
	if AuditSchema != "arca.audit.v1" {
		t.Fatalf("AuditSchema = %q, want arca.audit.v1", AuditSchema)
	}
}

func TestComponentMatrixIncludesDataplaneAndSchemaGuards(t *testing.T) {
	matrix := ComponentMatrix()
	byComponent := map[string]ComponentSupport{}
	for _, item := range matrix {
		byComponent[item.Component] = item
	}
	for _, want := range []string{"VPP", "FRR", "SQLite datastore", "NETCONF"} {
		if _, ok := byComponent[want]; !ok {
			t.Fatalf("ComponentMatrix() missing %s: %#v", want, matrix)
		}
	}
	if !strings.Contains(byComponent["SQLite datastore"].Notes, "newer schemas are rejected") {
		t.Fatalf("SQLite datastore notes = %q, want schema guardrail", byComponent["SQLite datastore"].Notes)
	}
	if !strings.Contains(byComponent["NETCONF"].Required+byComponent["NETCONF"].Notes, "standard :xpath") ||
		!strings.Contains(byComponent["NETCONF"].Notes, "advertised by default") ||
		!strings.Contains(byComponent["NETCONF"].Notes, "startup datastore is intentionally unsupported") {
		t.Fatalf("NETCONF notes = %q/%q, want standard :xpath default and startup non-support policy",
			byComponent["NETCONF"].Required, byComponent["NETCONF"].Notes)
	}
	if byComponent["VPP"].Supported != "26.10 release series" || byComponent["FRR"].Supported != "8.4+" {
		t.Fatalf("support matrix VPP/FRR = %q/%q, want 26.10 release series/8.4+",
			byComponent["VPP"].Supported, byComponent["FRR"].Supported)
	}
}

func TestDeferredCompatibilityGates(t *testing.T) {
	gates := strings.Join(DeferredCompatibilityGates(), "\n")
	for _, want := range []string{
		"10,000-route changes",
	} {
		if !strings.Contains(gates, want) {
			t.Fatalf("DeferredCompatibilityGates() = %q, want %q", gates, want)
		}
	}
	if strings.Contains(gates, "startup datastore") {
		t.Fatalf("DeferredCompatibilityGates() = %q, want startup datastore formalized as unsupported instead of deferred", gates)
	}
	if DeferredGateDocument != "docs/operations/readiness.md" {
		t.Fatalf("DeferredGateDocument = %q, want current validation results", DeferredGateDocument)
	}
}
