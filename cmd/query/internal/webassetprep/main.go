package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/flanksource/commons-db/cmd/query/internal/webasset"
	"github.com/flanksource/deps/pkg/webassets"
	"github.com/gofrs/flock"
)

func main() {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	pin, err := prepare(ctx)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Printf("%s,%s\n", pin.Version, pin.Integrity)
}

func prepare(ctx context.Context) (webassets.Package, error) {
	state := filepath.Join("..", "..", ".tmp", "query-asset-pins")
	if err := os.MkdirAll(state, 0o755); err != nil {
		return webassets.Package{}, err
	}
	lock := flock.New(filepath.Join(state, "build.lock"))
	defer lock.Close()
	locked, err := lock.TryLockContext(ctx, 200*time.Millisecond)
	if err != nil || !locked {
		return webassets.Package{}, fmt.Errorf("lock query UI build: %w", errors.Join(err, ctx.Err()))
	}
	command := exec.CommandContext(ctx, "node", "../../.github/scripts/query-assets.mjs", "local-key")
	command.Stderr = os.Stderr
	key, err := command.Output()
	if err != nil {
		return webassets.Package{}, fmt.Errorf("fingerprint query UI: %w", err)
	}
	fingerprint := strings.TrimSpace(string(key))
	if !regexp.MustCompile(`^[a-f0-9]{64}$`).MatchString(fingerprint) {
		return webassets.Package{}, fmt.Errorf("unexpected query asset fingerprint %q", fingerprint)
	}
	return prepareBundle(ctx, filepath.Join(state, fingerprint+".json"))
}

func prepareBundle(ctx context.Context, filename string) (webassets.Package, error) {
	opts := webassets.Options{Context: ctx, Output: os.Stderr}
	data, err := os.ReadFile(filename)
	if err == nil {
		var pin webassets.Package
		if err := json.Unmarshal(data, &pin); err != nil {
			return webassets.Package{}, fmt.Errorf("decode query asset pin %s: %w", filename, err)
		}
		if pin.Name != webasset.Package.Name || pin.Registry != webasset.Package.Registry {
			return webassets.Package{}, fmt.Errorf("unexpected query asset package in %s", filename)
		}
		bundle, err := webassets.OpenLocal(pin, opts)
		if err == nil {
			if _, err := fs.Stat(bundle.Files, "index.html"); err != nil {
				return webassets.Package{}, fmt.Errorf("cached query UI bundle %s@%s is damaged (no index.html): remove its entry from the deps-assets directory next to `pnpm store path`, then rerun: %w", pin.Name, pin.Version, err)
			}
			return pin, nil
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return webassets.Package{}, err
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return webassets.Package{}, err
	}
	for _, args := range [][]string{{"install", "--frozen-lockfile"}, {"build", "--mode", "production"}} {
		if err := pnpm(ctx, args); err != nil {
			return webassets.Package{}, err
		}
	}
	opts.Directory = filepath.Join("www", "dist")
	if _, err := os.Stat(filepath.Join(opts.Directory, "index.html")); err != nil {
		return webassets.Package{}, fmt.Errorf("query UI build: %w", err)
	}
	pin, err := webassets.Cache(webasset.Package.Name, webassets.PublishOptions{Options: opts, Registry: webasset.Package.Registry})
	if err != nil {
		return webassets.Package{}, err
	}
	return pin, writePin(filename, pin)
}

func pnpm(ctx context.Context, args []string) error {
	binary := os.Getenv("PNPM")
	if binary == "" {
		binary = "corepack"
		args = append([]string{"pnpm"}, args...)
	}
	command := exec.CommandContext(ctx, binary, args...)
	command.Dir = "www"
	command.Stdout, command.Stderr = os.Stderr, os.Stderr
	if err := command.Run(); err != nil {
		return fmt.Errorf("query UI %s %s: %w", binary, strings.Join(args, " "), err)
	}
	return nil
}

func writePin(filename string, pin webassets.Package) error {
	file, err := os.CreateTemp(filepath.Dir(filename), ".pin-")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	if err := errors.Join(json.NewEncoder(file).Encode(pin), file.Close()); err != nil {
		return err
	}
	return os.Rename(file.Name(), filename)
}
