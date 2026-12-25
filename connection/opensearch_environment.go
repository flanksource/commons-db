//go:build !wasm

package connection

import (
	"encoding/json"
	"fmt"
	"os/exec"
	"strconv"

	"github.com/flanksource/commons-db/context"
)

func setupOpenSearchConnection(ctx context.Context, conn *OpenSearchConnection, cmd *exec.Cmd) error {
	if err := conn.Hydrate(ctx); err != nil {
		return fmt.Errorf("hydrate opensearch connection: %w", err)
	}
	urls, err := json.Marshal(conn.URLs)
	if err != nil {
		return err
	}
	cmd.Env = append(cmd.Env, "OPENSEARCH_URLS="+string(urls), "OPENSEARCH_USERNAME="+conn.Username.ValueStatic, "OPENSEARCH_PASSWORD="+conn.Password.ValueStatic, "OPENSEARCH_INDEX="+conn.Index, "OPENSEARCH_INSECURE_SKIP_VERIFY="+strconv.FormatBool(conn.InsecureSkipVerify))
	return nil
}
