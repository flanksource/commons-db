package azure

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
)

// CompileBicep compiles a .bicep file to the JSON that a Deployment needs, since
// Resource Manager does not read Bicep. Command is the bicep program.
func CompileBicep(ctx context.Context, command, path string) (json.RawMessage, error) {
	build := exec.CommandContext(ctx, command, "build", "--stdout", path) //nolint:gosec // the caller chooses the program
	var stdout, stderr bytes.Buffer
	build.Stdout, build.Stderr = &stdout, &stderr
	if err := build.Run(); err != nil {
		return nil, fmt.Errorf("azure: compiling %s: %w: %s", path, err, bytes.TrimSpace(stderr.Bytes()))
	}
	if !json.Valid(stdout.Bytes()) {
		return nil, fmt.Errorf("azure: compiling %s: %s did not print a template", path, command)
	}
	return stdout.Bytes(), nil
}
