package main

import (
	"context"
	"fmt"
	"net/netip"
	"strconv"

	apiv1 "github.com/akam1o/arca-router/api/v1"
)

func parseForwardingPath(args []string) (*apiv1.GetForwardingPathRequest, error) {
	if len(args) < 4 || len(args)%2 != 0 || args[0] != "source" || args[2] != "destination" {
		return nil, fmt.Errorf("usage: show forwarding-path source <ip> destination <ip> [vrf <name>] [ingress <interface>] [protocol <name>] [source-port <n>] [destination-port <n>]")
	}
	src, err := netip.ParseAddr(args[1])
	if err != nil {
		return nil, err
	}
	dst, err := netip.ParseAddr(args[3])
	if err != nil || dst.BitLen() != src.BitLen() {
		return nil, fmt.Errorf("invalid destination or mismatched address families")
	}
	req := &apiv1.GetForwardingPathRequest{Source: src.String(), Destination: dst.String()}
	seen := make(map[string]bool)
	for i := 4; i < len(args); i += 2 {
		key, value := args[i], args[i+1]
		if seen[key] || value == "" {
			return nil, fmt.Errorf("duplicate or empty option %q", key)
		}
		seen[key] = true
		switch key {
		case "vrf":
			req.Vrf = value
		case "ingress":
			req.Ingress = value
		case "protocol":
			req.Protocol = value
		case "source-port", "destination-port":
			n, err := strconv.ParseUint(value, 10, 16)
			if err != nil {
				return nil, err
			}
			port := uint32(n)
			if key == "source-port" {
				req.SourcePort = &port
			} else {
				req.DestinationPort = &port
			}
		default:
			return nil, fmt.Errorf("unknown forwarding-path option %q", key)
		}
	}
	return req, nil
}

func showForwardingPath(ctx context.Context, client showClient, req *apiv1.GetForwardingPathRequest) error {
	output, err := client.GetForwardingPath(ctx, req)
	if err != nil {
		return err
	}
	fmt.Print(output)
	return nil
}
