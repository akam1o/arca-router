// Package sqlitetest provides the common workload for SQLite storage tests.
package sqlitetest

import (
	"fmt"
	"strings"
)

func Host(i int) string { return fmt.Sprintf("lab-%06d", i) }

// StaticConfig returns a generator for fixed-size revisions and their route
// count. Only the hostname changes. Pad the final partial line with spaces.
func StaticConfig(size int) (func(int) string, int) {
	header := func(i int) string { return "set system host-name " + Host(i) + "\n" }
	var body strings.Builder
	for i := 0; ; i++ {
		line := fmt.Sprintf("set routing-options static route 10.%d.%d.%d/32 next-hop 192.0.2.2\n", i>>16, i>>8&255, i&255)
		remaining := size - len(header(0)) - body.Len()
		if len(line) > remaining {
			body.WriteString(strings.Repeat(" ", remaining))
			return func(i int) string { return header(i) + body.String() }, i
		}
		body.WriteString(line)
	}
}
