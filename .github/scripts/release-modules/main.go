package main

import (
	"bytes"
	"flag"
	"fmt"
	"os"
	"path"
	"strings"

	"golang.org/x/mod/modfile"
	"golang.org/x/mod/semver"
)

type moduleSpec struct {
	file         string
	module       string
	dependencies []string
}

type releaseOptions struct {
	Version string
	Check   bool
	Modules string
}

var modules = []moduleSpec{
	{
		file:   "curl/go.mod",
		module: "github.com/flanksource/commons-db/curl",
	},
	{
		file:         "recordstore/go.mod",
		module:       "github.com/flanksource/commons-db/recordstore",
		dependencies: []string{"github.com/flanksource/commons-db"},
	},
	{
		file:         "cmd/fcurl/go.mod",
		module:       "github.com/flanksource/commons-db/cmd/fcurl",
		dependencies: []string{"github.com/flanksource/commons-db/curl"},
	},
	{
		file:         "git/comments/go.mod",
		module:       "github.com/flanksource/commons-db/git/comments",
		dependencies: []string{"github.com/flanksource/commons-db"},
	},
	{
		file:   "recordstore/parquet/go.mod",
		module: "github.com/flanksource/commons-db/recordstore/parquet",
		dependencies: []string{
			"github.com/flanksource/commons-db",
			"github.com/flanksource/commons-db/recordstore",
		},
	},
	{
		file:   "recordstore/duckdb/go.mod",
		module: "github.com/flanksource/commons-db/recordstore/duckdb",
		dependencies: []string{
			"github.com/flanksource/commons-db",
			"github.com/flanksource/commons-db/recordstore",
			"github.com/flanksource/commons-db/recordstore/parquet",
		},
	},
	{
		file:   "tracing/go.mod",
		module: "github.com/flanksource/commons-db/tracing",
		dependencies: []string{
			"github.com/flanksource/commons-db",
			"github.com/flanksource/commons-db/recordstore",
		},
	},
	{
		file:   "cmd/query/go.mod",
		module: "github.com/flanksource/commons-db/cmd/query",
		dependencies: []string{
			"github.com/flanksource/commons-db",
			"github.com/flanksource/commons-db/plugin",
			"github.com/flanksource/commons-db/recordstore",
			"github.com/flanksource/commons-db/tracing",
		},
	},
	{
		file:         "go.mod",
		module:       "github.com/flanksource/commons-db",
		dependencies: []string{"github.com/flanksource/commons-db/plugin"},
	},
	{
		file:   "plugin/go.mod",
		module: "github.com/flanksource/commons-db/plugin",
	},
}

func rewriteModuleRequirements(content []byte, version string, module string, dependencies []string) ([]byte, error) {
	if !semver.IsValid(version) {
		return nil, fmt.Errorf("invalid release version %q", version)
	}
	file, err := modfile.Parse(module, content, nil)
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", module, err)
	}
	if file.Module == nil || file.Module.Mod.Path != module {
		return nil, fmt.Errorf("expected module %s", module)
	}
	for _, dependency := range dependencies {
		found := false
		for _, requirement := range file.Require {
			if requirement.Mod.Path == dependency {
				found = true
				break
			}
		}
		if !found {
			return nil, fmt.Errorf("module %s is missing requirement %s", module, dependency)
		}
		if err := file.AddRequire(dependency, version); err != nil {
			return nil, fmt.Errorf("set %s requirement in %s: %w", dependency, module, err)
		}
	}
	return file.Format()
}

func prepareRelease(options releaseOptions) error {
	type update struct {
		path    string
		content []byte
		mode    os.FileMode
	}
	updates := make([]update, 0, len(modules))
	selected := map[string]bool{"github.com/flanksource/commons-db": true}
	for _, dir := range strings.Fields(options.Modules) {
		selected[path.Join("github.com/flanksource/commons-db", dir)] = true
	}
	for _, module := range modules {
		if options.Modules != "" && !selected[module.module] {
			continue
		}
		original, err := os.ReadFile(module.file)
		if err != nil {
			return fmt.Errorf("read %s: %w", module.file, err)
		}
		var dependencies []string
		for _, dependency := range module.dependencies {
			if options.Modules == "" || selected[dependency] {
				dependencies = append(dependencies, dependency)
			}
		}
		content, err := rewriteModuleRequirements(original, options.Version, module.module, dependencies)
		if err != nil {
			return fmt.Errorf("prepare %s: %w", module.file, err)
		}
		if options.Check {
			if !bytes.Equal(original, content) {
				return fmt.Errorf("requirements in %s are not aligned with release %s", module.file, options.Version)
			}
			continue
		}
		info, err := os.Stat(module.file)
		if err != nil {
			return fmt.Errorf("stat %s: %w", module.file, err)
		}
		updates = append(updates, update{module.file, content, info.Mode().Perm()})
	}
	for _, update := range updates {
		if err := os.WriteFile(update.path, update.content, update.mode); err != nil {
			return fmt.Errorf("write %s: %w", update.path, err)
		}
	}
	return nil
}

func main() {
	check := flag.Bool("check", false, "verify sibling requirements without modifying files")
	dirs := flag.String("modules", "", "space-separated module directories to release (default all)")
	flag.Parse()
	if flag.NArg() != 1 {
		fmt.Fprintln(os.Stderr, "usage: release-modules [--check] [--modules dirs] vX.Y.Z")
		os.Exit(2)
	}
	if err := prepareRelease(releaseOptions{Version: flag.Arg(0), Check: *check, Modules: *dirs}); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
