// Package sqlite opens a file-backed SQLite database with a serialized writer,
// a query-only read pool, and optional buffered asynchronous writes.
package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/flanksource/commons-db/db/sqlitetable"
	"github.com/flanksource/commons-db/query"
	"golang.org/x/sync/semaphore"
	_ "modernc.org/sqlite"
)

const (
	asyncWriteBufferInterval = 100 * time.Millisecond
	asyncWriteQueueCapacity  = 256
	// A writer takes every permit, while each read lease takes one.
	mutationPermits = math.MaxInt64

	// readCacheSizeKiB is the per-connection page cache of a read connection.
	// A pool holds up to 10 connections and callers keep ~20 stores open, so the
	// lazily allocated worst case is 10 x 20 x 16 MiB = 3.2 GiB; typical use
	// touches a few connections per store.
	readCacheSizeKiB = 16 * 1024
	// readMmapSizeBytes maps database files up to 1 GiB into read connections,
	// served from the shared OS page cache rather than per-connection memory.
	readMmapSizeBytes = 1 << 30
)

var (
	// ErrClosed is returned when a write is submitted after Close starts.
	ErrClosed = errors.New("sqlite database is closed")
	// ErrWriteQueueFull is returned when the asynchronous write queue is full.
	ErrWriteQueueFull = errors.New("sqlite asynchronous write queue is full")
	// ErrWriteErrorHandlerRequired is returned when an asynchronous write has no error handler.
	ErrWriteErrorHandlerRequired = errors.New("sqlite asynchronous writes require OnWriteError")
	// ErrReadOnly is returned when a write is submitted to a database opened
	// read-only whose writes were not enabled.
	ErrReadOnly = errors.New("sqlite database is read-only")
)

// Options configure a file-backed SQLite database.
type Options struct {
	// Path is the SQLite database file.
	Path string

	// OnWriteError receives failures from accepted asynchronous mutations.
	// It is called after the write lock is released.
	OnWriteError func(error)

	// ReadOnly opens only the read pool over an existing file, for a process
	// that reads a database another process writes. Every write fails with
	// ErrReadOnly until EnableWrites.
	ReadOnly bool
}

// Mutation changes a SQLite database through its serialized writer.
type Mutation func(*sql.DB) error

type queuedMutation struct {
	name string
	run  Mutation
}

// DB owns separate SQLite read and write pools over one file.
type DB struct {
	writer *sql.DB
	reader *sql.DB
	path   string

	mutations *semaphore.Weighted
	queue     chan queuedMutation
	stop      chan struct{}
	done      chan struct{}

	stateMu  sync.Mutex
	closing  bool
	readOnly bool

	watching sync.WaitGroup
	monitor  *versionMonitor

	onWriteError func(error)
	closeOnce    sync.Once
	closeErr     error
}

// Open opens or creates options.Path and starts its asynchronous writer.
func Open(options Options) (*DB, error) {
	if strings.TrimSpace(options.Path) == "" {
		return nil, fmt.Errorf("sqlite: database path is required")
	}
	path, err := filepath.Abs(options.Path)
	if err != nil {
		return nil, fmt.Errorf("sqlite: resolve %s: %w", options.Path, err)
	}
	var writer *sql.DB
	if options.ReadOnly {
		if _, err := os.Stat(path); err != nil {
			return nil, fmt.Errorf("sqlite: open %s read-only: %w", path, err)
		}
	} else if writer, err = openWriter(context.Background(), path); err != nil {
		return nil, err
	}
	reader, err := openReader(path)
	if err != nil {
		return nil, errors.Join(err, closeWriter(writer))
	}
	database := &DB{
		writer: writer, reader: reader, path: path, onWriteError: options.OnWriteError, readOnly: options.ReadOnly,
		mutations: semaphore.NewWeighted(mutationPermits),
		queue:     make(chan queuedMutation, asyncWriteQueueCapacity), stop: make(chan struct{}), done: make(chan struct{}),
	}
	go database.writeLoop()
	return database, nil
}

func openWriter(ctx context.Context, path string) (*sql.DB, error) {
	writer, err := sql.Open("sqlite", FileURI(path)+"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_txlock=immediate")
	if err != nil {
		return nil, fmt.Errorf("sqlite: open writer %s: %w", path, err)
	}
	writer.SetMaxOpenConns(1)
	writer.SetMaxIdleConns(1)
	if err := writer.PingContext(ctx); err != nil {
		return nil, errors.Join(fmt.Errorf("sqlite: open writer %s: %w", path, err), writer.Close())
	}
	return writer, nil
}

func openReader(path string) (*sql.DB, error) {
	reader, err := sql.Open("sqlite", ReadOnlyDSN(path))
	if err != nil {
		return nil, fmt.Errorf("sqlite: open read pool %s: %w", path, err)
	}
	reader.SetMaxOpenConns(10)
	reader.SetMaxIdleConns(5)
	if err := reader.PingContext(context.Background()); err != nil {
		return nil, errors.Join(fmt.Errorf("sqlite: open read pool %s: %w", path, err), reader.Close())
	}
	return reader, nil
}

// closeWriter closes writer, which a read-only database does not have.
func closeWriter(writer *sql.DB) error {
	if writer == nil {
		return nil
	}
	return writer.Close()
}

// EnableWrites opens the writer of a database opened read-only, for a process
// that has become the one writing it. It does nothing once writes are enabled.
func (d *DB) EnableWrites() error {
	return d.enableWrites(context.Background())
}

func (d *DB) enableWrites(ctx context.Context) error {
	if err := d.mutations.Acquire(ctx, mutationPermits); err != nil {
		return err
	}
	defer d.mutations.Release(mutationPermits)
	if d.isClosing() {
		return ErrClosed
	}
	if d.writer != nil {
		return nil
	}
	writer, err := openWriter(ctx, d.path)
	if err != nil {
		return err
	}
	d.writer = writer
	d.stateMu.Lock()
	d.readOnly = false
	d.stateMu.Unlock()
	return nil
}

func (d *DB) disableWrites() error {
	_ = d.mutations.Acquire(context.Background(), mutationPermits)
	defer d.mutations.Release(mutationPermits)
	d.stateMu.Lock()
	defer d.stateMu.Unlock()
	d.readOnly = true
	err := closeWriter(d.writer)
	d.writer = nil
	return err
}

// Reader returns the query-only read pool. Callers that require several
// statements to observe one stable mutation boundary must hold Lease as well.
func (d *DB) Reader() *sql.DB { return d.reader }

// Write waits for exclusive access and runs mutation immediately.
func (d *DB) Write(mutation Mutation) error {
	return d.write(context.Background(), mutation)
}

func (d *DB) write(ctx context.Context, mutation Mutation) error {
	if mutation == nil {
		return fmt.Errorf("sqlite: write mutation is required")
	}
	if err := d.mutations.Acquire(ctx, mutationPermits); err != nil {
		return err
	}
	defer d.mutations.Release(mutationPermits)
	if d.isClosing() {
		return ErrClosed
	}
	if d.writer == nil {
		return ErrReadOnly
	}
	return mutation(d.writer)
}

// WriteAsync queues mutation for an asynchronous batch buffered for 100
// milliseconds. It returns ErrWriteQueueFull rather than blocking.
func (d *DB) WriteAsync(mutation Mutation) error {
	return d.enqueue("write mutation", mutation)
}

// ExecAsync queues a parameterized SQL statement for asynchronous execution.
func (d *DB) ExecAsync(statement string, args ...any) error {
	if strings.TrimSpace(statement) == "" {
		return fmt.Errorf("sqlite: asynchronous SQL statement is required")
	}
	values := slices.Clone(args)
	return d.enqueue("execute statement", func(writer *sql.DB) error {
		_, err := writer.Exec(statement, values...)
		return err
	})
}

// InsertAsync queues one map-shaped row for insertion into table.
func (d *DB) InsertAsync(table string, values map[string]any) error {
	if strings.TrimSpace(table) == "" {
		return fmt.Errorf("sqlite: asynchronous insert table is required")
	}
	if len(values) == 0 {
		return fmt.Errorf("sqlite: asynchronous insert into %q requires values", table)
	}
	keys := slices.Sorted(maps.Keys(values))
	columns := make([]string, len(keys))
	markers := make([]string, len(keys))
	args := make([]any, len(keys))
	for index, key := range keys {
		columns[index] = sqlitetable.QuoteIdentifier(key)
		markers[index] = "?"
		args[index] = values[key]
	}
	statement := fmt.Sprintf("INSERT INTO %s (%s) VALUES (%s)",
		sqlitetable.QuoteIdentifier(table), strings.Join(columns, ", "), strings.Join(markers, ", "))
	return d.enqueue(fmt.Sprintf("insert into %q", table), func(writer *sql.DB) error {
		_, err := writer.Exec(statement, args...)
		return err
	})
}

// InsertTableAsync queues typed rows for insertion through sqlitetable.Table.
func (d *DB) InsertTableAsync(table sqlitetable.Table, rows []query.Row) error {
	if strings.TrimSpace(table.Name) == "" {
		return fmt.Errorf("sqlite: asynchronous typed insert table is required")
	}
	if len(rows) == 0 {
		return fmt.Errorf("sqlite: asynchronous typed insert into %q requires rows", table.Name)
	}
	table.Columns = slices.Clone(table.Columns)
	table.PrimaryKey = slices.Clone(table.PrimaryKey)
	table.Unique = slices.Clone(table.Unique)
	copied := make([]query.Row, len(rows))
	for index, row := range rows {
		copied[index] = maps.Clone(row)
	}
	return d.enqueue(fmt.Sprintf("insert typed rows into %q", table.Name), func(writer *sql.DB) error {
		return table.Insert(context.Background(), writer, copied)
	})
}

func (d *DB) enqueue(name string, mutation Mutation) error {
	if mutation == nil {
		return fmt.Errorf("sqlite: asynchronous write mutation is required")
	}
	d.stateMu.Lock()
	defer d.stateMu.Unlock()
	if d.closing {
		return ErrClosed
	}
	if d.readOnly {
		return ErrReadOnly
	}
	if d.onWriteError == nil {
		return ErrWriteErrorHandlerRequired
	}
	select {
	case d.queue <- queuedMutation{name: name, run: mutation}:
		return nil
	default:
		return ErrWriteQueueFull
	}
}

func (d *DB) writeLoop() {
	defer close(d.done)
	for {
		select {
		case first := <-d.queue:
			batch, stopping := d.bufferBatch(first)
			d.runBatch(batch)
			if stopping {
				return
			}
		case <-d.stop:
			d.runBatch(d.drainQueue(nil))
			return
		}
	}
}

func (d *DB) bufferBatch(first queuedMutation) ([]queuedMutation, bool) {
	batch := []queuedMutation{first}
	timer := time.NewTimer(asyncWriteBufferInterval)
	defer timer.Stop()
	for {
		select {
		case mutation := <-d.queue:
			batch = append(batch, mutation)
		case <-timer.C:
			return d.drainQueue(batch), false
		case <-d.stop:
			return d.drainQueue(batch), true
		}
	}
}

func (d *DB) drainQueue(batch []queuedMutation) []queuedMutation {
	for {
		select {
		case mutation := <-d.queue:
			batch = append(batch, mutation)
		default:
			return batch
		}
	}
}

func (d *DB) runBatch(batch []queuedMutation) {
	if len(batch) == 0 {
		return
	}
	_ = d.mutations.Acquire(context.Background(), mutationPermits)
	var failures []error
	for _, mutation := range batch {
		if err := mutation.run(d.writer); err != nil {
			failures = append(failures, fmt.Errorf("sqlite asynchronous %s: %w", mutation.name, err))
		}
	}
	d.mutations.Release(mutationPermits)
	for _, err := range failures {
		d.onWriteError(err)
	}
}

func (d *DB) isClosing() bool {
	d.stateMu.Lock()
	defer d.stateMu.Unlock()
	return d.closing
}

// Lease prevents mutations until the returned release function is called.
func (d *DB) Lease() func() {
	_ = d.mutations.Acquire(context.Background(), 1)
	var once sync.Once
	return func() { once.Do(func() { d.mutations.Release(1) }) }
}

// Path returns the absolute database file path.
func (d *DB) Path() string { return d.path }

// ReadDSN returns a query-only SQLite DSN for the database file.
func (d *DB) ReadDSN() string { return ReadOnlyDSN(d.path) }

// ReadOnlyDSN is a query-only DSN for the SQLite file at path, for a reader
// that must never write it, such as one partition of a merged read.
func ReadOnlyDSN(path string) string {
	return fmt.Sprintf("%s?mode=ro&_pragma=query_only(1)&_pragma=busy_timeout(5000)&_pragma=cache_size(-%d)&_pragma=mmap_size(%d)",
		FileURI(path), readCacheSizeKiB, readMmapSizeBytes)
}

// FileURI is the SQLite file: URI for path. A relative path stays relative to
// the working directory (file:dir/x.sqlite), since file://dir/... would make
// its first segment the URI authority.
func FileURI(path string) string {
	slashed := filepath.ToSlash(path)
	escaped := (&url.URL{Path: slashed}).EscapedPath()
	switch {
	case strings.HasPrefix(slashed, "/"):
		return "file://" + escaped
	case filepath.IsAbs(path):
		return "file:///" + escaped
	default:
		return "file:" + escaped
	}
}

// Close drains accepted asynchronous writes and closes both pools.
func (d *DB) Close() error {
	d.closeOnce.Do(func() {
		d.stateMu.Lock()
		d.closing = true
		close(d.stop)
		if d.monitor != nil {
			d.monitor.cancel()
		}
		d.stateMu.Unlock()
		<-d.done
		d.watching.Wait()
		_ = d.mutations.Acquire(context.Background(), mutationPermits)
		defer d.mutations.Release(mutationPermits)
		d.closeErr = errors.Join(d.reader.Close(), closeWriter(d.writer))
	})
	return d.closeErr
}
