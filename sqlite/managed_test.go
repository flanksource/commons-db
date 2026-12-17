//go:build darwin || linux

package sqlite

import (
	"context"
	"database/sql"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func testManaged(path string) ManagedOptions {
	return ManagedOptions{Path: path, Version: "one", MaxBytes: 64,
		Init: func(ctx context.Context, db *sql.DB) error {
			_, err := db.ExecContext(ctx, "CREATE TABLE IF NOT EXISTS entries(value TEXT)")
			return err
		},
		Handlers: map[string]Handler{"append": func(ctx context.Context, db *sql.DB, b []byte) ([]byte, error) {
			_, err := db.ExecContext(ctx, "INSERT INTO entries VALUES (?)", string(b))
			return b, err
		}}}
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
	if _, err = m.Call(t.Context(), "append", []byte("child")); err != nil {
		t.Fatal(err)
	}
	if err = m.Close(); err != nil {
		t.Fatal(err)
	}
}

var _ = Describe("managed SQLite", func() {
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
		Expect(reader.Call(ctx, "append", []byte("reader"))).To(Equal([]byte("reader")))
		Expect(owner.Close()).To(Succeed())
		Expect(reader.Call(ctx, "append", []byte("promoted"))).To(Equal([]byte("promoted")))
		var values string
		Expect(reader.Reader().QueryRow("SELECT group_concat(value) FROM entries").Scan(&values)).To(Succeed())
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
