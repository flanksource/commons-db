package db

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestEmbeddedConfiguration(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "Embedded PostgreSQL Configuration Suite")
}

// TestFreePort_ReturnsPositive is cheap and runs without spinning postgres.
func TestFreePort_ReturnsPositive(t *testing.T) {
	port, err := FreePort()
	require.NoError(t, err)
	assert.Greater(t, port, 0)
	assert.Less(t, port, 65536)
}

func TestPerformanceDiagnosticStartParameters(t *testing.T) {
	assert.Empty(t, performanceDiagnosticStartParameters(false))
	assert.Equal(t, map[string]string{
		"shared_preload_libraries": "pg_stat_statements",
		"track_io_timing":          "on",
	}, performanceDiagnosticStartParameters(true))
}

func TestValidatePerformanceDiagnosticSettings(t *testing.T) {
	tests := []struct {
		name               string
		preloadedLibraries string
		trackIOTiming      string
		wantError          string
	}{
		{
			name:               "ready",
			preloadedLibraries: "auto_explain, pg_stat_statements",
			trackIOTiming:      "on",
		},
		{
			name:          "statement statistics not preloaded",
			trackIOTiming: "on",
			wantError:     "PostgreSQL performance diagnostics require shared_preload_libraries=pg_stat_statements; update the server configuration and restart PostgreSQL",
		},
		{
			name:               "IO timing disabled",
			preloadedLibraries: "pg_stat_statements",
			trackIOTiming:      "off",
			wantError:          "PostgreSQL performance diagnostics require track_io_timing=on; update the server configuration and restart PostgreSQL",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validatePerformanceDiagnosticSettings(tt.preloadedLibraries, tt.trackIOTiming)
			if tt.wantError == "" {
				require.NoError(t, err)
				return
			}
			require.EqualError(t, err, tt.wantError)
		})
	}
}

// TestStartEmbedded_StartPingStop is an integration test. The
// fergusstrange/embedded-postgres library downloads a ~50MB postgres tarball
// on first run — in CI environments without network we skip rather than fail.
// Set COMMONS_DB_EMBEDDED_TEST=1 to opt in locally.
func TestStartEmbedded_StartPingStop(t *testing.T) {
	if os.Getenv("COMMONS_DB_EMBEDDED_TEST") == "" {
		t.Skip("set COMMONS_DB_EMBEDDED_TEST=1 to run embedded-postgres integration tests")
	}
	dir := t.TempDir()

	dsn, stop, err := StartEmbedded(EmbeddedConfig{
		DataDir:  dir,
		Database: "test",
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = stop() })

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, err := pgx.Connect(ctx, dsn)
	require.NoError(t, err)
	defer conn.Close(context.Background()) //nolint:errcheck

	var one int
	require.NoError(t, conn.QueryRow(context.Background(), "select 1").Scan(&one))
	assert.Equal(t, 1, one)

	// Cluster files should have been created under the DataDir.
	_, statErr := os.Stat(filepath.Join(dir, "data", "PG_VERSION"))
	assert.NoError(t, statErr, "embedded postgres should have initialized a cluster")
}

func TestStartEmbedded_PerformanceDiagnostics(t *testing.T) {
	if os.Getenv("COMMONS_DB_EMBEDDED_TEST") == "" {
		t.Skip("set COMMONS_DB_EMBEDDED_TEST=1 to run embedded-postgres integration tests")
	}
	dir := t.TempDir()

	dsn, stop, err := StartEmbedded(EmbeddedConfig{
		DataDir:                dir,
		Database:               "diagnostics",
		PerformanceDiagnostics: true,
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = stop() })

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, err := pgx.Connect(ctx, dsn)
	require.NoError(t, err)
	defer conn.Close(context.Background()) //nolint:errcheck

	var preloadedLibraries, trackIOTiming, extension string
	require.NoError(t, conn.QueryRow(ctx, "SHOW shared_preload_libraries").Scan(&preloadedLibraries))
	require.NoError(t, conn.QueryRow(ctx, "SHOW track_io_timing").Scan(&trackIOTiming))
	require.NoError(t, conn.QueryRow(ctx,
		"SELECT extname FROM pg_extension WHERE extname = 'pg_stat_statements'").Scan(&extension))
	assert.Contains(t, preloadedLibraries, "pg_stat_statements")
	assert.Equal(t, "on", trackIOTiming)
	assert.Equal(t, "pg_stat_statements", extension)
}

func TestWithStatementStats(t *testing.T) {
	for configured, want := range map[string]string{
		"":                                 "pg_stat_statements",
		"auto_explain":                     "auto_explain,pg_stat_statements",
		"auto_explain, pg_stat_statements": "auto_explain,pg_stat_statements",
		`"pg_stat_statements"`:             "pg_stat_statements",
	} {
		assert.Equal(t, want, withStatementStats(configured), "configured %q", configured)
	}
}

// startWithoutDiagnostics leaves a cluster running the way a plain
// `pg_ctl restart`, which omits the diagnostics start flags, leaves it, and
// stops it when the test ends. The restart also drops the connection
// embedded-postgres's health check leaks in the process that started it.
func startWithoutDiagnostics(t *testing.T, dir string) *embeddedRuntime {
	t.Helper()
	_, _, err := StartEmbedded(EmbeddedConfig{DataDir: dir, Database: "diagnostics", KeepRunning: true})
	require.NoError(t, err)
	runtime, err := newEmbeddedRuntime(EmbeddedConfig{DataDir: dir, Database: "diagnostics"})
	require.NoError(t, err)
	require.NoError(t, runtime.resolveLockedConfig())
	t.Cleanup(func() {
		_ = exec.Command(runtime.pgCtl(), "stop", "-D", runtime.dataPath, "-m", "immediate").Run()
	})
	output, err := exec.Command(runtime.pgCtl(), "restart", "-D", runtime.dataPath, "-m", "fast", "-w",
		"-l", filepath.Join(dir, "plain-restart.log")).CombinedOutput()
	require.NoError(t, err, string(output))
	return runtime
}

func requireSavedDiagnostics(t *testing.T, dir string) {
	t.Helper()
	saved, err := os.ReadFile(filepath.Join(dir, "data", "postgresql.auto.conf"))
	require.NoError(t, err)
	assert.Contains(t, string(saved), "shared_preload_libraries = 'pg_stat_statements'")
	assert.Contains(t, string(saved), "track_io_timing = 'on'")
}

func TestStartEmbedded_RestartsReusedServerToLoadDiagnostics(t *testing.T) {
	if os.Getenv("COMMONS_DB_EMBEDDED_TEST") == "" {
		t.Skip("set COMMONS_DB_EMBEDDED_TEST=1 to run embedded-postgres integration tests")
	}
	dir := t.TempDir()
	startWithoutDiagnostics(t, dir)

	dsn, _, err := StartEmbedded(EmbeddedConfig{DataDir: dir, Database: "diagnostics", PerformanceDiagnostics: true})
	require.NoError(t, err)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, err := pgx.Connect(ctx, dsn)
	require.NoError(t, err)
	defer conn.Close(context.Background()) //nolint:errcheck
	var preloadedLibraries, trackIOTiming, extension string
	require.NoError(t, conn.QueryRow(ctx, "SHOW shared_preload_libraries").Scan(&preloadedLibraries))
	require.NoError(t, conn.QueryRow(ctx, "SHOW track_io_timing").Scan(&trackIOTiming))
	require.NoError(t, conn.QueryRow(ctx,
		"SELECT extname FROM pg_extension WHERE extname = 'pg_stat_statements'").Scan(&extension))
	assert.Equal(t, "pg_stat_statements", preloadedLibraries)
	assert.Equal(t, "on", trackIOTiming)
	assert.Equal(t, "pg_stat_statements", extension)
	requireSavedDiagnostics(t, dir)
}

func TestStartEmbedded_ConnectedClientDefersDiagnosticsRestart(t *testing.T) {
	if os.Getenv("COMMONS_DB_EMBEDDED_TEST") == "" {
		t.Skip("set COMMONS_DB_EMBEDDED_TEST=1 to run embedded-postgres integration tests")
	}
	dir := t.TempDir()
	runtime := startWithoutDiagnostics(t, dir)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	client, err := pgx.Connect(ctx, runtime.dsn()+"&application_name=held-client")
	require.NoError(t, err)
	defer client.Close(context.Background()) //nolint:errcheck
	var startedBefore time.Time
	require.NoError(t, client.QueryRow(ctx, "SELECT pg_postmaster_start_time()").Scan(&startedBefore))

	_, _, err = StartEmbedded(EmbeddedConfig{DataDir: dir, Database: "diagnostics", PerformanceDiagnostics: true})
	var pending *PendingRestartError
	require.ErrorAs(t, err, &pending)
	assert.Equal(t, []ConnectedClient{{Application: "held-client", Connections: 1}}, pending.Clients)
	requireSavedDiagnostics(t, dir)

	var startedAfter time.Time
	require.NoError(t, client.QueryRow(ctx, "SELECT pg_postmaster_start_time()").Scan(&startedAfter))
	assert.Equal(t, startedBefore, startedAfter, "the server must not restart under a connected client")
}
