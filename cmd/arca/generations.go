package main

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	grpcclient "github.com/akam1o/arca-router/internal/northbound/grpc"
	"github.com/akam1o/arca-router/pkg/auth"
	"github.com/akam1o/arca-router/pkg/config"
)

const generationTime = "20060102T150405.000000000Z"

var generationName = regexp.MustCompile(`^arca-[0-9]{8}T[0-9]{6}\.[0-9]{9}Z-[a-f0-9]{64}\.conf$`)

func isBackupListing(args []string) bool {
	return len(args) >= 4 && slices.Equal(args[:4], []string{"show", "system", "configuration", "backups"})
}

func operationResult(err error) int {
	if err != nil {
		fmt.Fprintln(os.Stderr, "Error:", err)
		return ExitOperationError
	}
	return ExitSuccess
}

func privateDirectory(dir string) error {
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode().Perm() != 0700 || info.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		return fmt.Errorf("use a private 0700 directory owned by the current user")
	}
	return nil
}

func generations(dir string) ([]string, error) {
	if err := privateDirectory(dir); err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, entry := range entries {
		if generationName.MatchString(entry.Name()) {
			ids = append(ids, entry.Name())
		}
	}
	slices.Reverse(ids)
	return ids, nil
}

func verifiedGeneration(dir, id string) (string, error) {
	if !generationName.MatchString(id) {
		return "", fmt.Errorf("invalid backup ID")
	}
	if err := privateDirectory(dir); err != nil {
		return "", err
	}
	data, err := auth.ReadSecretFile(filepath.Join(dir, id))
	if err != nil {
		return "", err
	}
	if !strings.HasSuffix(id, fmt.Sprintf("-%x.conf", sha256.Sum256(data))) {
		return "", fmt.Errorf("backup checksum mismatch")
	}
	text := string(data)
	if strings.TrimSpace(text) == "" || validateRestorableConfigurationText(text) != nil {
		return "", fmt.Errorf("invalid, empty or redacted backup")
	}
	return text, nil
}

func saveGeneration(dir, text string, retain int, now time.Time) (string, error) {
	if retain < 1 || strings.TrimSpace(text) == "" || validateRestorableConfigurationText(text) != nil {
		return "", fmt.Errorf("positive retention and a valid nonempty unredacted configuration required")
	}
	if err := privateDirectory(dir); err != nil {
		return "", err
	}
	d, err := os.Open(dir)
	if err != nil {
		return "", err
	}
	defer func() { _ = d.Close() }()
	if err := syscall.Flock(int(d.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return "", fmt.Errorf("lock backup directory: %w", err)
	}
	ids, err := generations(dir)
	if err != nil {
		return "", err
	}
	stamp := "arca-" + now.UTC().Format(generationTime)
	if len(ids) > 0 && ids[0][:len(stamp)] >= stamp {
		return "", fmt.Errorf("backup timestamp did not advance; check system clock")
	}
	if !strings.HasSuffix(text, "\n") {
		text += "\n"
	}
	id := fmt.Sprintf("%s-%x.conf", stamp, sha256.Sum256([]byte(text)))
	if err := writeConfigBackupFile(filepath.Join(dir, id), text); err != nil {
		return "", err
	}
	if _, err := verifiedGeneration(dir, id); err != nil {
		return "", err
	}
	if err := d.Sync(); err != nil {
		return "", err
	}
	// Only prune verified generations. Keep damaged files for investigation.
	valid := 1
	for _, old := range ids {
		if _, err := verifiedGeneration(dir, old); err != nil {
			return id, fmt.Errorf("backup saved; retention stopped at %s: %w", old, err)
		}
		valid++
		if valid > retain {
			if err := os.Remove(filepath.Join(dir, old)); err != nil {
				return id, fmt.Errorf("backup saved; retention failed: %w", err)
			}
		}
	}
	return id, d.Sync()
}

func managedBackup(ctx context.Context, client showClient, args []string) error {
	if len(args) != 3 || args[1] != "retain" {
		return fmt.Errorf("usage: backup configuration managed <dir> retain <count>")
	}
	n, err := strconv.Atoi(args[2])
	if err != nil || n < 1 {
		return fmt.Errorf("retain must be a positive integer")
	}
	text, err := runningConfigurationBackupText(ctx, client)
	if err != nil {
		return err
	}
	id, err := saveGeneration(args[0], text, n, time.Now())
	if id != "" {
		fmt.Println(id)
	}
	return err
}

func showBackups(ctx context.Context, client showClient, args []string) error {
	if len(args) == 1 {
		ids, err := generations(args[0])
		for _, id := range ids {
			fmt.Println(id)
		}
		return err
	}
	if len(args) != 3 || (args[1] != "verify" && args[1] != "diff") {
		return fmt.Errorf("usage: show system configuration backups <dir> [verify|diff <id>]")
	}
	text, err := verifiedGeneration(args[0], args[2])
	if err != nil {
		return err
	}
	if args[1] == "verify" {
		fmt.Println("checksum and configuration valid")
		return nil
	}
	cfg, err := config.NewParser(strings.NewReader(text)).Parse()
	if err != nil {
		return fmt.Errorf("parse backup")
	}
	redacted, err := config.ToSetCommandsRedactedWithError(cfg)
	if err != nil {
		return fmt.Errorf("redact backup")
	}
	running, _, err := client.GetRunning(ctx)
	if err != nil {
		return err
	}
	fmt.Println(grpcclient.ConfigurationDiff(running, redacted))
	return nil
}
