package facet

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// defaultCLITimeout bounds a local render whose Request sets none. A cold one
// pays a pnpm install, so this is generous on purpose.
const defaultCLITimeout = 5 * time.Minute

// RenderCLI renders through the local facet binary, running
// `facet <format> <entry> --data <file> -o <file>` in Request.SrcDir.
func RenderCLI(ctx context.Context, req Request) ([]byte, error) {
	if err := req.validate(); err != nil {
		return nil, err
	}
	flags, err := cliFlags(req)
	if err != nil {
		return nil, err
	}
	binary, err := exec.LookPath("facet")
	if err != nil {
		return nil, fmt.Errorf(
			"%w: install it with `npm install -g @flanksource/facet-cli`, or configure a facet server: %w",
			ErrRendererUnavailable, err)
	}

	workDir, err := os.MkdirTemp("", "facet-render-*")
	if err != nil {
		return nil, fmt.Errorf("create render directory: %w", err)
	}
	defer os.RemoveAll(workDir)

	dataFile := filepath.Join(workDir, "data.json")
	if err := writeData(dataFile, req.Data); err != nil {
		return nil, err
	}
	// facet treats an -o without an extension as a directory and names the file
	// after the data; a full file name inside a private directory pins the path
	// and lets sibling outputs (e.g. a bundle's .js) be cleaned up with it.
	outputFile := filepath.Join(workDir, "render."+req.Format)

	args := append([]string{req.Format, req.Entry, "--data", dataFile, "-o", outputFile}, flags...)
	if err := runFacet(ctx, binary, req, args); err != nil {
		return nil, err
	}
	rendered, err := os.ReadFile(outputFile)
	if err != nil {
		return nil, fmt.Errorf("read rendered output: %w", err)
	}
	return rendered, nil
}

func writeData(path string, data any) error {
	encoded, err := json.Marshal(data)
	if err != nil {
		return fmt.Errorf("marshal render data: %w", err)
	}
	if err := os.WriteFile(path, encoded, 0o600); err != nil {
		return fmt.Errorf("write data file: %w", err)
	}
	return nil
}

func runFacet(ctx context.Context, binary string, req Request, args []string) error {
	timeout := req.Timeout
	if timeout <= 0 {
		timeout = defaultCLITimeout
	}
	renderCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	command := exec.CommandContext(renderCtx, binary, args...)
	command.Dir = req.SrcDir
	output, err := command.CombinedOutput()
	if err == nil {
		return nil
	}
	if errors.Is(renderCtx.Err(), context.DeadlineExceeded) {
		return fmt.Errorf("facet render timed out after %s: %s", timeout, strings.TrimSpace(string(output)))
	}
	// facet's own output is the only thing that says why a render failed.
	return fmt.Errorf("facet render failed: %w: %s", err, strings.TrimSpace(string(output)))
}
