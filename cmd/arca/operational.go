package main

import (
	"context"
	"fmt"
	"net/netip"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"

	configcli "github.com/akam1o/arca-router/pkg/cli"
	"github.com/chzyer/readline"
)

const pipeHelp = `display set | match <regex> | except <regex> | count`
const runHelp = `run show <configuration|interfaces|route|bgp summary|ospf neighbor|ospf3 neighbor|vrrp|system commit|system database> | run ping <ip> | run traceroute <ip>`

func configurationPipeCompletion() *readline.PrefixCompleter {
	return readline.PcItem("|", readline.PcItem("display", readline.PcItem("set")), readline.PcItem("match"), readline.PcItem("except"), readline.PcItem("count"))
}

func (sh *interactiveShell) contextHelp(words []string) error {
	if len(words) > 0 && (words[0] == "run" || words[0] == "commit" || words[0] == "rollback") && sh.mode != modeConfiguration {
		return fmt.Errorf("enter configuration mode with 'configure' to use %s", words[0])
	}
	switch strings.Join(words, " ") {
	case "":
		sh.showHelp()
	case "run", "run show":
		fmt.Println(runHelp)
	case "show":
		if sh.mode == modeConfiguration {
			fmt.Println("<enter> | configuration | compare | system commit | system database | history (use 'run show ?' for operational commands)")
			return nil
		}
		fmt.Println("configuration | system commit | system database | history | interfaces | route | bgp | ospf | ospf3 | vrrp | bfd | ha | lcp")
	case "run show bgp":
		fmt.Println("summary")
	case "run show ospf", "run show ospf3":
		fmt.Println("neighbor")
	case "run ping", "run traceroute":
		fmt.Println("<IPv4 or IPv6 address> (source: CLI host)")
	case "run show system":
		fmt.Println("database | commit [limit]")
	case "show configuration", "run show configuration":
		fmt.Println("<enter> or |", pipeHelp)
	case "show system":
		fmt.Println("database | commit [limit] | configuration backups <dir>")
	case "commit":
		fmt.Println("<enter> | confirmed [minutes] | check | and-quit | comment <text>")
	case "commit confirmed":
		fmt.Println("1..65535 minutes (default 10)")
	case "rollback":
		fmt.Println("0 (discard edits) | load <N> (replace candidate only) | <N> (N > 0 applies immediately)")
	case "rollback load":
		fmt.Println("<N> commits back; replaces all candidate edits without changing running configuration")
	default:
		return fmt.Errorf("no context help for this command; type help")
	}
	return nil
}

func (sh *interactiveShell) runOperational(ctx context.Context, args []string) error {
	if len(args) < 2 {
		return fmt.Errorf("usage: %s", runHelp)
	}
	switch args[0] {
	case "show":
		switch args[1] {
		case "configuration", "vrrp":
			if len(args) != 2 {
				return fmt.Errorf("usage: run show %s", args[1])
			}
		case "interfaces":
			if len(args) > 3 {
				return fmt.Errorf("usage: run show interfaces [name]")
			}
		case "route", "ospf", "ospf3":
			// The operational handlers validate their own arguments.
		case "bgp":
			if len(args) != 3 || args[2] != "summary" {
				return fmt.Errorf("usage: run show bgp summary")
			}
		case "system":
			if len(args) < 3 || (args[2] != "commit" && args[2] != "database") {
				return fmt.Errorf("usage: run show system database | run show system commit [limit]")
			}
		default:
			return fmt.Errorf("usage: %s", runHelp)
		}
		op := interactiveShell{client: sh.client, flags: sh.flags, mode: modeOperational}
		return op.cmdShow(ctx, args[1:])
	case "ping", "traceroute":
		if len(args) != 2 {
			return fmt.Errorf("usage: run %s <ip>", args[0])
		}
		addr, err := netip.ParseAddr(args[1])
		if err != nil || addr.Zone() != "" {
			return fmt.Errorf("expected an IPv4 or IPv6 address")
		}
		family := "-4"
		if addr.Is6() {
			family = "-6"
		}
		opts := []string{family, "-n", "-c", "3", addr.String()}
		if args[0] == "traceroute" {
			opts = []string{family, "-n", "-q", "1", "-w", "1", addr.String()}
		}
		ctx, cancel := context.WithTimeout(ctx, 35*time.Second)
		defer cancel()
		fmt.Println("Source: CLI host")
		cmd := exec.CommandContext(ctx, args[0], opts...)
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		return cmd.Run()
	default:
		return fmt.Errorf("usage: %s", runHelp)
	}
}

func (sh *interactiveShell) configurationPipeline(ctx context.Context, stages []string) error {
	base := strings.Join(strings.Fields(stages[0]), " ")
	if base == "show" && len(stages) == 2 && stages[1] == "compare" {
		return sh.cmdCompare(ctx)
	}
	switch base {
	case "show", "show configuration":
	case "run show configuration":
		if sh.mode != modeConfiguration {
			return fmt.Errorf("use 'show configuration' in operational mode")
		}
	default:
		return fmt.Errorf("filters require show configuration")
	}
	if stages[len(stages)-1] == "?" {
		fmt.Println(pipeHelp)
		return nil
	}
	var text string
	var err error
	if sh.mode == modeConfiguration && base != "run show configuration" {
		text, err = sh.client.GetCandidate(ctx, sh.sessionID)
	} else {
		text, _, err = sh.client.GetRunning(ctx)
	}
	if err != nil {
		return err
	}
	out, err := filterConfiguration(text, stages[1:])
	if err != nil {
		return err
	}
	if out != "" {
		fmt.Println(out)
	}
	return nil
}

func filterConfiguration(text string, stages []string) (string, error) {
	lines := strings.Split(strings.TrimRight(text, "\n"), "\n")
	if len(lines) == 1 && lines[0] == "" {
		lines = nil
	}
	for i, stage := range stages {
		words, err := configcli.TokenizeCommand(stage)
		if err != nil {
			return "", err
		}
		switch {
		case len(words) == 2 && words[0] == "display" && words[1] == "set" && i == 0:
			// Both configuration RPCs already return set commands.
		case len(words) == 2 && (words[0] == "match" || words[0] == "except"):
			re, err := regexp.Compile(words[1])
			if err != nil {
				return "", fmt.Errorf("invalid %s expression: %w", words[0], err)
			}
			kept := lines[:0]
			for _, line := range lines {
				if re.MatchString(line) == (words[0] == "match") {
					kept = append(kept, line)
				}
			}
			lines = kept
		case len(words) == 1 && words[0] == "count" && i == len(stages)-1:
			return strconv.Itoa(len(lines)), nil
		default:
			return "", fmt.Errorf("expected %s (display set first, count last)", pipeHelp)
		}
	}
	return strings.Join(lines, "\n"), nil
}
