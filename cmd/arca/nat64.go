package main

import (
	"context"
	"fmt"
)

func showNAT64(ctx context.Context, c showClient, args []string) error {
	if len(args) != 1 || (args[0] != "pool" && args[0] != "sessions") {
		return fmt.Errorf("usage: show nat64 pool|sessions")
	}
	detail := args[0] == "sessions"
	s, err := c.GetNAT64(ctx, detail)
	if err != nil {
		return err
	}
	if len(s.Pool) == 0 {
		fmt.Println("NAT64 pool not configured")
		return nil
	}
	fmt.Printf("NAT64: UDP timeout %ds\n", s.UdpTimeout)
	if detail {
		fmt.Println("Proto  Inside                                          Translated             Remote IPv4")
		for _, r := range s.Sessions {
			fmt.Printf("%-6d %-47s %-22s %s\n", r.Protocol, r.Inside, r.Translated, r.RemoteAddress)
		}
		if s.Truncated {
			fmt.Println("Showing first 256 sessions")
		}
	} else {
		fmt.Println("Pool address     Bindings  Sessions")
		for _, p := range s.Pool {
			fmt.Printf("%-16s %d %d\n", p.Address, p.Bindings, p.Sessions)
		}
	}
	return nil
}
