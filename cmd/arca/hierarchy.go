package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	pkgconfig "github.com/akam1o/arca-router/pkg/config"
)

var errExit = errors.New("exit")

func (sh *interactiveShell) buildPrompt() string {
	name := sh.hostname
	if sh.username != "" {
		name = sh.username + "@" + sh.hostname
	}
	if sh.mode == modeOperational {
		return name + "> "
	}
	return name + "# "
}

// banner is the hierarchy level shown above the configuration prompt.
func (sh *interactiveShell) banner() string {
	if len(sh.editPath) == 0 {
		return "[edit]"
	}
	return "[edit " + strings.Join(sh.editPath, " ") + "]"
}

// configPath resolves words below base to a configuration path. It reports
// false when the words are not configuration statements.
func configPath(base, words []string) ([]string, bool) {
	path := slices.Concat(base, words)
	match, err := pkgconfig.Syntax().Walk(path)
	if err != nil || len(match.Tokens) != len(path) {
		return nil, false
	}
	return match.Tokens, true
}

// levelPath resolves the arguments of a configuration-mode "show" to a path
// below the current level. Words that name another show command are not paths.
func (sh *interactiveShell) levelPath(words []string) ([]string, bool) {
	if len(words) > 0 && slices.Contains([]string{"compare", "compatibility", "history"}, words[0]) {
		return nil, false
	}
	return configPath(sh.editPath, words)
}

// levelEnds returns the length of path at each hierarchy level, so that a
// keyword and its value, as in "unit 0", move together.
func levelEnds(path []string) []int {
	match, _ := pkgconfig.Syntax().Walk(path)
	ends := make([]int, 0, len(path))
	for _, level := range match.Levels {
		ends = append(ends, level.End)
	}
	for i := len(match.Tokens) + 1; i <= len(path); i++ {
		ends = append(ends, i)
	}
	return ends
}

// configurationUnder keeps the set commands below path.
func configurationUnder(text string, path []string) string {
	if len(path) == 0 {
		return text
	}
	var kept []string
	for line := range strings.SplitSeq(text, "\n") {
		tokens := tokenize(line)
		if len(tokens) > len(path) && tokens[0] == "set" && slices.Equal(tokens[1:len(path)+1], path) {
			kept = append(kept, line)
		}
	}
	return strings.Join(kept, "\n")
}

// configurationText returns the candidate in configuration mode and the
// running configuration otherwise.
func (sh *interactiveShell) configurationText(ctx context.Context) (string, error) {
	if sh.mode == modeConfiguration {
		return sh.client.GetCandidate(ctx, sh.sessionID)
	}
	text, _, err := sh.client.GetRunning(ctx)
	return text, err
}

func (sh *interactiveShell) showConfiguration(ctx context.Context, path []string) error {
	text, err := sh.configurationText(ctx)
	if err != nil {
		return err
	}
	if text = configurationUnder(text, path); text != "" || len(path) == 0 {
		fmt.Println(text)
	}
	return nil
}

func (sh *interactiveShell) cmdEdit(args []string) error {
	if sh.mode != modeConfiguration {
		return fmt.Errorf("'edit' command only available in configuration mode")
	}
	if len(args) == 0 {
		return fmt.Errorf("'edit' requires a configuration path")
	}
	path := slices.Concat(sh.editPath, args)
	match, err := pkgconfig.Syntax().Walk(path)
	if err != nil {
		return err
	}
	if len(match.Tokens) != len(path) {
		return fmt.Errorf("syntax error: '%s' is not a configuration statement at this level", path[len(match.Tokens)])
	}
	last := match.Levels[len(match.Levels)-1].Node
	if match.NeedArg {
		return fmt.Errorf("'%s' requires %s", last.Name, last.Arg)
	}
	if !last.Editable() {
		return fmt.Errorf("'%s' is not a hierarchy level; configure it with 'set'", strings.Join(args, " "))
	}
	sh.editStack = append(sh.editStack, sh.editPath)
	sh.editPath = match.Tokens
	return nil
}

func (sh *interactiveShell) cmdUp(args []string) error {
	if sh.mode != modeConfiguration {
		return fmt.Errorf("'up' command only available in configuration mode")
	}
	count := 1
	if len(args) > 1 {
		return fmt.Errorf("usage: up [<levels>]")
	}
	if len(args) == 1 {
		var err error
		if count, err = strconv.Atoi(args[0]); err != nil || count < 1 {
			return fmt.Errorf("expected a number of levels, got '%s'", args[0])
		}
	}
	ends := levelEnds(sh.editPath)
	if count >= len(ends) {
		sh.editPath = nil
		return nil
	}
	keep := ends[len(ends)-1-count]
	sh.editPath = sh.editPath[:keep:keep]
	return nil
}

func (sh *interactiveShell) cmdTop() error {
	if sh.mode != modeConfiguration {
		return fmt.Errorf("'top' command only available in configuration mode")
	}
	sh.editPath = nil
	sh.editStack = nil
	return nil
}

// previousLevel returns the level that the last "edit" was entered from. Levels
// that "up" or "top" already left behind are skipped.
func (sh *interactiveShell) previousLevel() []string {
	for len(sh.editStack) > 0 {
		last := sh.editStack[len(sh.editStack)-1]
		sh.editStack = sh.editStack[:len(sh.editStack)-1]
		if len(last) < len(sh.editPath) && slices.Equal(last, sh.editPath[:len(last)]) {
			return last
		}
	}
	return nil
}

// cmdExit leaves the current hierarchy level, then configuration mode, then
// the shell.
func (sh *interactiveShell) cmdExit(ctx context.Context, args []string) error {
	if sh.mode != modeConfiguration {
		return errExit
	}
	leave := len(args) == 1 && args[0] == "configuration-mode"
	if len(args) > 0 && !leave {
		return fmt.Errorf("usage: exit [configuration-mode]")
	}
	if !leave && len(sh.editPath) > 0 {
		sh.editPath = sh.previousLevel()
		return nil
	}
	// Leaving discards the candidate, so ask only when there is something to lose.
	_, changed, err := sh.client.Diff(ctx, sh.sessionID)
	if err != nil {
		fmt.Printf("Unable to check for uncommitted changes: %v\n", err)
	} else if changed {
		fmt.Println("The configuration has been changed but not committed")
	}
	if (err != nil || changed) && !sh.confirm("Discard uncommitted changes and exit? [yes,no] (no) ") {
		return nil
	}
	if err := sh.exitConfigurationMode(ctx); err != nil {
		return fmt.Errorf("exit configuration mode: %w", err)
	}
	fmt.Println("Exiting configuration mode")
	return nil
}

// confirm asks a yes/no question on the terminal. Anything but yes declines.
func (sh *interactiveShell) confirm(question string) bool {
	var answer string
	switch {
	case sh.ask != nil:
		answer = sh.ask(question)
	case sh.rl != nil:
		sh.asking = true
		sh.rl.HistoryDisable()
		sh.rl.SetPrompt(question)
		answer, _ = sh.rl.Readline()
		sh.rl.HistoryEnable()
		sh.asking = false
	}
	answer = strings.ToLower(strings.TrimSpace(answer))
	return answer == "yes" || answer == "y"
}
