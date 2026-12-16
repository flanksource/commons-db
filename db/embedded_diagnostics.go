package db

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/flanksource/commons/logger"
)

const (
	statementStatsLibrary = "pg_stat_statements"
	embeddedRestartWait   = 60 * time.Second
)

// PendingRestartError reports a reused embedded server whose performance
// diagnostics settings are saved in its cluster but not yet loaded, because
// other clients are connected and a restart would cut them off.
type PendingRestartError struct {
	DataDir string
	// Clients counts the other client connections by application_name.
	Clients []ConnectedClient
	PgCtl   string
}

// ConnectedClient is one application_name connected to the server.
type ConnectedClient struct {
	Application string
	Connections int
}

func (e *PendingRestartError) Error() string {
	clients := make([]string, 0, len(e.Clients))
	for _, client := range e.Clients {
		clients = append(clients, fmt.Sprintf("%s ×%d", client.Application, client.Connections))
	}
	return fmt.Sprintf(
		"PostgreSQL performance diagnostics are saved in %s but need a restart to load %s, "+
			"and other clients are connected (%s); stop them, or restart it with `%s restart -D %s -m fast`",
		filepath.Join(e.DataDir, "postgresql.auto.conf"),
		statementStatsLibrary,
		strings.Join(clients, ", "),
		e.PgCtl,
		e.DataDir,
	)
}

func splitPreloadLibraries(value string) []string {
	var libraries []string
	for _, library := range strings.Split(value, ",") {
		if library = strings.Trim(strings.TrimSpace(library), `"`); library != "" {
			libraries = append(libraries, library)
		}
	}
	return libraries
}

// withStatementStats returns the shared_preload_libraries value that keeps
// every library already listed and adds pg_stat_statements once.
func withStatementStats(preloadedLibraries string) string {
	libraries := splitPreloadLibraries(preloadedLibraries)
	if !slices.Contains(libraries, statementStatsLibrary) {
		libraries = append(libraries, statementStatsLibrary)
	}
	return strings.Join(libraries, ",")
}

// persistPerformanceDiagnostics writes the diagnostics settings into the
// cluster's postgresql.auto.conf, so the server keeps them however it is
// restarted, and reloads the configuration so track_io_timing applies at once.
// Only for a cluster this config owns: an external server stays operator-managed.
func persistPerformanceDiagnostics(ctx context.Context, conn *pgx.Conn) error {
	// The files, not the running values: settings passed as start flags
	// (embeddedStartParameters) are lost on any restart that omits them.
	var libraries, ioTiming string
	if err := conn.QueryRow(ctx, `
SELECT
  coalesce((SELECT setting FROM pg_file_settings
    WHERE name = 'shared_preload_libraries' AND error IS NULL ORDER BY seqno DESC LIMIT 1), ''),
  coalesce((SELECT setting FROM pg_file_settings
    WHERE name = 'track_io_timing' AND error IS NULL ORDER BY seqno DESC LIMIT 1), 'off')`,
	).Scan(&libraries, &ioTiming); err != nil {
		return fmt.Errorf("read configured PostgreSQL performance diagnostics settings: %w", err)
	}
	var statements []string
	if merged := withStatementStats(libraries); merged != strings.Join(splitPreloadLibraries(libraries), ",") {
		statements = append(statements, fmt.Sprintf(
			"ALTER SYSTEM SET shared_preload_libraries = '%s'", strings.ReplaceAll(merged, "'", "''"),
		))
	}
	if ioTiming != "on" {
		statements = append(statements, "ALTER SYSTEM SET track_io_timing = on")
	}
	if len(statements) == 0 {
		return nil
	}
	for _, statement := range append(statements, "SELECT pg_reload_conf()") {
		if _, err := conn.Exec(ctx, statement); err != nil {
			return fmt.Errorf("save PostgreSQL performance diagnostics (%s): %w", statement, err)
		}
	}
	return nil
}

// otherClients lists the client connections to the server other than conn's.
func otherClients(ctx context.Context, conn *pgx.Conn) ([]ConnectedClient, error) {
	rows, err := conn.Query(ctx, `
SELECT coalesce(nullif(application_name, ''), '(unnamed)'), count(*)
FROM pg_stat_activity
WHERE backend_type = 'client backend' AND pid <> pg_backend_pid()
GROUP BY 1 ORDER BY 1`)
	if err != nil {
		return nil, fmt.Errorf("list PostgreSQL client connections: %w", err)
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (ConnectedClient, error) {
		var client ConnectedClient
		return client, row.Scan(&client.Application, &client.Connections)
	})
}

// restartForPerformanceDiagnostics restarts a reused server whose diagnostics
// settings are saved but not loaded. It refuses while other clients are
// connected, naming them, rather than cut them off.
func (r *embeddedRuntime) restartForPerformanceDiagnostics(dsn string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		return fmt.Errorf("connect to embedded PostgreSQL: %w", err)
	}
	// A connection closed a moment ago is still listed while its backend exits,
	// so only clients that stay connected for a short while count.
	var clients []ConnectedClient
	for deadline := time.Now().Add(2 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		if clients, err = otherClients(ctx, conn); err != nil || len(clients) == 0 || time.Now().After(deadline) {
			break
		}
	}
	_ = conn.Close(context.Background())
	if err != nil {
		return err
	}
	if len(clients) > 0 {
		return &PendingRestartError{DataDir: r.dataPath, Clients: clients, PgCtl: r.pgCtl()}
	}

	logger.Infof("restarting embedded postgres on port %d to load %s", r.port, statementStatsLibrary)
	restart := exec.Command(r.pgCtl(), "restart", //nolint:gosec // pg_ctl from this config's own binaries
		"-D", r.dataPath, "-m", "fast", "-w",
		"-t", fmt.Sprint(int(embeddedRestartWait.Seconds())),
		"-l", filepath.Join(r.config.DataDir, "restart.log"))
	if output, err := restart.CombinedOutput(); err != nil {
		return fmt.Errorf("restart embedded PostgreSQL to load %s: %w: %s",
			statementStatsLibrary, err, strings.TrimSpace(string(output)))
	}
	if err := waitReady(dsn, embeddedRestartWait); err != nil {
		return fmt.Errorf("embedded postgres never became ready after restart: %w", err)
	}
	return nil
}

func isPerformanceDiagnosticsError(err error) bool {
	var diagnostics *PerformanceDiagnosticsError
	return errors.As(err, &diagnostics)
}
