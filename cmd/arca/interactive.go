package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"time"

	apiv1 "github.com/akam1o/arca-router/api/v1"
	grpcclient "github.com/akam1o/arca-router/internal/northbound/grpc"
	configcli "github.com/akam1o/arca-router/pkg/cli"
	"github.com/chzyer/readline"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// --- Interactive mode ---

func showOriginValidation(ctx context.Context, client showClient, args []string) error {
	if len(args) != 2 {
		return fmt.Errorf("show bgp validation <prefix> <origin-as>")
	}
	asn, err := strconv.ParseUint(args[1], 10, 32)
	if err != nil || asn == 0 {
		return fmt.Errorf("expected origin AS 1-4294967295")
	}
	state, err := client.GetOriginValidation(ctx, args[0], uint32(asn))
	if err != nil {
		return err
	}
	fmt.Printf("%s AS%d: %s\n", args[0], asn, state)
	return nil
}

type interactiveShell struct {
	client    interactiveClient
	rl        *readline.Instance
	hostname  string
	username  string
	mode      cliMode
	sessionID string
	hasLock   bool
	editPath  []string
	// editStack holds the levels that "edit" was entered from, for "exit".
	editStack [][]string
	flags     *cliFlags
	// ask overrides the terminal for questions and password prompts.
	ask func(question string) string
	// asking is set while the terminal reads an answer instead of a command.
	asking bool
}

type interactiveClient interface {
	showClient
	CreateSession(context.Context, string) (string, error)
	CloseSession(context.Context, string) error
	GetCandidate(context.Context, string) (string, error)
	EditCandidate(context.Context, string, string) error
	ReplaceCandidate(context.Context, string, string) error
	Commit(context.Context, string, string, string) (string, uint64, error)
	ValidateCandidate(context.Context, string) error
	Discard(context.Context, string) error
	Diff(context.Context, string) (string, bool, error)
	AcquireLock(context.Context, string, string) error
	ReleaseLock(context.Context, string) error
}

type showClient interface {
	GetSystemInfo(context.Context) (*grpcclient.SystemInfo, error)
	GetNAT44(context.Context, bool) (*grpcclient.NAT44Info, error)
	GetNAT64(context.Context, bool) (*grpcclient.NAT64Info, error)
	GetRunning(context.Context) (string, uint64, error)
	ListHistory(context.Context, int, int) ([]grpcclient.CommitInfo, error)
	GetCommit(context.Context, string) (grpcclient.CommitInfo, error)
	GetInterfaces(context.Context, string) ([]grpcclient.InterfaceInfo, error)
	GetRoutingInstances(context.Context) ([]grpcclient.RoutingInstanceInfo, error)
	GetRoutes(context.Context, string, string) ([]grpcclient.RouteInfo, error)
	GetBGPNeighbors(context.Context) ([]grpcclient.BGPNeighborInfo, error)
	GetOSPFNeighbors(context.Context, string) ([]grpcclient.OSPFNeighborInfo, error)
	GetRouteText(context.Context, string, string) (string, error)
	GetBGPSummaryText(context.Context) (string, error)
	GetOriginValidation(context.Context, string, uint32) (string, error)
	GetForwardingPath(context.Context, *apiv1.GetForwardingPathRequest) (string, error)
	GetBGPRoutesText(context.Context, string, string) (string, error)
	GetOSPFNeighborsText(context.Context, string) (string, error)
	GetVRRPText(context.Context) (string, error)
	GetBFDText(context.Context, string, bool, bool) (string, error)
	GetBFDStatus(context.Context) (*grpcclient.BFDStatusInfo, error)
	GetLCPReconciliation(context.Context) (*grpcclient.LCPReconciliationInfo, error)
	GetHAStatus(context.Context) (*grpcclient.HAStatusInfo, error)
	GetClassOfService(context.Context) (*grpcclient.ClassOfServiceInfo, error)
	GetTelemetryCatalog(context.Context) (grpcclient.TelemetryCatalog, error)
	GetFilteredTelemetryCatalog(context.Context, []string, []string) (grpcclient.TelemetryCatalog, error)
	GetPathFilteredTelemetryCatalog(context.Context, []string, []string, []string) (grpcclient.TelemetryCatalog, error)
	GetTelemetryCatalogWithFilter(context.Context, grpcclient.TelemetryCatalogFilter) (grpcclient.TelemetryCatalog, error)
	SubscribeTelemetry(context.Context, []string, time.Duration, bool) (grpcclient.TelemetryReceiver, error)
}

type cliMode int

const (
	modeOperational cliMode = iota
	modeConfiguration
)

func runInteractive(ctx context.Context, f *cliFlags) int {
	client, err := dialGRPC(f)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: failed to connect to arca-routerd: %v\n", err)
		return ExitOperationError
	}
	defer func() { _ = client.Close() }()

	// Get hostname from daemon
	hostname := "arca-router"
	info, err := client.GetSystemInfo(ctx)
	if err == nil && info.Hostname != "" {
		hostname = info.Hostname
	}

	username := currentUsername()

	sh := &interactiveShell{
		client:   client,
		hostname: hostname,
		username: username,
		mode:     modeOperational,
		flags:    f,
	}

	// Configuration commands can include secrets. Keep readline history
	// in this session only, even when several users share the CLI host.
	rl, err := readline.NewEx(&readline.Config{
		Prompt:              sh.buildPrompt(),
		AutoComplete:        shellCompleter{sh: sh},
		Listener:            readline.FuncListener(sh.instantHelp),
		InterruptPrompt:     "^C",
		EOFPrompt:           "exit",
		HistorySearchFold:   true,
		FuncFilterInputRune: filterInput,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		return ExitOperationError
	}
	sh.rl = rl
	defer func() { _ = rl.Close() }()

	defer func() {
		if sh.sessionID != "" {
			_ = client.CloseSession(ctx, sh.sessionID)
		}
	}()

	// Handle Ctrl+C
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, os.Interrupt)
	go func() {
		<-sigCh
		fmt.Println("\nInterrupted. Use 'exit' or 'quit' to leave the shell.")
	}()

	fmt.Println("Welcome to arca-router interactive CLI")
	fmt.Println("Type 'help' for available commands, 'exit' or 'quit' to exit")
	fmt.Println()

	for {
		if sh.mode == modeConfiguration {
			fmt.Printf("\n%s\n", sh.banner())
		}
		sh.rl.SetPrompt(sh.buildPrompt())
		line, err := sh.rl.Readline()
		if errors.Is(err, readline.ErrInterrupt) {
			// Ctrl+C abandons the line, not the session and its candidate.
			continue
		}
		if err != nil {
			break
		}
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if err := sh.processCommand(ctx, line); err != nil {
			if errors.Is(err, errExit) {
				break
			}
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		}
	}

	return ExitSuccess
}

func (sh *interactiveShell) ensureConfigurationSession(ctx context.Context) error {
	if sh.sessionID != "" {
		return nil
	}
	username := sh.username
	if username == "" {
		username = currentUsername()
	}
	sessionID, err := sh.client.CreateSession(grpcclient.WithConnectionLifetime(ctx), username)
	if err != nil {
		return fmt.Errorf("failed to create configuration session: %w", err)
	}
	if sessionID == "" {
		return fmt.Errorf("daemon returned empty configuration session ID")
	}
	sh.sessionID = sessionID
	return nil
}

func (sh *interactiveShell) processCommand(ctx context.Context, line string) error {
	err := sh.dispatchCommand(ctx, line)
	if sh.sessionID != "" && status.Code(err) == codes.NotFound && strings.Contains(err.Error(), "configuration session not found") {
		// A reconnect can lose the candidate. Never replay a write or a
		// confirmation against a fresh session.
		sh.sessionID = ""
		sh.hasLock = false
		sh.editPath = nil
		sh.editStack = nil
		sh.mode = modeOperational
		return fmt.Errorf("configuration session ended; check 'show system commit' and running configuration before entering 'configure' again: %w", err)
	}
	return err
}

func (sh *interactiveShell) dispatchCommand(ctx context.Context, line string) error {
	stages, err := sh.expandLine(line)
	if err != nil {
		return err
	}
	if len(stages) > 1 {
		return sh.configurationPipeline(ctx, stages)
	}
	line = stages[0]

	parts, err := configcli.TokenizeCommand(line)
	if err != nil {
		return fmt.Errorf("parse command: %w", err)
	}
	if len(parts) == 0 {
		return nil
	}
	if parts[len(parts)-1] == "?" && strings.HasSuffix(strings.TrimSpace(line), "?") {
		return sh.contextHelp(parts[:len(parts)-1])
	}

	cmd := parts[0]
	args := parts[1:]
	if handled, err := certificateCommand(parts); handled {
		return err
	}

	switch cmd {
	case "help", "?":
		sh.showHelp()
		return nil
	case "exit", "quit":
		return sh.cmdExit(ctx, args)
	case "ping", "traceroute":
		if sh.mode != modeOperational {
			return fmt.Errorf("use 'run %s <ip>' in configuration mode", cmd)
		}
		return sh.runOperational(ctx, parts)
	case "configure":
		return sh.cmdConfigure(ctx)
	case "run":
		if sh.mode != modeConfiguration {
			return fmt.Errorf("'run' is available in configuration mode; use 'show' directly in operational mode")
		}
		return sh.runOperational(ctx, args)
	case "monitor":
		if sh.mode != modeOperational || len(args) == 0 || args[0] != "twamp" {
			return fmt.Errorf("use 'monitor twamp <ip:port>' in operational mode")
		}
		opts, err := parseTWAMP(args[1:])
		if err != nil {
			return err
		}
		return opts.run(ctx)
	case "show":
		return sh.cmdShow(ctx, args)
	case "check":
		return sh.cmdCheck(ctx, args)
	case "set":
		return sh.cmdSet(ctx, args)
	case "delete":
		return sh.cmdDelete(ctx, args)
	case "commit":
		return sh.cmdCommit(ctx, args)
	case "rollback":
		return sh.cmdRollback(ctx, args)
	case "backup":
		return sh.cmdBackup(ctx, args)
	case "restore":
		return sh.cmdRestore(ctx, args)
	case "compare":
		return sh.cmdCompare(ctx)
	case "discard-changes":
		return sh.cmdDiscardChanges(ctx)
	case "edit":
		return sh.cmdEdit(args)
	case "up":
		return sh.cmdUp(args)
	case "top":
		return sh.cmdTop()
	default:
		return fmt.Errorf("unknown command: %s. Type 'help' for available commands", cmd)
	}
}

// --- Command handlers ---

func (sh *interactiveShell) cmdConfigure(ctx context.Context) error {
	if sh.mode == modeConfiguration {
		fmt.Println("Already in configuration mode")
		return nil
	}
	if err := sh.ensureConfigurationSession(ctx); err != nil {
		return err
	}

	// Acquire candidate lock via gRPC
	if err := sh.client.AcquireLock(ctx, sh.sessionID, currentUsername()); err != nil {
		return fmt.Errorf("failed to acquire candidate lock: %w", err)
	}
	sh.hasLock = true

	sh.mode = modeConfiguration
	fmt.Println("Entering configuration mode")
	return nil
}

func (sh *interactiveShell) exitConfigurationMode(ctx context.Context) error {
	if sh.sessionID == "" {
		return fmt.Errorf("configuration session is not available")
	}
	if err := sh.client.Discard(ctx, sh.sessionID); err != nil {
		return fmt.Errorf("discard changes: %w", err)
	}
	return sh.releaseConfigurationLock(ctx)
}

func (sh *interactiveShell) releaseConfigurationLock(ctx context.Context) error {
	if sh.sessionID == "" {
		return fmt.Errorf("configuration session is not available")
	}
	if err := sh.client.ReleaseLock(ctx, sh.sessionID); err != nil {
		return fmt.Errorf("release candidate lock: %w", err)
	}
	sh.mode = modeOperational
	sh.editPath = nil
	sh.editStack = nil
	sh.hasLock = false
	return nil
}

func (sh *interactiveShell) cmdCheck(ctx context.Context, args []string) error {
	options, err := parseUpgradePreflightOptions(sh.flags, args)
	if err != nil {
		return err
	}
	if sh.mode != modeOperational {
		return fmt.Errorf("'check upgrade' only available in operational mode")
	}
	lines, err := upgradePreflightLinesWithOptions(ctx, sh.client, options)
	if err != nil {
		return err
	}
	for _, line := range lines {
		fmt.Println(line)
	}
	return nil
}

func (sh *interactiveShell) cmdShow(ctx context.Context, args []string) error {
	if isBackupListing(append([]string{"show"}, args...)) {
		return showBackups(ctx, sh.client, args[3:])
	}
	if sh.mode == modeConfiguration && (len(args) == 0 || args[0] != "configuration") {
		// As in Junos, "show" displays the candidate below the current level.
		if path, ok := sh.levelPath(args); ok {
			return sh.showConfiguration(ctx, path)
		}
	}
	args, err := junosShowCommand(args)
	if err != nil {
		return err
	}
	if len(args) == 0 {
		return sh.showConfiguration(ctx, nil)
	}
	switch {
	case args[0] == "compare":
		return sh.cmdCompare(ctx)
	case args[0] == "configuration" && (len(args) < 2 || args[1] != "rollback"):
		path, ok := configPath(nil, args[1:])
		if !ok {
			return fmt.Errorf("usage: show configuration [<path>] | show configuration rollback <N>")
		}
		return sh.showConfiguration(ctx, path)
	}
	if command, ok := showCommands[args[0]]; ok && !command.configuration && sh.mode == modeConfiguration {
		return fmt.Errorf("'show %s' not available in configuration mode", args[0])
	}
	return runShow(ctx, sh.client, args)
}

func archivedConfigurationText(ctx context.Context, client showClient, rollbackNum int) (string, error) {
	history, err := client.ListHistory(ctx, rollbackNum+1, 0)
	if err != nil {
		return "", fmt.Errorf("failed to load commit history: %w", err)
	}
	if len(history) <= rollbackNum {
		if rollbackNum == 0 {
			text, _, err := client.GetRunning(ctx)
			if err != nil {
				return "", err
			}
			return text, nil
		}
		availableCommits := len(history) - 1
		if availableCommits < 0 {
			availableCommits = 0
		}
		return "", fmt.Errorf("not enough history for rollback %d (only %d commits available)", rollbackNum, availableCommits)
	}

	entry := history[rollbackNum]
	if rollbackNum == 0 {
		text, _, err := client.GetRunning(ctx)
		if err != nil {
			return "", err
		}
		return text, nil
	}
	if strings.TrimSpace(entry.CommitID) == "" {
		return "", fmt.Errorf("archived config text unavailable for rollback %d", rollbackNum)
	}
	detail, err := client.GetCommit(ctx, entry.CommitID)
	if err != nil {
		return "", fmt.Errorf("failed to load rollback archive %d: %w", rollbackNum, err)
	}
	if detail.ConfigText == "" {
		return "", fmt.Errorf("archived config text unavailable for rollback %d", rollbackNum)
	}
	return detail.ConfigText, nil
}
