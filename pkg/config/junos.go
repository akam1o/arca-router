package config

import (
	"slices"
	"strconv"
	"strings"
)

// Some statements have another place or name in Junos. Those forms are
// accepted as well: the parser reads them, and candidate edits are rewritten
// here into the statement that arca-router keeps and displays.

// maxJunosRollbacks is the largest "system max-configuration-rollbacks".
const maxJunosRollbacks = 49

// junosStatement returns the arca-router statement for one written in its
// Junos form. A deleted statement is matched without its value.
func junosStatement(path []string, deleting bool) []string {
	switch {
	case hasWords(path, "system", "max-configuration-rollbacks"):
		retention := []string{"system", "configuration-database", "max-configurations"}
		if deleting {
			return retention
		}
		if len(path) == 3 {
			if n, ok := parseJunosRollbacks(path[2]); ok {
				return append(retention, strconv.Itoa(n))
			}
		}
	case hasWords(path, "routing-options", "validation"):
		if deleting {
			return []string{"protocols", "bgp", "rpki-cache"}
		}
		if len(path) == 8 && path[2] == "group" && path[4] == "session" && path[6] == "port" {
			return []string{"protocols", "bgp", "rpki-cache", path[5] + ":" + path[7]}
		}
	case hasWords(path, "routing-options", "rib") && len(path) > 5 && path[3] == "static" && path[4] == "route":
		if ribHoldsPrefix(path[2], path[5]) {
			return slices.Concat(path[:1], path[3:])
		}
	case len(path) > 5 && path[0] == "interfaces" && path[2] == "unit" && path[4] == "family" && path[5] == "iso":
		if deleting {
			return []string{"protocols", "isis", "net"}
		}
		if len(path) == 8 && path[6] == "address" {
			return []string{"protocols", "isis", "net", path[7]}
		}
	case hasWords(path, "firewall", "filter"):
		return slices.Concat([]string{"firewall", "family", "inet"}, path[1:])
	}
	return path
}

// parseJunosRollbacks converts the number of rollback configurations that
// Junos keeps next to the active one into the number of revisions to keep.
func parseJunosRollbacks(value string) (int, bool) {
	n, err := strconv.Atoi(value)
	if err != nil || n < 0 || n > maxJunosRollbacks {
		return 0, false
	}
	return n + 1, true
}

// ribHoldsPrefix reports whether a static route to prefix belongs in the
// Junos routing table.
func ribHoldsPrefix(table, prefix string) bool {
	switch table {
	case "inet.0":
		return !strings.Contains(prefix, ":")
	case "inet6.0":
		return strings.Contains(prefix, ":")
	}
	return false
}
