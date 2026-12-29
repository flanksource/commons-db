package app

import (
	"context"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"time"

	"github.com/flanksource/clicky/task"
	"github.com/flanksource/commons-db/cmd/query/connections"
	"github.com/flanksource/commons-db/cmd/query/profiles"
	"github.com/flanksource/commons-db/cmd/query/schedules"
	"github.com/flanksource/commons-db/cmd/query/secretcatalog"
	"github.com/flanksource/commons-db/cmd/query/sessions"
	"github.com/flanksource/commons-db/cmd/query/snapshots"
	"github.com/flanksource/commons-db/connection/plugin"
	dbcontext "github.com/flanksource/commons-db/context"
	"github.com/flanksource/commons-db/models"
	"github.com/flanksource/commons-db/query"
	"github.com/flanksource/commons-db/query/profilestore"
)

type Options struct {
	Args   []string
	Stdout io.Writer
	Stderr io.Writer
	// Database selects the profile and connection store. A zero value keeps the
	// YAML file store, which is what metadata-only invocations pass so that
	// building the command tree never starts PostgreSQL.
	Database DatabaseOptions
}

type App struct {
	Runtime        *Runtime
	Connections    *connections.Service
	Profiles       *profiles.Service
	Schedules      *schedules.Service
	Sessions       *sessions.Runner
	fileStore      *profiles.FileStore
	snapshots      *snapshots.Manager
	profileStore   profiles.StoreProvider
	scheduleStore  schedules.StoreProvider
	scheduleRunner *schedules.Runner
	scheduler      *task.Scheduler
	traces         *tracePlugins
	plugins        *plugin.Registry
	closeSources   func() error
	// resolveConnections makes a context resolve plugin, file, trace and
	// snapshot connections.
	resolveConnections func(dbcontext.Context) dbcontext.Context
	stdout             io.Writer
	stderr             io.Writer
}

func New(options Options) (*App, error) {
	if options.Stdout == nil || options.Stderr == nil {
		return nil, fmt.Errorf("application output writers are required")
	}
	fileStore, err := profiles.NewFileStore(ResolveProfilesDir(options.Args))
	if err != nil {
		return nil, err
	}
	runtime, err := NewRuntime(dbcontext.NewContext(context.Background()), fileStore, options.Database)
	if err != nil {
		return nil, err
	}
	// Not under .tmp: snapshots now outlive the process that wrote them, and a
	// directory a restart deliberately preserves should not be named as scratch.
	snapshotManager, err := snapshots.New(snapshots.Options{
		Dir: filepath.Join(ResolveConfigDir(options.Args), "reconciliations"), MaxAge: time.Hour,
	})
	if err != nil {
		return nil, err
	}
	tracePlugins := &tracePlugins{}
	// Bound below: the connection service needs the profile store to count each
	// connection's profiles, and the logs profiles need its connections.
	var connectionService *connections.Service
	var catalog *connectionCatalog
	listConnections := func(options connections.ListOptions) ([]*models.Connection, error) {
		// With no database configured there are no stored connections, only the
		// folder and virtual ones the catalog holds — unfiltered by type.
		if !runtime.DatabaseEnabled() {
			return catalog.ListConnections()
		}
		if connectionService == nil {
			return nil, fmt.Errorf("the connection service is not open yet")
		}
		return connectionService.List(options)
	}
	connectionLogs := connectionLogProfiles{list: func(types string) ([]*models.Connection, error) {
		return listConnections(connections.ListOptions{Type: types})
	}}
	profileStore := func() (profilestore.Store, error) {
		base, err := runtime.ProfileStore()
		if err != nil {
			return nil, err
		}
		snapshotOverlay, err := profiles.NewOverlayStore(base, snapshotManager)
		if err != nil {
			return nil, err
		}
		overlay, err := profiles.NewOverlayStore(snapshotOverlay, connectionLogs)
		if err != nil {
			return nil, err
		}
		return tracePlugins.overlay(overlay)
	}
	catalog, err = newConnectionCatalog(ResolveConfigDir(options.Args), snapshotManager)
	if err != nil {
		return nil, err
	}
	plugins := OpenPlugins()
	closeSources, err := openDataSources()
	if err != nil {
		return nil, err
	}
	resolveConnections := func(ctx dbcontext.Context) dbcontext.Context {
		ctx = ctx.WithConnectionResolver(tracePlugins.resolveConnection(snapshotManager.ResolveConnection)).
			WithConnectionLeaseResolver(snapshotManager.AcquireConnection)
		return plugins.Attach(catalog.files.Attach(ctx))
	}
	if err := runtime.SetContext(resolveConnections(runtime.Context())); err != nil {
		return nil, err
	}
	connectionService, err = connections.New(connections.Options{
		Database: runtime.Database, Context: runtime.Context, DecodeBody: DecodeBody,
		Virtual: catalog, Plugins: plugins,
		Secrets: &secretcatalog.Options{},
		Profiles: func(ctx context.Context) ([]query.Profile, error) {
			store, err := profileStore()
			if err != nil {
				return nil, err
			}
			return store.List(ctx)
		},
	})
	if err != nil {
		return nil, err
	}
	profileService, err := profiles.New(profiles.Options{
		Store: profileStore, Context: runtime.Context, DecodeBody: DecodeBody, Snapshots: snapshotManager,
		OpenAPIExtensions: []profiles.OpenAPIExtension{
			connections.AddConnectionsOpenAPI, profiles.AddSessionsOpenAPI, sessions.AddTracesOpenAPI(tracePlugins.current),
		},
		BeforeExecute: tracePlugins.beforeExecute,
		ListConnections: func(types []string) ([]*models.Connection, error) {
			return listConnections(connections.ListOptions{Types: strings.Join(types, ",")})
		},
	})
	if err != nil {
		return nil, err
	}
	runner, err := sessions.NewRunner(sessions.RunnerOptions{
		Profiles: profileStore, Context: runtime.Context, Stdout: options.Stdout, Stderr: options.Stderr,
	})
	if err != nil {
		return nil, err
	}

	// The schedule store resolves lazily for the same reason the profile one
	// does: building the command tree must not start a database.
	scheduleStore := schedules.StoreProvider(func() (*schedules.Store, error) {
		db, err := runtime.Database()
		if err != nil {
			return nil, err
		}
		return schedules.NewStore(db)
	})
	scheduler := task.NewScheduler(task.SchedulerOptions{Store: scheduleStore.TaskScheduleStore()})
	scheduleRunner, err := schedules.NewRunner(schedules.RunnerOptions{
		Store: scheduleStore, Profiles: profileStore, Context: runtime.Context,
		Reconcile: profileService, Reporter: schedules.NewReporter(),
	})
	if err != nil {
		return nil, err
	}
	scheduleService, err := schedules.New(schedules.Options{
		Store: scheduleStore, Scheduler: scheduler, DecodeBody: DecodeBody,
		Runner: scheduleRunner, Context: runtime.Context,
	})
	if err != nil {
		return nil, err
	}

	return &App{
		Runtime: runtime, Connections: connectionService, Profiles: profileService,
		Schedules: scheduleService, Sessions: runner,
		fileStore: fileStore, snapshots: snapshotManager, profileStore: profileStore, plugins: plugins, closeSources: closeSources, resolveConnections: resolveConnections,
		scheduleStore: scheduleStore, scheduleRunner: scheduleRunner, scheduler: scheduler, traces: tracePlugins,
		stdout: options.Stdout, stderr: options.Stderr,
	}, nil
}

func (a *App) RegisterEntities(ctx context.Context) error {
	a.Connections.RegisterClicky()
	a.Profiles.RegisterClicky()
	if a.Schedules != nil {
		a.Schedules.RegisterClicky()
	}
	if err := a.Profiles.RegisterDynamic(ctx); err != nil {
		return fmt.Errorf("register profile entities: %w", err)
	}
	return nil
}

func (a *App) RunTrace(ctx context.Context, name string, options sessions.TraceOptions) error {
	return a.Sessions.RunTrace(ctx, name, options)
}

func (a *App) RunTop(ctx context.Context, name string, options sessions.TopOptions) error {
	return a.Sessions.RunTop(ctx, name, options)
}
