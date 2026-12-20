package main

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/akam1o/arca-router/internal/model"
	configcli "github.com/akam1o/arca-router/pkg/cli"
	pkgconfig "github.com/akam1o/arca-router/pkg/config"
)

func (sh *interactiveShell) cmdBackup(ctx context.Context, args []string) error {
	if len(args) > 2 && args[0] == "configuration" && args[1] == "managed" {
		return managedBackup(ctx, sh.client, args[2:])
	}
	if len(args) == 2 && args[0] == "configuration" {
		var text string
		var err error
		if sh.mode == modeConfiguration {
			text, err = sh.client.GetCandidate(ctx, sh.sessionID)
		} else {
			text, err = runningConfigurationBackupText(ctx, sh.client)
		}
		if err != nil {
			return err
		}
		return sh.writeConfigurationBackup(args[1], text)
	}

	if len(args) == 4 && args[0] == "configuration" && args[1] == "rollback" {
		rollbackNum, err := parseRollbackNumber(args[2])
		if err != nil {
			return err
		}
		text, err := archivedConfigurationBackupText(ctx, sh.client, rollbackNum)
		if err != nil {
			return err
		}
		return sh.writeConfigurationBackup(args[3], text)
	}

	return fmt.Errorf("usage: backup configuration [rollback <N>] <path>")
}

func (sh *interactiveShell) cmdRestore(ctx context.Context, args []string) error {
	if sh.mode != modeConfiguration {
		return fmt.Errorf("'restore' command only available in configuration mode")
	}
	if len(args) == 4 && args[0] == "configuration" && args[1] == "managed" {
		text, err := verifiedGeneration(args[2], args[3])
		if err != nil {
			return err
		}
		if err := sh.client.ReplaceCandidate(ctx, sh.sessionID, text); err != nil {
			return err
		}
		fmt.Println("candidate replaced; review with compare and commit check before commit")
		return nil
	}
	if len(args) == 2 && args[0] == "configuration" {
		data, err := os.ReadFile(args[1])
		if err != nil {
			return fmt.Errorf("read configuration backup: %w", err)
		}
		text := string(data)
		if err := validateRestorableConfigurationText(text); err != nil {
			return fmt.Errorf("validate configuration backup: %w", err)
		}
		if err := sh.client.ReplaceCandidate(ctx, sh.sessionID, text); err != nil {
			return fmt.Errorf("restore configuration: %w", err)
		}
		fmt.Printf("configuration restored to candidate from %s\n", args[1])
		return nil
	}
	if len(args) == 3 && args[0] == "configuration" && args[1] == "rollback" {
		rollbackNum, err := parseRollbackNumber(args[2])
		if err != nil {
			return err
		}
		text, err := archivedConfigurationBackupText(ctx, sh.client, rollbackNum)
		if err != nil {
			return err
		}
		if err := validateRestorableConfigurationText(text); err != nil {
			return fmt.Errorf("validate rollback configuration: %w", err)
		}
		if err := sh.client.ReplaceCandidate(ctx, sh.sessionID, text); err != nil {
			return fmt.Errorf("restore configuration: %w", err)
		}
		fmt.Printf("configuration restored to candidate from rollback %d\n", rollbackNum)
		return nil
	}
	return fmt.Errorf("usage: restore configuration <path> | restore configuration rollback <N>")
}

func (sh *interactiveShell) writeConfigurationBackup(path, text string) error {
	if err := writeConfigBackupFile(path, text); err != nil {
		return err
	}
	fmt.Printf("configuration backup written to %s\n", path)
	return nil
}

func writeConfigBackupFile(path, text string) error {
	return pkgconfig.WriteConfigBackupFile(path, text)
}

type unredactedRunningClient interface {
	GetRunningUnredacted(context.Context) (string, uint64, error)
}

func runningConfigurationBackupText(ctx context.Context, client showClient) (string, error) {
	if unredacted, ok := client.(unredactedRunningClient); ok {
		text, _, err := unredacted.GetRunningUnredacted(ctx)
		return text, err
	}
	text, _, err := client.GetRunning(ctx)
	return text, err
}

func archivedConfigurationBackupText(ctx context.Context, client showClient, rollbackNum int) (string, error) {
	if rollbackNum == 0 {
		return runningConfigurationBackupText(ctx, client)
	}
	return archivedConfigurationText(ctx, client, rollbackNum)
}

func parseValidatedConfiguration(text string) (*model.RouterConfig, error) {
	cfg, err := pkgconfig.NewParser(strings.NewReader(text)).Parse()
	if err != nil {
		return nil, fmt.Errorf("parse config: %w", err)
	}
	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("validate config: %w", err)
	}
	router := model.FromLegacyConfig(cfg)
	if err := router.Validate(); err != nil {
		return nil, fmt.Errorf("validate model: %w", err)
	}
	return router, nil
}

func validateRestorableConfigurationText(text string) error {
	_, err := parseRestorableConfiguration(text)
	return err
}

func parseRestorableConfiguration(text string) (*model.RouterConfig, error) {
	if pkgconfig.ContainsRedactedSecretValue(text) {
		return nil, fmt.Errorf("redacted configuration text cannot be restored")
	}
	return parseValidatedConfiguration(text)
}

func (sh *interactiveShell) cmdSet(ctx context.Context, args []string) error {
	if sh.mode != modeConfiguration {
		return fmt.Errorf("'set' command only available in configuration mode")
	}
	// Build the full set command and send to daemon
	fullPath := append(sh.editPath, args...)
	setCmd := "set " + configcli.NormalizeConfigPath(fullPath)
	if err := sh.client.EditCandidate(ctx, sh.sessionID, setCmd); err != nil {
		return err
	}
	fmt.Println("[edit]")
	return nil
}

func (sh *interactiveShell) cmdDelete(ctx context.Context, args []string) error {
	if sh.mode != modeConfiguration {
		return fmt.Errorf("'delete' command only available in configuration mode")
	}
	fullPath := append(sh.editPath, args...)
	delCmd := "delete " + configcli.NormalizeConfigPath(fullPath)
	if err := sh.client.EditCandidate(ctx, sh.sessionID, delCmd); err != nil {
		return err
	}
	fmt.Println("[edit]")
	return nil
}

func (sh *interactiveShell) cmdCommit(ctx context.Context, args []string) error {
	if sh.mode != modeConfiguration {
		return fmt.Errorf("'commit' command only available in configuration mode")
	}
	if len(args) > 0 && args[0] == "confirmed" {
		return sh.commitConfirmed(ctx, args[1:])
	}
	if len(args) == 0 {
		if done, err := sh.confirmPending(ctx); done || err != nil {
			return err
		}
	}

	message := ""
	check := false
	andQuit := false

	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "check":
			check = true
		case "and-quit":
			andQuit = true
		case "comment":
			if i+1 < len(args) {
				message = args[i+1]
				i++
			} else {
				return fmt.Errorf("'comment' requires an argument")
			}
		default:
			return fmt.Errorf("unknown commit option: %s", args[i])
		}
	}

	if check && andQuit {
		return fmt.Errorf("'check' and 'and-quit' cannot be used together")
	}
	if check && message != "" {
		return fmt.Errorf("'check' and 'comment' cannot be used together")
	}

	if check {
		if err := sh.client.ValidateCandidate(ctx, sh.sessionID); err != nil {
			return fmt.Errorf("configuration check failed: %w", err)
		}
		sh.printPendingCheck(ctx)
		fmt.Println("configuration check succeeds")
		if err := sh.printChangeImpactPreview(ctx); err != nil {
			return fmt.Errorf("change impact preview failed: %w", err)
		}
		return nil
	}

	diffText, hasChanges, diffErr := sh.client.Diff(ctx, sh.sessionID)
	printRetentionWarning(diffText)
	for _, warning := range commitRollbackArchiveWarnings(ctx, sh.client) {
		fmt.Println(warning)
	}
	user := currentUsername()

	commitID, version, err := sh.client.Commit(ctx, sh.sessionID, user, message)
	if err != nil {
		if diagErr := sh.printCommitFailureDiagnostics(ctx, diffText, hasChanges, diffErr); diagErr != nil {
			return fmt.Errorf("commit failed: %w (diagnostics unavailable: %v)", err, diagErr)
		}
		return fmt.Errorf("commit failed: %w", err)
	}
	fmt.Printf("commit complete (id: %s, version: %d)\n", shortCommitID(commitID), version)
	if diagErr := sh.printPostCommitDiagnostics(ctx, diffText, hasChanges, diffErr); diagErr != nil {
		fmt.Printf("post-commit diagnostics unavailable: %v\n", diagErr)
	}

	if andQuit {
		if err := sh.releaseConfigurationLock(ctx); err != nil {
			return fmt.Errorf("commit complete but failed to exit configuration mode: %w", err)
		}
	}
	return nil
}

func (sh *interactiveShell) cmdRollback(ctx context.Context, args []string) error {
	if sh.mode != modeConfiguration {
		return fmt.Errorf("'rollback' command only available in configuration mode")
	}
	load := len(args) > 0 && args[0] == "load"
	if load {
		args = args[1:]
	}
	if len(args) > 1 || (load && len(args) != 1) {
		return fmt.Errorf("usage: rollback 0 (discard edits) | rollback load <N> (candidate only) | rollback <N> (apply immediately)")
	}
	rollbackNum := 0
	if len(args) > 0 {
		var err error
		rollbackNum, err = parseRollbackNumber(args[0])
		if err != nil {
			return err
		}
	}
	if rollbackNum == 0 {
		return sh.cmdDiscardChanges(ctx)
	}
	if load {
		if err := sh.cmdRestore(ctx, []string{"configuration", "rollback", args[0]}); err != nil {
			return err
		}
		fmt.Println("running configuration unchanged; review with 'show | compare' and 'commit check'")
		return nil
	}

	history, err := sh.client.ListHistory(ctx, rollbackNum+1, 0)
	if err != nil {
		return fmt.Errorf("failed to load commit history: %w", err)
	}
	if len(history) <= rollbackNum {
		availableCommits := len(history) - 1
		if availableCommits < 0 {
			availableCommits = 0
		}
		return fmt.Errorf("not enough history for rollback %d (only %d commits available)", rollbackNum, availableCommits)
	}
	target := history[rollbackNum]
	if detail, err := sh.client.GetCommit(ctx, target.CommitID); err == nil {
		if current, _, err := sh.client.GetRunning(ctx); err == nil {
			printRetentionWarning("- " + retentionLine(current) + "\n+ " + retentionLine(detail.ConfigText))
		}
	}
	user := currentUsername()
	newCommitID, version, err := sh.client.Rollback(ctx, sh.sessionID, target.CommitID, user, fmt.Sprintf("CLI rollback %d", rollbackNum))
	if err != nil {
		return fmt.Errorf("rollback failed: %w", err)
	}
	fmt.Printf("rollback complete (id: %s, version: %d)\n", shortCommitID(newCommitID), version)
	return nil
}

func (sh *interactiveShell) cmdDiscardChanges(ctx context.Context) error {
	if sh.mode != modeConfiguration {
		return fmt.Errorf("'discard-changes' command only available in configuration mode")
	}
	if err := sh.client.Discard(ctx, sh.sessionID); err != nil {
		return err
	}
	fmt.Println("Changes discarded")
	return nil
}

func (sh *interactiveShell) cmdCompare(ctx context.Context) error {
	if sh.mode != modeConfiguration {
		return fmt.Errorf("'compare' command only available in configuration mode")
	}
	diffText, hasChanges, err := sh.client.Diff(ctx, sh.sessionID)
	if err != nil {
		return err
	}
	if !hasChanges {
		fmt.Println("No changes")
	} else {
		fmt.Println(diffText)
	}
	return nil
}

func (sh *interactiveShell) printChangeImpactPreview(ctx context.Context) error {
	diffText, hasChanges, err := sh.client.Diff(ctx, sh.sessionID)
	if err != nil {
		return err
	}
	for _, line := range formatChangeImpactPreview(diffText, hasChanges) {
		fmt.Println(line)
	}
	if hasChanges {
		printRetentionWarning(diffText)
		for _, warning := range commitRollbackArchiveWarnings(ctx, sh.client) {
			fmt.Println(warning)
		}
	}
	for _, line := range sh.classOfServicePreflightLines(ctx, diffText, hasChanges) {
		fmt.Println(line)
	}
	return nil
}

const retentionPrefix = "set system configuration-database max-configurations "

func retentionLine(text string) string {
	for line := range strings.SplitSeq(text, "\n") {
		if strings.HasPrefix(line, retentionPrefix) {
			return line
		}
	}
	return ""
}

func printRetentionWarning(diff string) {
	if warning := retentionWarning(diff); warning != "" {
		fmt.Println(warning)
	}
}

func retentionWarning(diff string) string {
	old, next := pkgconfig.DefaultMaxConfigurations, pkgconfig.DefaultMaxConfigurations
	for line := range strings.SplitSeq(diff, "\n") {
		if len(line) < 2 || !strings.HasPrefix(line[2:], retentionPrefix) {
			continue
		}
		n, err := pkgconfig.ParseMaxConfigurations(strings.TrimPrefix(line[2:], retentionPrefix))
		if err != nil {
			continue
		}
		switch line[:2] {
		case "- ":
			old = n
		case "+ ":
			next = n
		}
	}
	if !pkgconfig.RetentionReduced(old, next) {
		return ""
	}
	warning := fmt.Sprintf("warning: SQLite schema 3 may permanently delete older history (limit %d -> %d, 0 = unlimited) unless overridden at startup", old, next)
	if next == 1 {
		warning += "\nwarning: only the current configuration will remain; manual rollback will be unavailable"
	}
	return warning
}

func (sh *interactiveShell) printCommitFailureDiagnostics(ctx context.Context, diffText string, hasChanges bool, diffErr error) error {
	if diffErr != nil {
		return diffErr
	}
	fmt.Println("commit failure diagnostics:")
	for _, line := range formatChangeImpactPreview(diffText, hasChanges) {
		fmt.Printf("  %s\n", line)
	}
	for _, line := range sh.classOfServicePreflightLines(ctx, diffText, hasChanges) {
		fmt.Printf("  %s\n", line)
	}
	fmt.Println("  next step: resolve the error and run 'commit check'")
	return nil
}

func (sh *interactiveShell) printPostCommitDiagnostics(ctx context.Context, diffText string, hasChanges bool, diffErr error) error {
	if diffErr != nil || !hasChanges || !analyzeChangeImpact(diffText).classOfService.hasChanges() {
		return diffErr
	}
	info, err := sh.client.GetClassOfService(ctx)
	if err != nil {
		return err
	}
	for _, line := range formatClassOfServicePostCommit(info) {
		fmt.Println(line)
	}
	return nil
}

func (sh *interactiveShell) classOfServicePreflightLines(ctx context.Context, diffText string, hasChanges bool) []string {
	if !hasChanges || !analyzeChangeImpact(diffText).classOfService.hasChanges() {
		return nil
	}
	info, err := sh.client.GetClassOfService(ctx)
	if err != nil {
		return []string{"qos preflight: capability check unavailable: " + err.Error()}
	}
	return formatClassOfServicePreflight(info)
}
