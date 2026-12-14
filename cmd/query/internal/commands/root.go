package commands

import (
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/spf13/cobra"

	"github.com/flanksource/clicky"
	"github.com/flanksource/commons-db/cmd/query/internal/app"
	"github.com/flanksource/commons-db/cmd/query/profiles"
)

type Options struct {
	Args      []string
	Stdout    io.Writer
	Stderr    io.Writer
	BuildInfo BuildInfo
}

func New(options Options) (*Root, error) {
	root, err := newTree(options)
	if err != nil {
		return nil, err
	}
	root.PersistentPreRunE = func(cmd *cobra.Command, _ []string) error { return root.capture.arm(cmd) }
	return root, nil
}

// newTree binds every global flag before any profile command is built, so a
// profile's params and filters can see which names they must not shadow.
func newTree(options Options) (*Root, error) {
	if options.BuildInfo.Version == "" {
		return nil, fmt.Errorf("query build version is required")
	}
	if options.BuildInfo.Commit == "" {
		return nil, fmt.Errorf("query build commit is required")
	}
	if options.BuildInfo.Date == "" {
		return nil, fmt.Errorf("query build date is required")
	}
	root := &cobra.Command{
		Use:   "query",
		Short: "Connections, query profiles, and a web app to run them",
	}
	root.Version = options.BuildInfo.String()
	root.SetVersionTemplate("{{.Version}}\n")
	root.AddCommand(newVersion(options.BuildInfo))
	root.SetArgs(options.Args)
	root.SetOut(options.Stdout)
	root.SetErr(options.Stderr)
	root.PersistentFlags().String("config-dir", app.ResolveConfigDir(options.Args), "Query state directory (defaults to XDG config)")
	root.PersistentFlags().String("profiles-dir", app.ResolveProfilesDir(options.Args), "Directory of profile YAML files")
	root.PersistentFlags().String("db", app.ResolveDBURL(options.Args),
		"PostgreSQL DSN, which also stores profiles; \"embedded\" uses the cluster the web app shares and keeps profiles in --profiles-dir; empty runs without a database")
	database, err := app.ResolveDatabaseOptions(options.Args)
	if err != nil {
		return nil, err
	}
	root.PersistentFlags().String("data-dir", database.DataDir, "Embedded postgres data directory (default: $XDG_DATA_HOME/flanksource/query/postgres)")
	tree := &Root{Command: root, capture: bindCaptureFlags(root)}
	// Version reporting must remain available when profile configuration is invalid.
	if requestsVersion(options.Args) {
		return tree, nil
	}
	if requestsProjections(options.Args) {
		projections, close := newProjections(options)
		root.AddCommand(projections)
		tree.close = close
		return tree, nil
	}
	clicky.BindAllFlags(root.PersistentFlags(), "format", "tasks")
	root.AddCommand(newConnections(options.Args))
	if requestsConnections(options.Args) {
		return tree, nil
	}

	if requestsMetadataOnly(options.Args) {
		database = app.DatabaseOptions{}
	}
	application, err := app.New(app.Options{
		Args: options.Args, Stdout: options.Stdout, Stderr: options.Stderr, Database: database,
	})
	if err != nil {
		return nil, fmt.Errorf("initialize query application: %w", err)
	}
	tree.close = application.Close
	root.AddCommand(newServe(application), newSchema(), newTrace(application), newTop(application))

	if err := application.RegisterEntities(context.Background()); err != nil {
		return nil, err
	}
	clicky.GenerateCLI(root)
	if requestsMetadataOnly(options.Args) {
		projections, _ := newProjections(options) // only described, so there is nothing to close
		root.AddCommand(projections)
	}
	// projections is reserved even when absent: `query projections` always
	// reaches the built-in (requestsProjections returns before this point), so
	// a profile must not be named for it in --help either.
	if err := application.Profiles.ExposeCommands(root, profiles.ExposeOptions{
		Reserved: []string{"help", "completion", "projections"},
	}); err != nil {
		return nil, fmt.Errorf("expose profile commands: %w", err)
	}
	return tree, nil
}

// flagsWithValues are the persistent flags whose value would otherwise be read
// as the command name by the scanners below.
var flagsWithValues = map[string]bool{
	"--config-dir": true, "--profiles-dir": true, "--db": true, "--data-dir": true,
	"--format": true, "--har": true, "--har-level": true, "-P": true, "--properties": true,
}

// metadataOnlyCommands describe the CLI rather than run it. They read neither
// profiles nor connections, so building their command tree must not open — let
// alone start — a database.
var metadataOnlyCommands = map[string]bool{
	"version": true, "help": true, "completion": true, "schema": true,
	"__complete": true, "__completeNoDesc": true,
}

func requestsVersion(args []string) bool {
	for index := 0; index < len(args); index++ {
		switch arg := args[index]; {
		case arg == "--version":
			return true
		case flagsWithValues[arg]:
			index++
		case strings.HasPrefix(arg, "-"):
		default:
			return arg == "version"
		}
	}
	return false
}

// requestsMetadataOnly reports whether args ask for help, the version or
// completion rather than to run a command. A command's --help can follow it
// and its sub-commands, so every argument up to "--" is read, not only those
// before the command.
func requestsMetadataOnly(args []string) bool {
	command := ""
	for index := 0; index < len(args); index++ {
		switch arg := args[index]; {
		case arg == "--":
			index = len(args)
		case arg == "--version" || arg == "--help" || arg == "-h":
			return true
		case flagsWithValues[arg]:
			index++
		case strings.HasPrefix(arg, "-"):
		case command == "":
			command = arg
		}
	}
	// No command is a request for the root help text.
	return command == "" || metadataOnlyCommands[command]
}
