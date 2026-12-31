//go:build !wasm

package context

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/zalando/go-keyring"

	"github.com/flanksource/commons-db/types"
)

// fillGitCredential runs `git credential fill`. It runs outside any repository, so
// that only the configuration of the user and the system chooses the helpers.
func fillGitCredential(ctx Context, wanted types.GitCredentialReference) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "git", "credential", "fill")
	cmd.Dir = string(filepath.Separator)
	cmd.Env = append(slices.DeleteFunc(os.Environ(), func(variable string) bool {
		return strings.HasPrefix(variable, "GIT_DIR=") || strings.HasPrefix(variable, "GIT_WORK_TREE=")
	}), "GIT_TERMINAL_PROMPT=0", "GIT_ASKPASS=", "GCM_INTERACTIVE=never")
	cmd.Stdin = strings.NewReader(gitCredentialRequest(wanted))
	// A helper can outlive git and keep its output open.
	cmd.WaitDelay = time.Second
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("git credential fill: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	return stdout.Bytes(), nil
}

func readKeychain(wanted types.KeychainReference) (string, error) {
	value, err := keyring.Get(wanted.Service, wanted.Account)
	if err != nil {
		return "", fmt.Errorf("read the keychain: %w", err)
	}
	return value, nil
}
