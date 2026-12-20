package config

import (
	"fmt"
	"strconv"
)

const DefaultMaxConfigurations = 100

// A missing container selects the default. An explicit zero disables pruning.
type ConfigurationDatabase struct {
	MaxConfigurations int `json:"max-configurations"`
}

func (d *ConfigurationDatabase) Clone() *ConfigurationDatabase {
	if d == nil {
		return nil
	}
	copy := *d
	return &copy
}

func (d *ConfigurationDatabase) Validate() error {
	if d != nil && (d.MaxConfigurations < 0 || d.MaxConfigurations > 10000) {
		return fmt.Errorf("max-configurations must be 0 (unlimited) or 1..10000")
	}
	return nil
}

func ParseMaxConfigurations(value string) (int, error) {
	n, err := strconv.ParseUint(value, 10, 16)
	if err != nil || n > 10000 {
		return 0, fmt.Errorf("max-configurations must be 0 (unlimited) or 1..10000")
	}
	return int(n), nil
}

func RetentionReduced(old, next int) bool {
	return next != 0 && (old == 0 || next < old)
}
