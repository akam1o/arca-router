package frr

import "testing"

func TestParseFRRVersion(t *testing.T) {
	output := "% Can't open configuration file /etc/frr/vtysh.conf due to 'Permission denied'.\n" +
		"FRRouting 10.3 (router01) on Linux(6.12.121+deb13-amd64).\n"
	version, err := ParseFRRVersion(output)
	if err != nil {
		t.Fatalf("ParseFRRVersion() error = %v", err)
	}
	if version != (FRRVersion{Major: 10, Minor: 3}) {
		t.Fatalf("ParseFRRVersion() = %v, want 10.3", version)
	}
	if version.SupportsTransactionalBackend() {
		t.Fatal("FRR 10.3 SupportsTransactionalBackend() = true, want false")
	}
	if !(FRRVersion{Major: 9, Minor: 1}).SupportsTransactionalBackend() {
		t.Fatal("FRR 9.1 SupportsTransactionalBackend() = false, want true")
	}
	if (FRRVersion{Major: 8, Minor: 4}).SupportsTransactionalBackend() {
		t.Fatal("FRR 8.4 SupportsTransactionalBackend() = true, want false")
	}
	if _, err := ParseFRRVersion("vtysh: command not found"); err == nil {
		t.Fatal("ParseFRRVersion() error = nil for output without version")
	}
}
