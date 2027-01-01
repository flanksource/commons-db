package chunklog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/flanksource/commons/logger"

	"github.com/flanksource/commons-db/recordstore"
	"github.com/flanksource/commons-db/recordstore/owner"
)

const takeDirRetry = 100 * time.Millisecond

// writerState is what the writer persists.
type writerState struct {
	Node    string                  `json:"node"`
	Streams map[string]*streamState `json:"streams"`
}

// streamState is how far a stream is shipped: the local incarnation
// (generation) being shipped, the base its local seqs are shipped above, and
// the last local seq of that incarnation shipped.
type streamState struct {
	Generation string `json:"generation,omitempty"`
	Base       int64  `json:"base"`
	Shipped    int64  `json:"shipped"`
}

// covers reports whether the state says that the row at p was shipped.
func (s *streamState) covers(p position) bool {
	return s != nil && s.Generation == p.Generation && s.Shipped >= p.Seq
}

func statePath(dir string) string { return filepath.Join(dir, writerFile+".json") }

// readWriterState reads the state in dir, empty when there is none.
func readWriterState(dir string) (writerState, error) {
	state := writerState{Streams: map[string]*streamState{}}
	data, err := os.ReadFile(statePath(dir))
	if errors.Is(err, os.ErrNotExist) {
		return state, nil
	}
	if err != nil {
		return state, fmt.Errorf("chunklog: read writer state: %w", err)
	}
	if err := json.Unmarshal(data, &state); err != nil {
		return state, fmt.Errorf("chunklog: writer state %s: %w", statePath(dir), err)
	}
	return state, nil
}

// takeDir makes this the writer that ships from Dir: it holds its lock, takes up
// the state left there, and has what was left unshipped shipped.
func (w *Writer) takeDir(ctx context.Context) error {
	release, err := owner.Exclusive(filepath.Join(w.options.Dir, writerFile), w.options.Node)
	if err != nil {
		return fmt.Errorf("chunklog: writer directory: %w", err)
	}
	if err := w.loadState(ctx); err != nil {
		return errors.Join(err, release())
	}
	w.release = release
	w.shipping.Store(true)
	return nil
}

func (w *Writer) loadState(ctx context.Context) error {
	state, err := readWriterState(w.options.Dir)
	if err != nil {
		return err
	}
	if state.Node != "" && state.Node != w.options.Node {
		return fmt.Errorf("chunklog: writer state in %s belongs to node %q, not %q: shipped seqs are only unique under the node that numbered them", w.options.Dir, state.Node, w.options.Node)
	}
	state.Node = w.options.Node
	w.mu.Lock()
	w.state = state
	w.mu.Unlock()
	return w.rebase(ctx)
}

// rebase moves the base of a stream whose shipped rows are ahead of the local
// ones. The state is synced and local rows need not be, so a power loss can undo
// rows already shipped; the next rows would reuse their seqs, and never ship.
func (w *Writer) rebase(ctx context.Context) error {
	metas, err := w.Streams(ctx)
	if err != nil {
		return err
	}
	rebased := false
	w.mu.Lock()
	for _, meta := range metas {
		state := w.state.Streams[meta.Stream]
		if meta.HighSeq > 0 && !state.covers(position{Generation: meta.Generation, Seq: meta.HighSeq}) {
			w.poke()
		}
		if state == nil || meta.Generation != state.Generation || state.Shipped <= meta.HighSeq {
			continue
		}
		logger.Warnf("chunklog writer %s: stream %s shipped rows up to %d, but only %d are left locally; numbering on from the shipped ones", w.options.Node, meta.Stream, state.Shipped, meta.HighSeq)
		state.Base += state.Shipped - meta.HighSeq
		state.Shipped = meta.HighSeq
		rebased = true
	}
	w.mu.Unlock()
	if !rebased {
		return nil
	}
	return w.saveState()
}

// incarnation is the state of meta's stream for its local generation, moving the
// base above everything shipped when the generation is new.
func (w *Writer) incarnation(meta recordstore.Meta) (streamState, error) {
	w.mu.Lock()
	state := w.state.Streams[meta.Stream]
	if state == nil {
		state = &streamState{}
		w.state.Streams[meta.Stream] = state
	}
	if state.Generation == meta.Generation {
		defer w.mu.Unlock()
		return *state, nil
	}
	if state.Generation != "" {
		state.Base += state.Shipped
	}
	state.Generation, state.Shipped = meta.Generation, 0
	current := *state
	w.mu.Unlock()
	return current, w.saveState()
}

// saveState persists the state as it is now, or later: streams shipping at once
// share a write.
func (w *Writer) saveState() error {
	w.mu.Lock()
	w.version++
	wanted := w.version
	w.mu.Unlock()
	w.saveMu.Lock()
	defer w.saveMu.Unlock()
	if w.savedVersion >= wanted {
		return nil
	}
	w.mu.Lock()
	version := w.version
	data, err := json.Marshal(w.state)
	w.mu.Unlock()
	if err != nil {
		return err
	}
	if err := writeSynced(statePath(w.options.Dir), data); err != nil {
		return fmt.Errorf("chunklog: write writer state: %w", err)
	}
	w.savedVersion = version
	return nil
}

// writeSynced replaces the file at path atomically and durably.
func writeSynced(path string, data []byte) error {
	temporary := path + ".tmp"
	file, err := os.OpenFile(temporary, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	if _, err = file.Write(data); err == nil {
		err = file.Sync()
	}
	if err = errors.Join(err, file.Close()); err != nil {
		return errors.Join(err, os.Remove(temporary))
	}
	if err := os.Rename(temporary, path); err != nil {
		return err
	}
	dir, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	return errors.Join(dir.Sync(), dir.Close())
}
