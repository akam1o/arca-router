package vpp

import (
	"math"
	"testing"

	"github.com/akam1o/arca-router/pkg/vpp/binapi/fib_types"
	"github.com/akam1o/arca-router/pkg/vpp/binapi/ip"
)

func TestAttachedNeighborComparison(t *testing.T) {
	sources := map[uint8]string{1: "adjacency", 2: "interface", 3: "CLI", 4: "API"}
	route := func(src uint8, indices ...uint32) ip.IPRouteV2 {
		r := ip.IPRouteV2{Src: src}
		for _, index := range indices {
			r.Paths = append(r.Paths, fib_types.FibPath{SwIfIndex: index})
		}
		return r
	}
	for _, tc := range []struct {
		name          string
		host, network ip.IPRouteV2
		want          bool
	}{
		{"learned", route(1, 7), route(2, 7), true},
		{"manual", route(3, 7), route(2, 7), false},
		{"programmed", route(4, 7), route(2, 7), false},
		{"unknown source", route(5, 7), route(2, 7), false},
		{"non-connected cover", route(1, 7), route(4, 7), false},
		{"different interface", route(1, 7), route(2, 8), false},
		{"unresolved", route(1, math.MaxUint32), route(2, math.MaxUint32), false},
		{"multipath", route(1, 7), route(2, 7, 8), false},
		{"no path", route(1), route(2, 7), false},
	} {
		if sameAttachedNetwork(tc.host, tc.network, sources) != tc.want {
			t.Errorf("%s: expected attached=%t", tc.name, tc.want)
		}
	}
}
