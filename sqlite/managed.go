//go:build darwin || linux

package sqlite

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"net"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/flanksource/commons-db/localowner"
	"github.com/gofrs/flock"
	"golang.org/x/sync/semaphore"
)

// Handler runs on the serialized writer. It owns transaction boundaries and
// must persist its idempotency key in the same transaction as the mutation.
type Handler func(context.Context, *sql.DB, []byte) ([]byte, error)

type ManagedOptions struct {
	Path, Version, SpoolDir  string
	RuntimeDir               string
	MaxBytes, SpoolThreshold int64
	Handlers                 map[string]Handler
	Init                     func(context.Context, *sql.DB) error
}

type Managed struct {
	opts      ManagedOptions
	socket    string
	lockPath  string
	protocol  string
	db        *DB
	lock      *flock.Flock
	listener  *net.UnixListener
	budget    *semaphore.Weighted
	slots     chan struct{}
	election  *semaphore.Weighted
	stopping  chan struct{}
	stateMu   sync.Mutex
	serveErr  error
	calls     sync.WaitGroup
	active    sync.WaitGroup
	closeOnce sync.Once
	closeErr  error
}

// OpenManaged elects one local writer, or verifies the active owner's protocol
// before opening a query-only pool. Only the lock holder may initialize SQLite.
func OpenManaged(ctx context.Context, opts ManagedOptions) (*Managed, error) {
	if opts.Path == "" || opts.Version == "" || len(opts.Handlers) == 0 || opts.MaxBytes < 0 || opts.SpoolThreshold < 0 {
		return nil, errors.New("sqlite: invalid managed options")
	}
	opts.Handlers = maps.Clone(opts.Handlers)
	for name, h := range opts.Handlers {
		if name == "" || !utf8.ValidString(name) || h == nil {
			return nil, fmt.Errorf("sqlite: invalid handler %q", name)
		}
	}
	if opts.MaxBytes == 0 {
		opts.MaxBytes = 256 << 20
	}
	if opts.SpoolThreshold == 0 {
		opts.SpoolThreshold = 4 << 20
	}
	path, err := filepath.Abs(opts.Path)
	if err != nil {
		return nil, err
	}
	dir := filepath.Dir(path)
	if err = os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	if dir, err = filepath.EvalSymlinks(dir); err != nil {
		return nil, err
	}
	if err = localowner.RefuseNetworkFilesystem(dir); err != nil {
		return nil, err
	}
	opts.Path = filepath.Join(dir, filepath.Base(path))
	if info, e := os.Lstat(opts.Path); e == nil {
		if !info.Mode().IsRegular() || info.Sys().(*syscall.Stat_t).Nlink != 1 {
			return nil, fmt.Errorf("sqlite: expected ordinary file %s", opts.Path)
		}
	} else if !errors.Is(e, os.ErrNotExist) {
		return nil, e
	}
	runtimeDir, err := managedRuntimeDir(opts.RuntimeDir)
	if err != nil {
		return nil, err
	}
	lockPath := opts.Path + ".owner.lock"
	identity, err := managedLockIdentity(lockPath)
	if err != nil {
		return nil, err
	}
	key := fmt.Sprintf("%x", sha256.Sum256([]byte(identity)))[:32]
	var spoolIdentity string
	if opts.SpoolDir != "" {
		if !filepath.IsAbs(opts.SpoolDir) {
			return nil, errors.New("sqlite: absolute tmpfs spool directory required")
		}
		opts.SpoolDir = filepath.Join(opts.SpoolDir, "sqlite-"+key)
		if err = prepareSpool(opts.SpoolDir); err != nil {
			return nil, err
		}
		info, err := os.Stat(opts.SpoolDir)
		if err != nil {
			return nil, err
		}
		spoolIdentity = fileIdentity(info)
	}
	protocol := fmt.Sprintf("sqlite-1:%s:%x", opts.Version, sha256.Sum256([]byte(identity+"\x00"+spoolIdentity)))
	m := &Managed{
		opts: opts, socket: filepath.Join(runtimeDir, key+".sock"), lockPath: lockPath, protocol: protocol,
		budget: semaphore.NewWeighted(opts.MaxBytes), slots: make(chan struct{}, 16),
		election: semaphore.NewWeighted(1), stopping: make(chan struct{}),
	}
	if err = m.open(ctx); err != nil {
		return nil, errors.Join(err, m.Close())
	}
	return m, nil
}

func privateDir(path string) error {
	if err := os.Mkdir(path, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode().Perm() != 0700 || int(info.Sys().(*syscall.Stat_t).Uid) != os.Geteuid() {
		return fmt.Errorf("sqlite: %s must be a private owned directory", path)
	}
	return nil
}

func (m *Managed) open(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		owner, err := m.elect(ctx)
		if err != nil || owner {
			return err
		}
		conn, err := m.dial(ctx)
		if err == nil {
			_, err = m.exchange(ctx, conn, "", nil)
			if err == nil {
				m.db, err = Open(Options{Path: m.opts.Path, ReadOnly: true})
				return err
			}
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if !retryStartup(err) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(25 * time.Millisecond):
		}
	}
}

func (m *Managed) elect(ctx context.Context) (owner bool, err error) {
	if err := m.election.Acquire(ctx, 1); err != nil {
		return false, err
	}
	defer m.election.Release(1)
	if err := m.serviceError(); err != nil {
		return false, err
	}
	if m.listener != nil {
		return true, nil
	}
	lock, held, err := localowner.TryLock(m.lockPath)
	if err != nil || !held {
		return false, err
	}
	database := m.db
	newDB := database == nil
	defer func() {
		if !owner {
			err = errors.Join(err, lock.Close())
		}
	}()
	if newDB {
		database, err = Open(Options{Path: m.opts.Path})
	} else {
		err = database.enableWrites(ctx)
	}
	if err != nil {
		return false, err
	}
	defer func() {
		if !owner {
			if newDB {
				err = errors.Join(err, database.Close())
			} else {
				err = errors.Join(err, database.disableWrites())
			}
		}
	}()
	if m.opts.Init != nil {
		if err = database.write(ctx, func(db *sql.DB) error { return m.opts.Init(ctx, db) }); err != nil {
			return false, err
		}
	}
	if m.opts.SpoolDir != "" {
		if err = clearSpool(m.opts.SpoolDir); err != nil {
			return false, err
		}
	}
	listener, err := localowner.Listen(m.socket)
	if err != nil {
		return false, err
	}
	listener.SetUnlinkOnClose(true)
	m.stateMu.Lock()
	defer m.stateMu.Unlock()
	if err := m.serviceErrorLocked(); err != nil {
		return false, errors.Join(err, listener.Close())
	}
	if newDB {
		m.db = database
	}
	m.lock, m.listener = lock, listener
	m.active.Go(func() { m.accept(listener.AcceptUnix) })
	return true, nil
}

func (m *Managed) Reader() *sql.DB { return m.db.Reader() }

// Call never automatically retries a submitted operation. A transport failure
// after sending a request requires checking the operation's persistent status.
func (m *Managed) Call(ctx context.Context, op string, data []byte) ([]byte, error) {
	m.stateMu.Lock()
	if err := m.serviceErrorLocked(); err != nil {
		m.stateMu.Unlock()
		return nil, err
	}
	m.calls.Add(1)
	m.stateMu.Unlock()
	defer m.calls.Done()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if m.opts.Handlers[op] == nil {
		return nil, fmt.Errorf("sqlite: unknown operation %q", op)
	}
	if int64(len(data)) > m.opts.MaxBytes {
		return nil, errors.New("sqlite: request exceeds byte limit")
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	owner, err := m.elect(ctx)
	if err != nil {
		return nil, err
	}
	if owner {
		select {
		case m.slots <- struct{}{}:
			defer func() { <-m.slots }()
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		n := int64(len(data))
		if err = m.budget.Acquire(ctx, n); err != nil {
			return nil, err
		}
		defer m.budget.Release(n)
		return m.run(ctx, op, data)
	}
	conn, err := m.dial(ctx)
	if err != nil {
		return nil, err
	}
	return m.exchange(ctx, conn, op, data)
}

func (m *Managed) run(ctx context.Context, op string, data []byte) (out []byte, err error) {
	err = m.db.write(ctx, func(db *sql.DB) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		var e error
		out, e = m.opts.Handlers[op](ctx, db, data)
		return e
	})
	return out, err
}

func (m *Managed) Close() error {
	m.closeOnce.Do(func() {
		m.stateMu.Lock()
		close(m.stopping)
		m.closeErr = m.serveErr
		listener := m.listener
		m.stateMu.Unlock()
		if listener != nil {
			if err := listener.Close(); !errors.Is(err, net.ErrClosed) {
				m.closeErr = errors.Join(m.closeErr, err)
			}
		}
		m.calls.Wait()
		m.active.Wait()
		if m.db != nil {
			m.closeErr = errors.Join(m.closeErr, m.db.Close())
		}
		if m.lock != nil {
			m.closeErr = errors.Join(m.closeErr, m.lock.Close())
		}
	})
	return m.closeErr
}

func (m *Managed) serviceError() error {
	m.stateMu.Lock()
	defer m.stateMu.Unlock()
	return m.serviceErrorLocked()
}

func (m *Managed) serviceErrorLocked() error {
	if m.serveErr != nil {
		return m.serveErr
	}
	select {
	case <-m.stopping:
		return ErrClosed
	default:
		return nil
	}
}
