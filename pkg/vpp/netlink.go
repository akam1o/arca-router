package vpp

import (
	"context"
	"errors"
	"os"
	"strconv"
	"strings"

	"go.fd.io/govpp/binapi/vlib"
)

type RouteSocket struct {
	Inode uint64
	Drops uint64
}

type RouteSocketReader interface {
	RouteNetlinkSocket(context.Context) (RouteSocket, error)
}

// The Netlink port ID is not necessarily VPP's PID. Match the file registered
// by linux-cp instead; the service user need not read another process's fds.
func (c *govppClient) RouteNetlinkSocket(ctx context.Context) (RouteSocket, error) {
	if c.conn == nil {
		return RouteSocket{}, errors.New("no VPP connection")
	}
	reply, err := vlib.NewServiceClient(c.conn).CliInband(ctx, &vlib.CliInband{Cmd: "show file"})
	if err != nil {
		return RouteSocket{}, err
	}
	table, err := os.ReadFile("/proc/net/netlink")
	if err != nil {
		return RouteSocket{}, err
	}
	return matchRouteSocket(reply.Reply, string(table))
}

func matchRouteSocket(files, table string) (RouteSocket, error) {
	var inode string
	for line := range strings.SplitSeq(files, "\n") {
		fields := strings.Fields(line)
		if len(fields) != 10 || strings.Join(fields[6:], " ") != "linux-cp netlink route socket" {
			continue
		}
		if inode != "" || !strings.HasPrefix(fields[5], "socket:[") || !strings.HasSuffix(fields[5], "]") {
			return RouteSocket{}, errors.New("ambiguous VPP route socket")
		}
		inode = fields[5][8 : len(fields[5])-1]
	}
	id, err := strconv.ParseUint(inode, 10, 64)
	if err != nil || id == 0 {
		return RouteSocket{}, errors.New("missing VPP route socket")
	}
	return routeSocketByInode(id, table)
}

// SampleRouteSocket checks the previously identified socket without waiting
// for the VPP main loop, which can be stalled during notification overload.
func SampleRouteSocket(id uint64) (RouteSocket, error) {
	table, err := os.ReadFile("/proc/net/netlink")
	if err != nil {
		return RouteSocket{}, err
	}
	return routeSocketByInode(id, string(table))
}

func routeSocketByInode(id uint64, table string) (RouteSocket, error) {
	inode := strconv.FormatUint(id, 10)
	for line := range strings.SplitSeq(table, "\n") {
		fields := strings.Fields(line)
		if len(fields) != 10 || fields[9] != inode || fields[1] != "0" {
			continue
		}
		groups, err := strconv.ParseUint(fields[3], 16, 64)
		if err != nil || groups == 0 {
			break
		}
		drops, err := strconv.ParseUint(fields[8], 10, 64)
		if err != nil {
			return RouteSocket{}, err
		}
		return RouteSocket{Inode: id, Drops: drops}, nil
	}
	return RouteSocket{}, errors.New("VPP route socket missing or unsubscribed")
}
