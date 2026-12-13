package config

import (
	"fmt"
	"strconv"
)

// LinuxHTBEF opts in to the two-class Linux scheduler on AF_PACKET ports.
const LinuxHTBEF = "linux-htb-ef"

func ValidateScheduler(name string, rate, policing uint64) error {
	if name != LinuxHTBEF {
		return nil
	}
	if policing != 0 {
		return fmt.Errorf("%s cannot be combined with output policing", name)
	}
	if rate < 1000000 || rate > 1000000000 || rate%4000 != 0 {
		return fmt.Errorf("%s requires shaping-rate 1000000–1000000000 bits/s in steps of 4000", name)
	}
	return nil
}

// OutputPolicer is independent of shaping: excess traffic is discarded.
// An empty marking preserves DSCP, while "0" explicitly clears it.
type OutputPolicer struct {
	PolicingRate uint64 `json:"policing-rate,omitempty" xml:"policing-rate,omitempty"`
	BurstSize    uint64 `json:"burst-size,omitempty" xml:"burst-size,omitempty"`
	MarkDSCP     string `json:"mark-dscp,omitempty" xml:"mark-dscp,omitempty"`
}

func (p OutputPolicer) Validate() error {
	if p == (OutputPolicer{}) {
		return nil
	}
	if p.PolicingRate < 64000 || p.PolicingRate > 100000000000 || p.PolicingRate%1000 != 0 {
		return fmt.Errorf("policing-rate must be 64000–100000000000 bits/s in steps of 1000")
	}
	if p.BurstSize < 1500 || p.BurstSize > 1<<30 {
		return fmt.Errorf("burst-size must be 1500–1073741824 bytes")
	}
	if p.MarkDSCP != "" {
		if _, err := strconv.ParseUint(p.MarkDSCP, 10, 6); err != nil {
			return fmt.Errorf("mark-dscp must be 0–63")
		}
	}
	return nil
}
