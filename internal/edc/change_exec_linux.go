//go:build linux

package edc

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"strings"
)

type systemChangeRunner struct{}

func (systemChangeRunner) run(ctx context.Context, name string, args ...string) (string, error) {
	return commandOutput(ctx, name, args...)
}

func (systemChangeRunner) runInput(ctx context.Context, input []byte, name string, args ...string) (string, error) {
	command := exec.CommandContext(ctx, name, args...)
	command.Stdin = bytes.NewReader(input)
	output, err := command.CombinedOutput()
	if len(output) > probeOutputLimit {
		output = output[:probeOutputLimit]
	}
	return strings.TrimSpace(string(output)), err
}

func (systemChangeRunner) saveIPTables(ctx context.Context) (string, error) {
	var stdout, stderr bytes.Buffer
	command := exec.CommandContext(ctx, "iptables-save")
	command.Stdout, command.Stderr = &stdout, &stderr
	if err := command.Run(); err != nil {
		if detail := strings.TrimSpace(stderr.String()); detail != "" {
			return "", fmt.Errorf("%w: %s", err, detail)
		}
		return "", err
	}
	return stdout.String(), nil
}

func newChangeRunner() (changeRunner, bool) { return systemChangeRunner{}, true }
