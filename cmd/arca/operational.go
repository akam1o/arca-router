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
)

const pipeHelp = `display set | match <regex> | except <regex> | count`
const runHelp = `run show <operational command> | run ping <ip> | run traceroute <ip>`

func (sh *interactiveShell) runOperational(ctx context.Context, args []string) error {
	if len(args) < 2 {
		return fmt.Errorf("usage: %s", runHelp)
	}
	switch args[0] {
	case "show":
		op := interactiveShell{client: sh.client, flags: sh.flags, mode: modeOperational}
		return op.cmdShow(ctx, args[1:])
	case "ping", "traceroute":
		if len(args) != 2 {
			return fmt.Errorf("usage: %s <ip>", args[0])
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
	words := tokenize(stages[0])
	if len(stages) == 2 && stages[1] == "compare" && len(words) == 1 && words[0] == "show" {
		return sh.cmdCompare(ctx)
	}
	source := sh
	if len(words) > 0 && words[0] == "run" {
		if sh.mode != modeConfiguration {
			return fmt.Errorf("use 'show configuration' in operational mode")
		}
		source = &interactiveShell{client: sh.client, mode: modeOperational}
		words = words[1:]
	}
	if len(words) == 0 || words[0] != "show" {
		return fmt.Errorf("filters require show configuration")
	}
	var path []string
	ok := false
	switch {
	case len(words) > 1 && words[1] == "configuration":
		path, ok = configPath(nil, words[2:])
	case source.mode == modeConfiguration:
		path, ok = source.levelPath(words[1:])
	default:
		// A bare operational "show" is the running configuration.
		ok = source == sh && len(words) == 1
	}
	if !ok {
		return fmt.Errorf("filters require show configuration")
	}
	if stages[len(stages)-1] == "?" {
		fmt.Println(pipeHelp)
		return nil
	}
	text, err := source.configurationText(ctx)
	if err != nil {
		return err
	}
	out, err := filterConfiguration(configurationUnder(text, path), stages[1:])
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
