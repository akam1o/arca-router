package frr

import (
	"fmt"
	"slices"
	"strings"
)

func writeCoreConfig(b *strings.Builder, cfg *Config) {
	if i := cfg.ISIS; i != nil {
		fmt.Fprintf(b, "!\nrouter isis CORE\n net %s\n is-type level-2-only\n metric-style wide\nexit\n", i.NET)
		for _, name := range slices.Sorted(slices.Values(i.Interfaces)) {
			fmt.Fprintf(b, "!\ninterface %s\n ip router isis CORE\n isis network point-to-point\nexit\n", cfg.InterfaceMapping[name])
		}
		for _, name := range slices.Sorted(slices.Values(i.Passive)) {
			fmt.Fprintf(b, "!\ninterface %s\n ip router isis CORE\n isis passive\nexit\n", cfg.InterfaceMapping[name])
		}
	}
	if l := cfg.LDP; l != nil {
		fmt.Fprintf(b, "!\nmpls ldp\n router-id %s\n address-family ipv4\n  discovery transport-address %s\n", l.Transport, l.Transport)
		for _, name := range slices.Sorted(slices.Values(l.Interfaces)) {
			fmt.Fprintf(b, "  interface %s\n  exit\n", cfg.InterfaceMapping[name])
		}
		b.WriteString(" exit-address-family\nexit\n")
	}
}
