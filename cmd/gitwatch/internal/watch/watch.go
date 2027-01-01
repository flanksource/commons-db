// Package watch is the server of gitwatch: it takes an organization's webhooks,
// keeps them in a local log and shows what they say as it happens. It only reads,
// and never asks GitHub for anything.
package watch

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/flanksource/commons/logger"

	"github.com/flanksource/commons-db/git/githubevents"
	"github.com/flanksource/commons-db/recordstore/owner"
	sqlitedb "github.com/flanksource/commons-db/sqlite"
)

const (
	// settle is how long to gather changes before adding up the overview.
	settle = 250 * time.Millisecond
	// refresh is how often to add it up when nothing changes, as it depends on
	// the time.
	refresh = 30 * time.Second
)

// Options configure Open.
type Options struct {
	// Dir keeps the log, the caches and the webhook's secret. One process uses it.
	Dir string
	Now func() time.Time
}

// Watch is an organization's events, kept in a directory.
type Watch struct {
	options   Options
	secret    string
	started   time.Time
	store     *store
	database  *sqlitedb.DB
	caches    *githubevents.Caches
	projector *githubevents.Projector
	board     *board
	changed   chan struct{}
	release   func() error
}

// Open opens what an earlier run left in the directory, or an empty one.
func Open(ctx context.Context, options Options) (_ *Watch, err error) {
	if options.Dir == "" {
		return nil, errors.New("gitwatch: a directory is required")
	}
	if options.Now == nil {
		options.Now = time.Now
	}
	if err := os.MkdirAll(options.Dir, 0o700); err != nil {
		return nil, err
	}
	w := &Watch{options: options, started: options.Now(), board: newBoard(options.Now), changed: make(chan struct{}, 1)}
	defer func() {
		if err != nil {
			err = errors.Join(err, w.Close())
		}
	}()
	if w.release, err = owner.Exclusive(filepath.Join(options.Dir, "gitwatch"), "gitwatch"); err != nil {
		return nil, err
	}
	if w.secret, err = readSecret(filepath.Join(options.Dir, "secret")); err != nil {
		return nil, err
	}
	if w.store, err = openStore(filepath.Join(options.Dir, "events.sqlite")); err != nil {
		return nil, err
	}
	if w.database, err = sqlitedb.Open(sqlitedb.Options{Path: filepath.Join(options.Dir, "caches.sqlite")}); err != nil {
		return nil, err
	}
	w.caches, err = githubevents.OpenCaches(ctx, githubevents.CacheOptions{Database: w.database, OnError: func(err error) { logger.Errorf("gitwatch caches: %v", err) }})
	if err != nil {
		return nil, err
	}
	w.projector, err = githubevents.NewProjector(githubevents.ProjectorOptions{Feed: w.store, Caches: w.caches, Applied: w.applied, Discover: time.Second, Now: options.Now})
	if err != nil {
		return nil, err
	}
	// What an earlier run knew is shown until the log is read.
	return w, w.summarize(ctx)
}

// readSecret is the webhook's secret, made when there is none yet.
func readSecret(path string) (string, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		secret := strings.ToLower(rand.Text())
		return secret, os.WriteFile(path, []byte(secret), 0o600)
	}
	if err != nil {
		return "", err
	}
	secret := strings.TrimSpace(string(data))
	if secret == "" {
		return "", fmt.Errorf("the webhook secret in %s is empty: delete the file to get a new one", path)
	}
	return secret, nil
}

// Close closes what is open, after Run returned.
func (w *Watch) Close() error {
	var errs []error
	if w.caches != nil {
		errs = append(errs, w.caches.Close(context.Background()))
	}
	if w.database != nil {
		errs = append(errs, w.database.Close())
	}
	if w.store != nil {
		errs = append(errs, w.store.backend.Close())
	}
	if w.release != nil {
		errs = append(errs, w.release())
	}
	return errors.Join(errs...)
}

// Run follows the log until ctx ends.
func (w *Watch) Run(ctx context.Context) {
	done := make(chan struct{})
	go func() { defer close(done); w.projector.Run(ctx) }()
	defer func() { <-done }()
	ticker := time.NewTicker(refresh)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		case <-w.changed:
			select {
			case <-ctx.Done():
				return
			case <-time.After(settle):
			}
		}
		if err := w.summarize(ctx); err != nil && ctx.Err() == nil {
			logger.Errorf("gitwatch: add up what is going on: %v", err)
		}
	}
}

func (w *Watch) applied(stream string, events []githubevents.Applied, current bool) {
	w.board.apply(stream, events, current)
	if !current {
		return
	}
	select {
	case w.changed <- struct{}{}:
	default:
	}
}

func (w *Watch) summarize(ctx context.Context) error {
	overview, err := readOverview(ctx, w.caches, w.options.Now())
	if err != nil {
		return err
	}
	streams, err := w.store.Streams(ctx)
	if err != nil {
		return err
	}
	for _, stream := range streams {
		overview.CatchingUp = overview.CatchingUp || !w.projector.Live(stream)
	}
	w.board.setOverview(overview)
	return nil
}
