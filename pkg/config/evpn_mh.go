package config

import (
	"encoding/hex"
	"fmt"
	"net"
	"strings"
)

// ParseType3ESI returns the shared LACP system MAC and 24-bit discriminator.
func ParseType3ESI(esi string) ([6]byte, int, error) {
	var system [6]byte
	b, err := hex.DecodeString(strings.ReplaceAll(esi, ":", ""))
	if err != nil || len(b) != 10 || b[0] != 3 || net.HardwareAddr(b).String() != esi {
		return system, 0, fmt.Errorf("expected a type 3 ESI (03:xx:xx:xx:xx:xx:xx:xx:xx:xx)")
	}
	system = [6]byte(b[1:7])
	id := int(b[7])<<16 | int(b[8])<<8 | int(b[9])
	if system == [6]byte{} || system[0]&1 != 0 || id == 0 {
		return system, 0, fmt.Errorf("ESI requires a unicast system MAC and nonzero discriminator")
	}
	return system, id, nil
}

func (c *Config) validateEthernetSegments() error {
	owners := make(map[string]int)
	for id, v := range c.Protocols.EVPN.VNIs {
		if v == nil || (v.ESI == "" && v.DFPreference == 0 && v.RedundancyMode == "") {
			continue
		}
		if _, _, err := ParseType3ESI(v.ESI); err != nil {
			return fmt.Errorf("EVPN VNI %d: %w", id, err)
		}
		if other, ok := owners[v.ESI]; ok {
			return fmt.Errorf("EVPN VNIs %d and %d share ESI %s", id, other, v.ESI)
		}
		owners[v.ESI] = id
		if v.DFPreference < 1 || v.DFPreference > 65535 || (v.RedundancyMode != "all-active" && v.RedundancyMode != "single-active") {
			return fmt.Errorf("EVPN VNI %d: specify df-preference 1-65535 and redundancy-mode all-active or single-active", id)
		}
		port := c.Interfaces[v.AccessInterface]
		if v.Type != "l2" || port == nil || !port.LACP || v.VLANID != 0 || v.GatewayAddress != "" ||
			v.SourceInterface == "" || v.SourceAddress == "" || v.MulticastGroup != "" || v.RemoteVTEP != "" {
			return fmt.Errorf("EVPN VNI %d: ESI requires a dedicated untagged LACP access-interface and dynamic L2 VNI with explicit source", id)
		}
	}
	return nil
}
