package model

import (
	"strings"
	"testing"

	"github.com/akam1o/arca-router/pkg/config"
)

func TestRetentionRoundTrip(t *testing.T) {
	const prefix = "set system configuration-database max-configurations "
	for _, value := range []string{"0", "1", "100", "10000"} {
		legacy, err := config.NewParser(strings.NewReader(prefix + value)).Parse()
		if err != nil {
			t.Fatal(err)
		}
		cfg := FromLegacyConfig(legacy)
		cloned := cfg.Clone()
		cfg.System.ConfigurationDatabase.MaxConfigurations = -1
		if cfg.Validate() == nil {
			t.Fatal("accepted negative limit")
		}
		text, err := config.ToSetCommandsWithError(cloned.ToLegacyConfig())
		if err != nil || strings.TrimSpace(text) != prefix+value {
			t.Fatalf("round trip %q: %q %v", value, text, err)
		}
	}
	for _, bad := range []string{"", "-1", "10001", "1.5", "1 extra"} {
		if _, err := config.NewParser(strings.NewReader(prefix + bad)).Parse(); err == nil {
			t.Fatalf("accepted %q", bad)
		}
	}
}
