package vpp

import (
	"strings"
	"testing"
)

func TestRouteSocketIdentity(t *testing.T) {
	const files = ` 15 0 461 0 0 socket:[15990] host-ens19 queue 0
 21 0 39 0 0 socket:[15997] linux-cp netlink route socket
`
	const table = `sk Eth Pid Groups Rmem Wmem Dump Locks Drops Inode
00000000905412e0 0 1 800405dd 0 0 0 2 99 13711
00000000f8e5b49c 0 3225420330 040405d7 0 0 0 2 7 15997
`
	if got, err := matchRouteSocket(files, table); err != nil || got != (RouteSocket{15997, 7}) {
		t.Fatalf("got %+v, %v", got, err)
	}
	for _, tc := range []struct{ files, table string }{
		{files + files, table},
		{files, strings.ReplaceAll(table, "15997", "15998")},
		{files, strings.ReplaceAll(table, "040405d7", "00000000")},
		{files, strings.ReplaceAll(table, "0 3225420330", "16 3225420330")},
		{files, strings.ReplaceAll(table, "7 15997", "-1 15997")},
		{"", table},
	} {
		if got, err := matchRouteSocket(tc.files, tc.table); err == nil {
			t.Fatalf("accepted unrelated or malformed socket: %+v", got)
		}
	}
}
