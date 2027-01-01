package main

import (
	"context"
	"errors"
	"fmt"
	"os"
)

// usageError marks a command that was not understood, as opposed to one that
// was understood and failed. One-shot execution reports it with its own exit
// code.
type usageError struct{ err error }

func (e usageError) Error() string { return e.err.Error() }
func (e usageError) Unwrap() error { return e.err }

func usagef(format string, args ...any) error {
	return usageError{fmt.Errorf(format, args...)}
}

func asUsage(err error) error {
	if err == nil {
		return nil
	}
	return usageError{err}
}

func isUsageError(err error) bool {
	var usage usageError
	return errors.As(err, &usage) || isTelemetryUsageError(err)
}

// showCommand is one "show <name>" command. The interactive shell and one-shot
// execution both run it.
type showCommand struct {
	// run receives the words after the command name.
	run func(ctx context.Context, client showClient, args []string) error
	// configuration reports that the command also runs in configuration mode.
	configuration bool
}

var showCommands = map[string]showCommand{
	"bfd":               {run: showBFD},
	"bgp":               {run: showBGP},
	"class-of-service":  {run: showClassOfService},
	"compatibility":     {run: showCompatibility, configuration: true},
	"configuration":     {run: showRunningConfiguration, configuration: true},
	"evpn":              {run: func(ctx context.Context, client showClient, _ []string) error { return showEVPN(ctx, client) }},
	"forwarding-path":   {run: showForwardingPathCommand},
	"ha":                {run: showHA},
	"history":           {run: showHistory, configuration: true},
	"interfaces":        {run: showInterfaces},
	"lcp":               {run: showLCP},
	"nat44":             {run: showNAT44},
	"nat64":             {run: showNAT64},
	"ospf":              {run: showOSPF("ospf", routeAddressFamilyIPv4)},
	"ospf3":             {run: showOSPF("ospf3", routeAddressFamilyIPv6)},
	"route":             {run: showRouteText},
	"routes":            {run: showRoutes},
	"routing-instances": {run: showRoutingInstances},
	"system":            {run: showSystem, configuration: true},
	"telemetry":         {run: showTelemetry},
	"version":           {run: showVersionCommand},
	"vrrp":              {run: showVRRP},
}

// showOperational runs "show <args>" against the running system.
func showOperational(ctx context.Context, client showClient, args []string) error {
	args, err := junosShowCommand(args)
	if err != nil {
		return asUsage(err)
	}
	return runShow(ctx, client, args)
}

// runShow runs a show command that is already written with arca-router's
// command names.
func runShow(ctx context.Context, client showClient, args []string) error {
	if len(args) == 0 {
		return usagef("'show' requires a subcommand")
	}
	command, ok := showCommands[args[0]]
	if !ok {
		return usagef("unknown show subcommand '%s'", args[0])
	}
	return command.run(ctx, client, args[1:])
}

// showResult reports the outcome of a one-shot show command.
func showResult(err error) int {
	if err == nil {
		return ExitSuccess
	}
	fmt.Fprintf(os.Stderr, "Error: %v\n", err)
	if isUsageError(err) {
		return ExitUsageError
	}
	return ExitOperationError
}

func showSystem(ctx context.Context, client showClient, args []string) error {
	if len(args) > 0 {
		switch args[0] {
		case "database":
			if len(args) > 1 {
				return usagef("usage: show system database")
			}
			return showDatabase(ctx, client)
		case "uptime":
			if len(args) > 1 {
				return usagef("usage: show system uptime")
			}
			return showUptime(ctx, client)
		case "commit":
			return showSystemCommit(ctx, client, args[1:])
		}
	}
	return usagef("usage: show system database | show system uptime | show system commit [limit] | show system rollback <N> | show system configuration backups <dir>")
}

func showVersionCommand(ctx context.Context, client showClient, args []string) error {
	if len(args) > 0 {
		return usagef("'show version' does not accept extra arguments")
	}
	return showVersion(ctx, client)
}

func showHistory(ctx context.Context, client showClient, args []string) error {
	limit := 10
	if len(args) > 0 {
		var err error
		if limit, err = parseHistoryLimit(args[0]); err != nil {
			return asUsage(err)
		}
	}
	return printHistory(ctx, client, limit)
}

func showCompatibility(_ context.Context, _ showClient, args []string) error {
	if len(args) > 0 {
		return usagef("'show compatibility' does not accept extra arguments")
	}
	printCompatibilityPolicy()
	return nil
}

// showRunningConfiguration shows the running configuration, or the one that
// "rollback <N>" would load.
func showRunningConfiguration(ctx context.Context, client showClient, args []string) error {
	if len(args) > 0 && args[0] == "rollback" {
		if len(args) != 2 {
			return usagef("usage: show configuration rollback <N>")
		}
		rollbackNum, err := parseRollbackNumber(args[1])
		if err != nil {
			return asUsage(err)
		}
		text, err := archivedConfigurationText(ctx, client, rollbackNum)
		if err != nil {
			return err
		}
		fmt.Println(text)
		return nil
	}
	path, ok := configPath(nil, args)
	if !ok {
		return usagef("usage: show configuration [<path>] | show configuration rollback <N>")
	}
	text, _, err := client.GetRunning(ctx)
	if err != nil {
		return err
	}
	if text = configurationUnder(text, path); text != "" || len(path) == 0 {
		fmt.Println(text)
	}
	return nil
}

func showInterfaces(ctx context.Context, client showClient, args []string) error {
	nameFilter := ""
	if len(args) > 0 {
		nameFilter = args[0]
	}
	ifaces, err := client.GetInterfaces(ctx, nameFilter)
	if err != nil {
		return err
	}
	printInterfaces(ifaces)
	return nil
}

func showRoutingInstances(ctx context.Context, client showClient, args []string) error {
	nameFilter, err := routingInstancesNameFilter(args)
	if err != nil {
		return asUsage(err)
	}
	instances, err := client.GetRoutingInstances(ctx)
	if err != nil {
		return err
	}
	printRoutingInstances(filterRoutingInstances(instances, nameFilter))
	return nil
}

func showRoutes(ctx context.Context, client showClient, args []string) error {
	prefixFilter, protoFilter, err := routeStateOptions(args)
	if err != nil {
		return asUsage(err)
	}
	routes, err := client.GetRoutes(ctx, prefixFilter, protoFilter)
	if err != nil {
		return err
	}
	printRoutes(routes)
	return nil
}

func showRouteText(ctx context.Context, client showClient, args []string) error {
	protoFilter, addressFamily, err := routeTextOptions(args)
	if err != nil {
		return asUsage(err)
	}
	output, err := client.GetRouteText(ctx, protoFilter, addressFamily)
	if err != nil {
		return err
	}
	printCommandOutput(output)
	return nil
}

func showBGP(ctx context.Context, client showClient, args []string) error {
	if len(args) == 0 {
		return usagef("'show bgp' requires a subcommand (neighbors, summary, neighbor, or validation)")
	}
	switch args[0] {
	case "validation":
		return showOriginValidation(ctx, client, args[1:])
	case "neighbors":
		if len(args) > 1 {
			return usagef("'show bgp neighbors' does not accept extra arguments")
		}
		neighbors, err := client.GetBGPNeighbors(ctx)
		if err != nil {
			return err
		}
		printBGPNeighbors(neighbors)
		return nil
	case "summary":
		if len(args) > 1 {
			return usagef("'show bgp summary' does not accept extra arguments")
		}
		output, err := client.GetBGPSummaryText(ctx)
		if err != nil {
			return err
		}
		printCommandOutput(output)
		return nil
	case "neighbor":
		if len(args) < 2 || len(args) > 3 {
			return usagef("show bgp neighbor <ip> [routes|received-routes|advertised-routes|filtered-routes]")
		}
		view := ""
		if len(args) == 3 {
			view = args[2]
		}
		output, err := client.GetBGPRoutesText(ctx, args[1], view)
		if err != nil {
			return err
		}
		printCommandOutput(output)
		return nil
	}
	return usagef("unknown bgp subcommand '%s'", args[0])
}

func showOSPF(name, addressFamily string) func(context.Context, showClient, []string) error {
	return func(ctx context.Context, client showClient, args []string) error {
		if len(args) == 0 || args[0] != "neighbor" {
			return usagef("'show %s' requires 'neighbor' subcommand", name)
		}
		if len(args) > 1 {
			return usagef("'show %s neighbor' does not accept extra arguments", name)
		}
		neighbors, err := client.GetOSPFNeighbors(ctx, addressFamily)
		if err != nil {
			return err
		}
		printOSPFNeighbors(neighbors)
		return nil
	}
}

func showVRRP(ctx context.Context, client showClient, args []string) error {
	if len(args) > 0 {
		return usagef("'show vrrp' does not accept extra arguments")
	}
	output, err := client.GetVRRPText(ctx)
	if err != nil {
		return err
	}
	printCommandOutput(output)
	return nil
}

func showBFD(ctx context.Context, client showClient, args []string) error {
	statusRequested, err := bfdStatusRequested(args)
	if err != nil {
		return asUsage(err)
	}
	if statusRequested {
		info, err := client.GetBFDStatus(ctx)
		if err != nil {
			return err
		}
		printBFDStatus(info)
		return nil
	}
	peerAddress, brief, counters, err := bfdTextOptions(args)
	if err != nil {
		return asUsage(err)
	}
	output, err := client.GetBFDText(ctx, peerAddress, brief, counters)
	if err != nil {
		return err
	}
	printCommandOutput(output)
	return nil
}

func showLCP(ctx context.Context, client showClient, _ []string) error {
	info, err := client.GetLCPReconciliation(ctx)
	if err != nil {
		return err
	}
	printLCPReconciliation(info)
	return nil
}

func showHA(ctx context.Context, client showClient, _ []string) error {
	info, err := client.GetHAStatus(ctx)
	if err != nil {
		return err
	}
	printHAStatus(info)
	return nil
}

func showClassOfService(ctx context.Context, client showClient, _ []string) error {
	info, err := client.GetClassOfService(ctx)
	if err != nil {
		return err
	}
	printClassOfService(info)
	return nil
}

func showForwardingPathCommand(ctx context.Context, client showClient, args []string) error {
	req, err := parseForwardingPath(args)
	if err != nil {
		return asUsage(err)
	}
	return showForwardingPath(ctx, client, req)
}
