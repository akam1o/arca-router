package main

import (
	"fmt"
	"strings"

	grpcclient "github.com/akam1o/arca-router/internal/northbound/grpc"
	configcli "github.com/akam1o/arca-router/pkg/cli"
	"github.com/chzyer/readline"
)

// junosShowCommand rewrites the Junos spelling of a show command into the one
// the handlers dispatch on.
func junosShowCommand(args []string) ([]string, error) {
	if len(args) < 2 {
		return args, nil
	}
	switch args[0] {
	case "bgp":
		if len(args) == 2 && args[1] == "neighbor" {
			return []string{"bgp", "neighbors"}, nil
		}
	case "bfd":
		if args[1] == "session" {
			return bfdSessionCommand(args[2:])
		}
	case "interfaces":
		return interfacesCommand(args[1:])
	case "route":
		return routeCommand(args[1:])
	case "system":
		if args[1] == "rollback" {
			return append([]string{"configuration"}, args[1:]...), nil
		}
	}
	return args, nil
}

func bfdSessionCommand(args []string) ([]string, error) {
	usage := fmt.Errorf("'show bfd session' accepts '[brief|detail|extensive] [address <ip>]'")
	peer, detail := "", false
	for len(args) > 0 {
		switch args[0] {
		case "brief":
		case "detail", "extensive":
			detail = true
		case "address":
			if len(args) < 2 || peer != "" {
				return nil, usage
			}
			peer = args[1]
			args = args[1:]
		default:
			return nil, usage
		}
		args = args[1:]
	}
	switch {
	case peer != "":
		return []string{"bfd", "peer", peer}, nil
	case detail:
		return []string{"bfd"}, nil
	}
	return []string{"bfd", "brief"}, nil
}

// interfacesCommand drops "terse", which names the only layout there is.
func interfacesCommand(args []string) ([]string, error) {
	command := []string{"interfaces"}
	for _, word := range args {
		switch word {
		case "terse", "brief":
		case "detail", "extensive":
			return nil, fmt.Errorf("'show interfaces %s' is not available; 'show interfaces [<name>] [terse]' prints the status table", word)
		default:
			command = append(command, word)
		}
	}
	if len(command) > 2 {
		return nil, fmt.Errorf("usage: show interfaces [<name>] [terse]")
	}
	return command, nil
}

func routeCommand(args []string) ([]string, error) {
	switch args[0] {
	case "instance":
		return append([]string{"routing-instances"}, args[1:]...), nil
	case "receive-protocol", "advertising-protocol":
		if len(args) != 3 || args[1] != "bgp" {
			return nil, fmt.Errorf("usage: show route %s bgp <neighbor-address>", args[0])
		}
		view := "received-routes"
		if args[0] == "advertising-protocol" {
			view = "advertised-routes"
		}
		return []string{"bgp", "neighbor", args[2], view}, nil
	}
	// The address family may be given as a table and in any position.
	family := ""
	var options []string
	for i := 0; i < len(args); i++ {
		word := args[i]
		if word == "protocol" && i+1 < len(args) {
			options = append(options, word, args[i+1])
			i++
			continue
		}
		if word == "table" {
			if i+1 == len(args) {
				return nil, fmt.Errorf("'table' requires a table name")
			}
			i++
			switch args[i] {
			case "inet.0":
				word = routeAddressFamilyIPv4
			case "inet6.0":
				word = routeAddressFamilyIPv6
			default:
				return nil, fmt.Errorf("table '%s' is not available; use inet.0 or inet6.0", args[i])
			}
		}
		if !isRouteAddressFamily(word) {
			options = append(options, word)
			continue
		}
		if family != "" {
			return nil, fmt.Errorf("'show route' accepts one table")
		}
		family = word
	}
	command := []string{"route"}
	if family != "" {
		command = append(command, family)
	}
	return append(command, options...), nil
}

func routeTextOptions(args []string) (protocol, addressFamily string, err error) {
	addressFamily = routeAddressFamilyIPv4
	if len(args) > 0 && isRouteAddressFamily(args[0]) {
		addressFamily = args[0]
		args = args[1:]
	}
	if len(args) == 0 {
		return "", addressFamily, nil
	}
	if args[0] != "protocol" {
		return "", "", fmt.Errorf("'show route' accepts '[inet|inet6] protocol <proto>' or no arguments")
	}
	if len(args) < 2 {
		return "", "", fmt.Errorf("'protocol' requires a protocol name")
	}
	if len(args) > 2 {
		return "", "", fmt.Errorf("'show route protocol' does not accept extra arguments")
	}
	protocol = args[1]
	if !validRouteProtocol(protocol, addressFamily) {
		return "", "", fmt.Errorf("invalid protocol '%s' for %s. Valid: %s", protocol, addressFamily, validRouteProtocolList(addressFamily))
	}
	return protocol, addressFamily, nil
}

func routeStateOptions(args []string) (prefix, protocol string, err error) {
	for len(args) > 0 {
		switch args[0] {
		case "prefix":
			if prefix != "" {
				return "", "", fmt.Errorf("'show routes' accepts prefix only once")
			}
			if len(args) < 2 {
				return "", "", fmt.Errorf("'show routes prefix' requires a CIDR prefix")
			}
			prefix = args[1]
			args = args[2:]
		case "protocol":
			if protocol != "" {
				return "", "", fmt.Errorf("'show routes' accepts protocol only once")
			}
			if len(args) < 2 {
				return "", "", fmt.Errorf("'show routes protocol' requires a protocol name")
			}
			protocol = args[1]
			if !validRouteStateProtocol(protocol) {
				return "", "", fmt.Errorf("invalid protocol '%s'. Valid: %s", protocol, validRouteStateProtocolList())
			}
			args = args[2:]
		default:
			return "", "", fmt.Errorf("'show routes' accepts '[prefix <cidr>] [protocol <proto>]'")
		}
	}
	return prefix, protocol, nil
}

func bfdTextOptions(args []string) (peerAddress string, brief bool, counters bool, err error) {
	if len(args) == 0 {
		return "", false, false, nil
	}
	switch args[0] {
	case "brief":
		if len(args) > 1 {
			return "", false, false, fmt.Errorf("'show bfd brief' does not accept extra arguments")
		}
		return "", true, false, nil
	case "counters":
		if len(args) > 1 {
			return "", false, false, fmt.Errorf("'show bfd counters' does not accept extra arguments")
		}
		return "", false, true, nil
	case "peer":
		if len(args) < 2 {
			return "", false, false, fmt.Errorf("'show bfd peer' requires an IP address")
		}
		if len(args) > 3 {
			return "", false, false, fmt.Errorf("'show bfd peer' accepts only an optional counters argument")
		}
		if len(args) == 3 && args[2] != "counters" {
			return "", false, false, fmt.Errorf("'show bfd peer' accepts only an optional counters argument")
		}
		return args[1], false, len(args) == 3, nil
	case "status":
		return "", false, false, fmt.Errorf("'show bfd status' is handled as structured operational state")
	default:
		return "", false, false, fmt.Errorf("'show bfd' accepts status, brief, counters, peer <ip>, or no arguments")
	}
}

func bfdStatusRequested(args []string) (bool, error) {
	if len(args) == 0 || args[0] != "status" {
		return false, nil
	}
	if len(args) > 1 {
		return false, fmt.Errorf("'show bfd status' does not accept extra arguments")
	}
	return true, nil
}

func routingInstancesNameFilter(args []string) (string, error) {
	if len(args) == 0 {
		return "", nil
	}
	if len(args) > 1 {
		return "", fmt.Errorf("'show routing-instances' accepts at most one instance name")
	}
	return args[0], nil
}

func filterRoutingInstances(instances []grpcclient.RoutingInstanceInfo, name string) []grpcclient.RoutingInstanceInfo {
	if name == "" {
		return instances
	}
	filtered := make([]grpcclient.RoutingInstanceInfo, 0, 1)
	for _, instance := range instances {
		if instance.Name == name {
			filtered = append(filtered, instance)
		}
	}
	return filtered
}

const (
	routeAddressFamilyIPv4 = "inet"
	routeAddressFamilyIPv6 = "inet6"
)

var validIPv4RouteProtocols = map[string]bool{
	"bgp":       true,
	"ospf":      true,
	"static":    true,
	"connected": true,
	"kernel":    true,
}

var validIPv6RouteProtocols = map[string]bool{
	"bgp":       true,
	"ospf3":     true,
	"ospf6":     true,
	"static":    true,
	"connected": true,
	"kernel":    true,
}

func isRouteAddressFamily(value string) bool {
	return value == routeAddressFamilyIPv4 || value == routeAddressFamilyIPv6
}

func validRouteProtocol(protocol, addressFamily string) bool {
	if addressFamily == routeAddressFamilyIPv6 {
		return validIPv6RouteProtocols[protocol]
	}
	return validIPv4RouteProtocols[protocol]
}

func validRouteProtocolList(addressFamily string) string {
	if addressFamily == routeAddressFamilyIPv6 {
		return "bgp, ospf3, ospf6, static, connected, kernel"
	}
	return "bgp, ospf, static, connected, kernel"
}

func validRouteStateProtocol(protocol string) bool {
	return validIPv4RouteProtocols[protocol] || validIPv6RouteProtocols[protocol]
}

func validRouteStateProtocolList() string {
	return "bgp, ospf, ospf3, ospf6, static, connected, kernel"
}

// --- Utilities ---

func splitPipeline(line string) []string {
	var stages []string
	start := 0
	inQuote := false
	for i := 0; i < len(line); i++ {
		switch line[i] {
		case '"':
			inQuote = !inQuote
		case '|':
			if !inQuote {
				stages = append(stages, strings.TrimSpace(line[start:i]))
				start = i + 1
			}
		}
	}
	return append(stages, strings.TrimSpace(line[start:]))
}

func tokenize(line string) []string {
	tokens, err := configcli.TokenizeCommand(line)
	if err != nil {
		return nil
	}
	return tokens
}

func filterInput(r rune) (rune, bool) {
	if r == readline.CharCtrlZ {
		return r, false
	}
	return r, true
}
