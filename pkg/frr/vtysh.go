package frr

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"sync"
)

// VtyshRunner executes one vtysh command.
type VtyshRunner func(ctx context.Context, command string) ([]byte, error)

func runVtyshCommand(ctx context.Context, command string) ([]byte, error) {
	return runVtyshSession(ctx, []string{command})
}

// runVtyshSession executes commands in order within one vtysh invocation and
// returns vtysh's stdout.
func runVtyshSession(ctx context.Context, commands []string) ([]byte, error) {
	vtyshPath, err := lookupVtyshPath()
	if err != nil {
		if errors.Is(err, os.ErrPermission) {
			return nil, NewPermissionDeniedError("find vtysh", err)
		}
		return nil, NewToolNotFoundError("vtysh")
	}
	args := make([]string, 0, len(commands)*2)
	for _, command := range commands {
		args = append(args, "-c", command)
	}
	output, diagnostics, err := runVtysh(ctx, vtyshPath, args...)
	if err != nil {
		commandErr := commandFailureError(diagnostics, err)
		if commandFailureLooksPermissionDenied(diagnostics, err) {
			return output, NewPermissionDeniedError("run vtysh command", commandErr)
		}
		return output, commandErr
	}
	return output, nil
}

// os/exec copies stdout and stderr concurrently when their writers differ.
// Expose only Write so io.Copy cannot bypass the lock via bytes.Buffer.ReadFrom.
type vtyshDiagnostics struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (d *vtyshDiagnostics) Write(p []byte) (int, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.buf.Write(p)
}

// runVtysh returns vtysh's stdout separately from the combined diagnostics.
// Under NoNewPrivileges vtysh prints a PAM account warning on stderr without
// a trailing newline, which would otherwise corrupt JSON and config output.
func runVtysh(ctx context.Context, vtyshPath string, args ...string) (stdout, diagnostics []byte, err error) {
	var out bytes.Buffer
	var combined vtyshDiagnostics
	cmd := exec.CommandContext(ctx, vtyshPath, args...)
	cmd.Stdout = io.MultiWriter(&out, &combined)
	cmd.Stderr = &combined
	err = cmd.Run()
	// Run waits for both copy goroutines before returning.
	return out.Bytes(), combined.buf.Bytes(), err
}
