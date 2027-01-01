// The multi-process specs: the test binary re-executed with CHUNKLOG_CHILD set
// appends to a host's shared store, or compacts, until it is done or killed.

//go:build unix

package chunklog_test

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/flanksource/commons-db/lease"
	"github.com/flanksource/commons-db/lease/objectstore"
	"github.com/flanksource/commons-db/recordstore"
	"github.com/flanksource/commons-db/recordstore/chunklog"
	"github.com/flanksource/commons-db/recordstore/owner"
	"github.com/flanksource/commons-db/recordstore/recordstoretest"
	"github.com/flanksource/commons-db/recordstore/sqlite"
)

const childStream = "events"

// childWork is what a child does: appends rows First..Last named after Name on
// the host at Host, or compacts when Host is empty.
type childWork struct {
	Bucket string
	Host   string
	Name   string
	First  int
	Last   int
}

func TestMain(m *testing.M) {
	encoded := os.Getenv("CHUNKLOG_CHILD")
	if encoded == "" {
		os.Exit(m.Run())
	}
	var work childWork
	err := json.Unmarshal([]byte(encoded), &work)
	if err == nil && work.Host == "" {
		err = childCompact(work)
	} else if err == nil {
		err = childAppend(work)
	}
	if err != nil {
		fmt.Println("error", err)
		os.Exit(1)
	}
	os.Exit(0)
}

func hostPath(host string) string { return filepath.Join(host, "records.sqlite") }

func childAppend(work childWork) error {
	ctx := context.Background()
	path := hostPath(work.Host)
	shared, err := owner.Open(ctx, owner.Options[*sqlite.Backend]{
		Path: path, Store: sqlite.VersionedPath(path), CatalogVersion: sqlite.CatalogVersion, StartWait: 30 * time.Second, Poll: 50 * time.Millisecond,
		Open: func(_ context.Context, readOnly bool, submit recordstore.Submitter) (*sqlite.Backend, error) {
			return sqlite.Open(sqlite.Options{Path: path, Schema: recordstoretest.Schema, TTL: time.Hour, SweepInterval: time.Hour, ReadOnly: readOnly, Submit: submit})
		},
	})
	if err != nil {
		return err
	}
	local, err := shared.Backend()
	if err != nil {
		return err
	}
	node, err := chunklog.LocalNode(work.Host)
	if err != nil {
		return err
	}
	store, err := chunklog.NewDirStore(work.Bucket)
	if err != nil {
		return err
	}
	writer, err := chunklog.NewWriter(chunklog.WriterOptions{
		Local: local, Ownership: shared, Schema: recordstoretest.Schema, Dir: work.Host, Store: store, Prefix: prefix, Node: node,
		AckDelay: 10 * time.Millisecond, FlushInterval: time.Second, FlushBytes: 1 << 20,
	})
	if err != nil {
		return err
	}
	for n := work.First; n <= work.Last; n++ {
		name := fmt.Sprintf("%s-%03d", work.Name, n)
		for deadline := time.Now().Add(40 * time.Second); ; {
			// Keyed, so an append whose owner was killed can be made again.
			attempt, cancel := context.WithTimeout(ctx, 3*time.Second)
			_, err := writer.Append(attempt, childStream, recordstoretest.KeyedKind, []recordstore.Row{{"name": name, "count": n}})
			cancel()
			if err == nil {
				break
			}
			if time.Now().After(deadline) {
				return fmt.Errorf("append %s: %w", name, err)
			}
		}
		fmt.Println("ack", name)
	}
	if err := writer.Close(); err != nil {
		return err
	}
	return shared.Close()
}

func childCompact(work childWork) error {
	ctx := context.Background()
	store, err := chunklog.NewDirStore(work.Bucket)
	if err != nil {
		return err
	}
	locker, err := objectstore.New(objectstore.Dir(work.Bucket), objectstore.Options{
		ExpiringOptions: lease.ExpiringOptions{Options: lease.Options{Scope: "chunklog"}, TTL: 3 * time.Second}, Prefix: prefix,
	})
	if err != nil {
		return err
	}
	compactor, err := chunklog.NewCompactor(ctx, chunklog.CompactorOptions{
		Store: store, Prefix: prefix, Node: work.Name, Tiers: []chunklog.Tier{{TargetBytes: 512}, {Window: time.Second}},
		Lease: locker, LeaseKey: "compactor", Interval: time.Hour,
	})
	if err != nil {
		return err
	}
	for {
		if _, err := compactor.Pass(ctx); err != nil {
			fmt.Println("pass", err)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// children runs child processes and collects what they acknowledged.
type children struct {
	mu     sync.Mutex
	acked  map[string]bool
	errors []string
}

func (c *children) start(work childWork) (*exec.Cmd, <-chan struct{}) {
	GinkgoHelper()
	encoded, err := json.Marshal(work)
	Expect(err).NotTo(HaveOccurred())
	command := exec.Command(os.Args[0])
	command.Env = append(os.Environ(), "CHUNKLOG_CHILD="+string(encoded))
	output, err := command.StdoutPipe()
	Expect(err).NotTo(HaveOccurred())
	Expect(command.Start()).To(Succeed())
	done := make(chan struct{})
	go func() {
		defer close(done)
		lines := bufio.NewScanner(output)
		for lines.Scan() {
			word, rest, _ := strings.Cut(lines.Text(), " ")
			c.mu.Lock()
			switch word {
			case "ack":
				c.acked[rest] = true
			case "error":
				c.errors = append(c.errors, work.Name+": "+rest)
			}
			c.mu.Unlock()
		}
		_ = command.Wait()
	}()
	DeferCleanup(func() {
		_ = command.Process.Kill()
		<-done
	})
	return command, done
}

// next is the first of name's rows no child acknowledged.
func (c *children) next(name string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 1
	for c.acked[fmt.Sprintf("%s-%03d", name, n)] {
		n++
	}
	return n
}

func (c *children) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.acked)
}

var _ = Describe("two hosts of three processes writing one stream", func() {
	It("loses no acknowledged row and delivers each once, while owners and compactors are killed", func(ctx SpecContext) {
		const rows = 30
		bucket := GinkgoT().TempDir()
		hosts := []string{GinkgoT().TempDir(), GinkgoT().TempDir()}
		running := &children{acked: map[string]bool{}}
		type process struct {
			host, name string
			command    *exec.Cmd
			done       <-chan struct{}
		}
		var processes []*process
		launch := func(p *process) {
			p.command, p.done = running.start(childWork{Bucket: bucket, Host: p.host, Name: p.name, First: running.next(p.name), Last: rows})
		}
		for h, host := range hosts {
			for n := range 3 {
				p := &process{host: host, name: fmt.Sprintf("h%d-p%d", h, n)}
				launch(p)
				processes = append(processes, p)
			}
		}
		compactor, _ := running.start(childWork{Bucket: bucket, Name: "c0"})
		running.start(childWork{Bucket: bucket, Name: "c1"})

		store, err := chunklog.NewDirStore(bucket)
		Expect(err).NotTo(HaveOccurred())
		stream := chunklog.StreamRef{Kind: recordstoretest.KeyedKind, Stream: childStream}
		var (
			mu     sync.Mutex
			tailed []chunklog.Row
		)
		tail, stopTail := context.WithCancel(ctx)
		finished := make(chan error, 1)
		go func() {
			finished <- newReader(store).Tail(tail, stream, chunklog.Cursor{}, func(row chunklog.Row, _ *chunklog.Cursor) error {
				mu.Lock()
				defer mu.Unlock()
				tailed = append(tailed, row)
				return nil
			})
		}()

		for round := 1; round <= 2; round++ {
			Eventually(running.count, 60*time.Second).Should(BeNumerically(">=", round*40))
			for _, host := range hosts {
				state, found, err := owner.ReadState(hostPath(host))
				Expect(err).NotTo(HaveOccurred())
				if !found {
					continue
				}
				for _, p := range processes {
					if p.command.Process.Pid == state.PID {
						_ = syscall.Kill(state.PID, syscall.SIGKILL)
						<-p.done
						launch(p)
					}
				}
			}
			if round == 1 {
				Expect(compactor.Process.Kill()).To(Succeed())
			}
		}
		for _, p := range processes {
			Eventually(p.done, 60*time.Second).Should(BeClosed(), p.name)
		}
		Expect(running.errors).To(BeEmpty())
		total := len(processes) * rows
		Expect(running.count()).To(Equal(total))

		count := func() int {
			mu.Lock()
			defer mu.Unlock()
			return len(tailed)
		}
		Eventually(count, 20*time.Second).Should(BeNumerically(">=", total))
		Consistently(count, 300*time.Millisecond).Should(Equal(total), "no row is delivered twice")
		stopTail()
		Expect(<-finished).To(Succeed())
		delivered := map[string]bool{}
		for _, name := range names(tailed) {
			delivered[name] = true
		}
		Expect(delivered).To(Equal(running.acked))

		reader := newReader(store)
		var final []chunklog.Row
		Eventually(func(g Gomega) {
			final = nil
			cursor, err := reader.Read(ctx, stream, chunklog.Cursor{}, func(row chunklog.Row, _ *chunklog.Cursor) error {
				final = append(final, row)
				return nil
			})
			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(cursor.Pending).To(BeEmpty())
		}, 20*time.Second).Should(Succeed())
		Expect(final).To(HaveLen(total))
		for index := 1; index < len(final); index++ {
			Expect(final[index].Seq.Global).To(BeNumerically(">", final[index-1].Seq.Global))
		}
	}, SpecTimeout(150*time.Second))
})
