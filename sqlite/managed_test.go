//go:build darwin || linux

package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

type appendRequest struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

func appendEntry(ctx context.Context, db *sql.DB, payload []byte) ([]byte, error) {
	var req appendRequest
	if err := json.Unmarshal(payload, &req); err != nil {
		return nil, err
	}
	if req.Key == "" {
		return nil, errors.New("append requires a request key")
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	// Each row stores both the append and its replayable result.
	if _, err := tx.ExecContext(ctx, "INSERT INTO entries VALUES (?, ?) ON CONFLICT(request_key) DO NOTHING", req.Key, req.Value); err != nil {
		return nil, err
	}
	var result string
	if err := tx.QueryRowContext(ctx, "SELECT value FROM entries WHERE request_key = ?", req.Key).Scan(&result); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return []byte(result), nil
}

func appendPayload(key, value string) []byte {
	payload, err := json.Marshal(appendRequest{Key: key, Value: value})
	Expect(err).NotTo(HaveOccurred())
	return payload
}

func testManaged(path string) ManagedOptions {
	return ManagedOptions{Path: path, Version: "one", MaxBytes: 64,
		Init: func(ctx context.Context, db *sql.DB) error {
			_, err := db.ExecContext(ctx, "CREATE TABLE IF NOT EXISTS entries(request_key TEXT NOT NULL UNIQUE, value TEXT NOT NULL)")
			return err
		},
		Handlers: map[string]Handler{"append": appendEntry}}
}

func TestManagedChild(t *testing.T) {
	path := os.Getenv("SQLITE_MANAGED_CHILD")
	if path == "" {
		return
	}
	m, err := OpenManaged(t.Context(), testManaged(path))
	if err != nil {
		t.Fatal(err)
	}
	payload, err := json.Marshal(appendRequest{Key: "1", Value: "child"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = m.Call(t.Context(), "append", payload); err != nil {
		t.Fatal(err)
	}
	if err = m.Close(); err != nil {
		t.Fatal(err)
	}
}

var _ = Describe("managed SQLite", func() {
	It("rejects an overlong runtime path before creating the lock or running Init", func(ctx SpecContext) {
		opts := testManaged(filepath.Join(GinkgoT().TempDir(), "db"))
		opts.RuntimeDir = "/" + strings.Repeat("x", 108)
		_, err := OpenManaged(ctx, opts)
		Expect(err).To(MatchError(ContainSubstring("RuntimeDir")))
		for _, path := range []string{opts.Path, opts.Path + ".owner.lock"} {
			_, err = os.Stat(path)
			Expect(err).To(MatchError(os.ErrNotExist))
		}
	})
	It("uses the lock identity for case aliases and keeps case-sensitive files independent", func(ctx SpecContext) {
		dir := GinkgoT().TempDir()
		opts := testManaged(filepath.Join(dir, "db"))
		owner, err := OpenManaged(ctx, opts)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(owner.Close)
		opts.Path = filepath.Join(dir, "DB")
		_, statErr := os.Stat(opts.Path)
		client, err := OpenManaged(ctx, opts)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(client.Close)
		if errors.Is(statErr, os.ErrNotExist) {
			Expect(client.socket).NotTo(Equal(owner.socket))
			Expect(client.lock).NotTo(BeNil())
		} else {
			Expect(statErr).NotTo(HaveOccurred())
			Expect(client.socket).To(Equal(owner.socket))
			Expect(client.lock).To(BeNil())
		}
	})
	It("releases ownership after failed promotion and preserves the reader", func(ctx SpecContext) {
		opts := testManaged(filepath.Join(GinkgoT().TempDir(), "db"))
		owner, err := OpenManaged(ctx, opts)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(owner.Close)
		broken := opts
		initErr := errors.New("migration failed")
		broken.Init = func(context.Context, *sql.DB) error { return initErr }
		client, err := OpenManaged(ctx, broken)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(client.Close)
		Expect(owner.Close()).To(Succeed())
		_, err = client.Call(ctx, "append", appendPayload("1", "failed"))
		Expect(err).To(MatchError(initErr))
		Expect(client.Reader().PingContext(ctx)).To(Succeed())
		Expect(client.db.Write(func(*sql.DB) error { return nil })).To(MatchError(ErrReadOnly))
		replacement, err := OpenManaged(ctx, opts)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(replacement.Close)
		Expect(client.Call(ctx, "append", appendPayload("1", "recovered"))).To(Equal([]byte("recovered")))
	})
	It("releases writer admission on cancellation while an active handler is blocked", func(ctx SpecContext) {
		opts := testManaged(filepath.Join(GinkgoT().TempDir(), "db"))
		started, release := make(chan struct{}), make(chan struct{})
		opts.Handlers["hold"] = func(context.Context, *sql.DB, []byte) ([]byte, error) {
			close(started)
			<-release
			return nil, nil
		}
		owner, err := OpenManaged(ctx, opts)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(owner.Close)
		defer close(release)
		go func() { _, _ = owner.Call(ctx, "hold", nil) }()
		Eventually(started).Should(BeClosed())
		waitCtx, cancel := context.WithTimeout(ctx, 30*time.Millisecond)
		defer cancel()
		payload := appendPayload("1", "queued")
		done := make(chan error, 1)
		go func() {
			_, err := owner.Call(waitCtx, "append", payload)
			done <- err
		}()
		Eventually(done).Should(Receive(MatchError(context.DeadlineExceeded)))

		Expect(owner.election.Acquire(ctx, 1)).To(Succeed())
		defer owner.election.Release(1)
		electionCtx, cancelElection := context.WithTimeout(ctx, 30*time.Millisecond)
		defer cancelElection()
		go func() {
			_, err := owner.Call(electionCtx, "append", payload)
			done <- err
		}()
		Eventually(done).Should(Receive(MatchError(context.DeadlineExceeded)))

		go func() { _ = owner.Close() }()
		Eventually(owner.stopping).Should(BeClosed())
		go func() {
			_, err := owner.Call(ctx, "append", payload)
			done <- err
		}()
		Eventually(done).Should(Receive(MatchError(ErrClosed)))
	})
	It("retries startup after the owner drops a handshake at capacity", func(ctx SpecContext) {
		opts := testManaged(filepath.Join(GinkgoT().TempDir(), "db"))
		owner, err := OpenManaged(ctx, opts)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(owner.Close)
		for range cap(owner.slots) {
			owner.slots <- struct{}{}
		}
		opened := make(chan error, 1)
		go func() {
			client, err := OpenManaged(ctx, opts)
			if err == nil {
				err = client.Close()
			}
			opened <- err
		}()
		Consistently(opened, 75*time.Millisecond).ShouldNot(Receive())
		<-owner.slots
		Eventually(opened).Should(Receive(BeNil()))
	})
	It("rejects remote admission immediately when the request budget is occupied", func(ctx SpecContext) {
		opts := testManaged(filepath.Join(GinkgoT().TempDir(), "db"))
		owner, err := OpenManaged(ctx, opts)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(owner.Close)
		client, err := OpenManaged(ctx, opts)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(client.Close)
		Expect(owner.budget.TryAcquire(opts.MaxBytes)).To(BeTrue())
		defer owner.budget.Release(opts.MaxBytes)
		waitCtx, cancel := context.WithTimeout(ctx, time.Second)
		defer cancel()
		_, err = client.Call(waitCtx, "append", appendPayload("1", "busy"))
		Expect(err).To(MatchError(ContainSubstring("byte budget busy")))
	})
	It("retries descriptor exhaustion and records a terminal accept error", func() {
		m := &Managed{stopping: make(chan struct{})}
		attempts := 0
		m.accept(func() (*net.UnixConn, error) {
			attempts++
			if attempts == 1 {
				return nil, syscall.EMFILE
			}
			return nil, syscall.EINVAL
		})
		Expect(attempts).To(Equal(2))
		Expect(m.Close()).To(MatchError(syscall.EINVAL))
		Expect(m.serviceError()).To(MatchError(syscall.EINVAL))
	})
	It("rejects handler names that cannot round-trip through JSON", func(ctx SpecContext) {
		opts := testManaged(filepath.Join(GinkgoT().TempDir(), "db"))
		opts.Handlers["\xff"] = opts.Handlers["append"]
		opts.Handlers["\uFFFD"] = opts.Handlers["append"]
		m, err := OpenManaged(ctx, opts)
		if m != nil {
			DeferCleanup(m.Close)
		}
		Expect(err).To(MatchError(ContainSubstring("handler")))
	})
	It("returns results larger than the request budget over the socket", func(ctx SpecContext) {
		opts := testManaged(filepath.Join(GinkgoT().TempDir(), "db"))
		result := make([]byte, 2<<20)
		opts.Handlers["large"] = func(context.Context, *sql.DB, []byte) ([]byte, error) { return result, nil }
		owner, err := OpenManaged(ctx, opts)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(owner.Close)
		client, err := OpenManaged(ctx, opts)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(client.Close)
		Expect(owner.Call(ctx, "large", nil)).To(Equal(result))
		Expect(client.Call(ctx, "large", nil)).To(Equal(result))
	})
	It("rejects corrupt frames before running the registered mutation", func(ctx SpecContext) {
		m, err := OpenManaged(ctx, testManaged(filepath.Join(GinkgoT().TempDir(), "db")))
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(m.Close)
		conn, err := m.dial(ctx)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(conn.Close)
		Expect(writeFrame(conn, frame{Version: m.version(), Operation: "append", Size: 4, Deadline: time.Now().Add(time.Second)})).To(Succeed())
		_, err = readFrame(conn)
		Expect(err).NotTo(HaveOccurred())
		_, err = conn.Write([]byte("data"))
		Expect(err).NotTo(HaveOccurred())
		_, err = readFrame(conn)
		Expect(err).To(MatchError(ContainSubstring("corrupt")))
		var count int
		Expect(m.Reader().QueryRow("SELECT count(*) FROM entries").Scan(&count)).To(Succeed())
		Expect(count).To(BeZero())
	})
	It("seals one batch, rejects unsafe names and mismatched lengths, and reclaims abandoned files", func() {
		root := GinkgoT().TempDir()
		dir, err := os.MkdirTemp(root, spoolPrefix)
		Expect(err).NotTo(HaveOccurred())
		Expect(seal(root, "../bad", nil)).To(HaveOccurred())
		Expect(seal(root, filepath.Base(dir), []byte("body"))).To(Succeed())
		_, err = openSealed(filepath.Join(dir, "sealed"), 3)
		Expect(err).To(HaveOccurred())
		f, err := openSealed(filepath.Join(dir, "sealed"), 4)
		Expect(err).NotTo(HaveOccurred())
		Expect(f.Close()).To(Succeed())
		Expect(clearSpool(root)).To(Succeed())
		Expect(os.ReadDir(root)).To(BeEmpty())
	})
	It("routes another process through the elected writer and promotes a waiting reader", func(ctx SpecContext) {
		opts := testManaged(filepath.Join(GinkgoT().TempDir(), "db"))
		owner, err := OpenManaged(ctx, opts)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(owner.Close)
		reader, err := OpenManaged(ctx, opts)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(reader.Close)
		_, err = reader.Reader().Exec("DROP TABLE entries")
		Expect(err).To(HaveOccurred())
		cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestManagedChild$")
		cmd.Env = append(os.Environ(), "SQLITE_MANAGED_CHILD="+opts.Path)
		out, err := cmd.CombinedOutput()
		Expect(err).NotTo(HaveOccurred(), string(out))
		Expect(reader.Call(ctx, "append", appendPayload("2", "reader"))).To(Equal([]byte("reader")))
		Expect(owner.Close()).To(Succeed())
		Expect(reader.Call(ctx, "append", appendPayload("1", "replayed"))).To(Equal([]byte("child")))
		Expect(reader.Call(ctx, "append", appendPayload("3", "promoted"))).To(Equal([]byte("promoted")))
		var values string
		Expect(reader.Reader().QueryRow("SELECT group_concat(value) FROM (SELECT value FROM entries ORDER BY request_key)").Scan(&values)).To(Succeed())
		Expect(values).To(Equal("child,reader,promoted"))
	})
	It("rejects incompatible protocols, unknown operations and over-budget messages", func(ctx SpecContext) {
		opts := testManaged(filepath.Join(GinkgoT().TempDir(), "db"))
		owner, err := OpenManaged(ctx, opts)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(owner.Close)
		opts.Version = "two"
		_, err = OpenManaged(ctx, opts)
		Expect(err).To(MatchError(ContainSubstring("version")))
		_, err = owner.Call(ctx, "bogus", nil)
		Expect(err).To(HaveOccurred())
		_, err = owner.Call(ctx, "append", make([]byte, 65))
		Expect(err).To(HaveOccurred())
		canceled, cancel := context.WithTimeout(ctx, time.Nanosecond)
		cancel()
		_, err = owner.Call(canceled, "append", nil)
		Expect(err).To(HaveOccurred())
	})
})
