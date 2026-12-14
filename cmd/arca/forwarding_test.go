package main

import (
	"strings"
	"testing"
)

func TestShowForwardingPath(t *testing.T) {
	args := strings.Fields("source 2001:db8::1 destination 2001:db8::2 vrf BLUE ingress ae0.7 protocol udp destination-port 0")
	req, err := parseForwardingPath(args)
	if err != nil || req.Vrf != "BLUE" || req.Ingress != "ae0.7" || req.SourcePort != nil || req.DestinationPort == nil || *req.DestinationPort != 0 {
		t.Fatalf("parsed %v: %v", req, err)
	}
	for _, bad := range []string{"vrf RED", "source-port 65536", "unknown x", "protocol"} {
		if _, err := parseForwardingPath(append(args, strings.Fields(bad)...)); err == nil {
			t.Fatalf("accepted %q", bad)
		}
	}
	if code := oneShotShow(t.Context(), &fakeInteractiveClient{}, append([]string{"forwarding-path"}, args...), &cliFlags{}); code != ExitSuccess {
		t.Fatal(code)
	}
}
