package main

import (
	"context"
	"fmt"
)

func showNAT44(ctx context.Context, c showClient, args []string) error {
	if len(args) != 1 || (args[0] != "pool" && args[0] != "sessions") {
		return fmt.Errorf("usage: show nat44 pool|sessions")
	}
	detail := args[0] == "sessions"
	s, err := c.GetNAT44(ctx, detail)
	if err != nil {
		return err
	}
	if s.SessionLimitPerThread == 0 {
		fmt.Println("NAT44 disabled")
		return nil
	}
	fmt.Printf("NAT44-ED: session limit %d per thread, UDP timeout %ds\n", s.SessionLimitPerThread, s.UdpTimeout)
	if detail {
		fmt.Println("Proto  Inside                 Translated             Remote                 Packets  Bytes  Idle(s)")
		for _, r := range s.Sessions {
			fmt.Printf("%-6d %-22s %-22s %-22s %d %d %d\n", r.Protocol, r.Inside, r.Outside, r.Remote, r.Packets, r.Bytes, r.IdleSeconds)
		}
		if s.Truncated {
			fmt.Println("Showing first 256 active sessions")
		}
	} else {
		fmt.Println("Pool address     Active sessions  Packets  Bytes")
		for _, p := range s.Pool {
			fmt.Printf("%-16s %d %d %d\n", p.Address, p.ActiveSessions, p.Packets, p.Bytes)
		}
	}
	return nil
}
