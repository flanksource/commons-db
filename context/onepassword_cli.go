//go:build !wasm

package context

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"strings"
)

// onePasswordPrompt admits one interactive `op` at a time: concurrent ones each
// prompt, while one started after an approval reuses its authorization.
var onePasswordPrompt = make(chan struct{}, 1)

func runOnePasswordCommand(ctx Context, token string, args ...string) ([]byte, error) {
	if _, err := exec.LookPath("op"); err != nil {
		return nil, fmt.Errorf("1password CLI (op) not found in PATH: %w", err)
	}
	// The executable is fixed, and every caller-supplied argument reaches here
	// only as the return value of a validator that rebuilt it from a constant
	// alphabet, so no byte of argv originates outside this package.
	cmd := exec.CommandContext(ctx, "op", args...)
	cmd.Env = os.Environ()
	if token != "" {
		cmd.Env = append(cmd.Env, "OP_SERVICE_ACCOUNT_TOKEN="+token)
	} else {
		select {
		case onePasswordPrompt <- struct{}{}:
			defer func() { <-onePasswordPrompt }()
		case <-ctx.Done():
			return nil, fmt.Errorf("op %s: waiting for another 1password prompt: %w", strings.Join(args, " "), ctx.Err())
		}
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("op %s failed: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return stdout.Bytes(), nil
}
