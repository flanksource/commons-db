package chunklog

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/flanksource/commons-db/recordstore"
	"github.com/flanksource/commons-db/recordstore/compression"
)

// Flush ships every row stored now, or waits for the process that ships to.
func (w *Writer) Flush(ctx context.Context) error {
	if w.shipping.Load() {
		return w.shipAll(ctx)
	}
	metas, err := w.shipped(ctx)
	if err != nil {
		return err
	}
	var errs []error
	for _, meta := range metas {
		errs = append(errs, w.replicate(ctx, position{Stream: meta.Stream, Generation: meta.Generation, Seq: meta.HighSeq}))
	}
	return errors.Join(errs...)
}

// shipped is the local streams that are shipped: those whose seqs do not skip.
func (w *Writer) shipped(ctx context.Context) ([]recordstore.Meta, error) {
	metas, err := w.Streams(ctx)
	if err != nil {
		return nil, err
	}
	var out []recordstore.Meta
	for _, meta := range metas {
		schema, err := w.options.Schema(meta.Kind)
		if err != nil {
			return nil, fmt.Errorf("stream %s: %w", meta.Stream, err)
		}
		if schema.RefuseSkippedSeqs() == nil {
			out = append(out, meta)
		}
	}
	return out, nil
}

// shipAll ships every stream, several at once, so a slow one delays no other.
func (w *Writer) shipAll(ctx context.Context) error {
	w.mu.Lock()
	w.pending = 0
	w.mu.Unlock()
	metas, err := w.shipped(ctx)
	if err != nil {
		return err
	}
	var (
		wg   sync.WaitGroup
		mu   sync.Mutex
		errs []error
	)
	for _, meta := range metas {
		w.mu.Lock()
		current := w.state.Streams[meta.Stream].covers(position{Generation: meta.Generation, Seq: meta.HighSeq})
		w.mu.Unlock()
		if current && w.options.LocalRetention == 0 {
			continue
		}
		wg.Go(func() {
			if err := w.shipStream(ctx, meta.Stream, func() {}); err != nil {
				mu.Lock()
				errs = append(errs, err)
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	return errors.Join(errs...)
}

// shipStream ships the rows stream holds once it is its turn, which begin is
// called at: rows appended before then are shipped.
func (w *Writer) shipStream(ctx context.Context, stream string, begin func()) error {
	unlock := w.streams.Lock(stream)
	defer unlock()
	select {
	case w.slots <- struct{}{}:
		defer func() { <-w.slots }()
	case <-ctx.Done():
		begin()
		return fmt.Errorf("stream %s: %w", stream, ctx.Err())
	}
	begin()
	for {
		more, err := w.shipChunk(ctx, stream)
		if err != nil {
			return fmt.Errorf("stream %s: %w", stream, err)
		}
		if !more {
			return nil
		}
	}
}

var errChunkFull = errors.New("chunk full")

// shipChunk ships up to FlushBytes of stream's unshipped rows as one chunk, and
// reports whether it did. When there are none it trims the shipped ones.
func (w *Writer) shipChunk(ctx context.Context, stream string) (bool, error) {
	meta, err := w.Meta(ctx, stream)
	if errors.Is(err, recordstore.ErrNotFound) {
		// Gone locally: its state stays, so a stream recreated later is
		// shipped above what this incarnation shipped.
		return false, nil
	}
	if err != nil {
		return false, err
	}
	state, err := w.incarnation(meta)
	if err != nil {
		return false, err
	}
	scanned := w.options.Now()
	lines, err := w.unshipped(ctx, meta, state, scanned)
	if errors.Is(err, recordstore.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	// A stream recreated while it was scanned numbers its rows from one
	// again; ship them under their own generation.
	latest, err := w.Meta(ctx, stream)
	if errors.Is(err, recordstore.ErrNotFound) {
		return false, nil
	}
	if err != nil || latest.Generation != meta.Generation {
		return err == nil, err
	}
	if len(lines) == 0 {
		return false, w.trimShipped(ctx, stream, scanned)
	}
	return true, w.put(ctx, StreamRef{Kind: meta.Kind, Stream: stream}, state, lines)
}

// unshipped reads the rows after state's last shipped one, up to FlushBytes.
func (w *Writer) unshipped(ctx context.Context, meta recordstore.Meta, state streamState, now time.Time) ([]line, error) {
	w.mu.Lock()
	marks := append([]appendMark(nil), w.marks[meta.Stream]...)
	w.mu.Unlock()
	var lines []line
	size := 0
	err := w.Scan(ctx, meta.Stream, state.Shipped, func(seq int64, row recordstore.Row) error {
		if len(lines) > 0 && size >= w.options.FlushBytes {
			return errChunkFull
		}
		encoded, err := json.Marshal(row)
		if err != nil {
			return fmt.Errorf("encode row %d: %w", seq, err)
		}
		lines = append(lines, line{TS: stampOf(marks, meta.Generation, seq, now.UnixNano()), Node: w.options.Node, Seq: state.Base + seq, Row: encoded})
		size += len(encoded) + 64
		return nil
	})
	if errors.Is(err, errChunkFull) {
		err = nil
	}
	return lines, err
}

// stampOf is the time of the append that stored seq in generation, or now
// when this process did not see it.
func stampOf(marks []appendMark, generation string, seq, now int64) int64 {
	for _, mark := range marks {
		if mark.Generation == generation && seq <= mark.Last {
			return mark.At
		}
	}
	return now
}

// put ships lines as one interim chunk, then records them shipped. A crash in
// between ships the same rows again.
func (w *Writer) put(ctx context.Context, ref StreamRef, state streamState, lines []line) error {
	data, err := encodeLines(compression.None, lines)
	if err != nil {
		return err
	}
	chunk := interimChunk{Node: w.options.Node, FirstSeq: lines[0].Seq, LastSeq: lines[len(lines)-1].Seq, FirstTS: lines[0].TS, LastTS: lines[0].TS}
	for _, l := range lines {
		chunk.FirstTS, chunk.LastTS = min(chunk.FirstTS, l.TS), max(chunk.LastTS, l.TS)
	}
	key := interimKey(w.options.Prefix, ref, chunk)
	if err := w.options.Store.Put(ctx, key, bytes.NewReader(data)); err != nil {
		return err
	}
	shippedLocal := chunk.LastSeq - state.Base
	w.mu.Lock()
	w.state.Streams[ref.Stream].Shipped = shippedLocal
	marks := w.marks[ref.Stream]
	for len(marks) > 0 && (marks[0].Generation != state.Generation || marks[0].Last <= shippedLocal) {
		marks = marks[1:]
	}
	if len(marks) == 0 {
		delete(w.marks, ref.Stream)
	} else {
		w.marks[ref.Stream] = marks
	}
	w.mu.Unlock()
	if err := w.saveState(); err != nil {
		return err
	}
	announce(ctx, w.options.Events, Event{Type: ChunkAdded, Stream: ref, Added: []string{key}, Nodes: map[string]int64{w.options.Node: chunk.LastSeq}})
	return nil
}

// trimShipped trims the local rows older than LocalRetention. Every row appended
// before scanned is shipped, so no later one is trimmed.
func (w *Writer) trimShipped(ctx context.Context, stream string, scanned time.Time) error {
	if w.options.LocalRetention == 0 {
		return nil
	}
	cutoff := w.options.Now().Add(-w.options.LocalRetention)
	if cutoff.After(scanned) {
		cutoff = scanned
	}
	_, err := w.Trim(ctx, stream, cutoff)
	return err
}
