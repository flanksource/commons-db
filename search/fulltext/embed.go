package fulltext

import (
	"cmp"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"
	"sync"
	"time"
)

// Embedder turns texts into vectors that are near when the texts mean nearly the same.
type Embedder interface {
	// Model names what computed the vectors: only vectors of one model compare.
	Model(ctx context.Context) (string, error)
	// Embed returns one vector of length 1 per text.
	Embed(ctx context.Context, request EmbedRequest) ([][]float32, error)
}

// EmbedRequest is a batch of texts. Query marks a text searched for, which some models read differently from the ones
// searched.
type EmbedRequest struct {
	Texts []string `json:"texts"`
	Query bool     `json:"query,omitempty"`
}

const (
	// A model reads a few hundred words at most, so a doc is embedded in overlapping parts and is as near as its nearest.
	partWords, partStep, maxParts = 130, 100, 12

	embedBatch        = 16
	unusedDays        = 30
	embedQueryTimeout = 3 * time.Second
	embedBatchTimeout = 2 * time.Minute
)

// vectors is the embedding of docs behind the searches.
type vectors struct {
	wake   chan struct{}
	stop   context.CancelFunc
	done   sync.WaitGroup
	mu     sync.Mutex
	failed error
}

func (i *Index) startEmbedding() {
	ctx, stop := context.WithCancel(context.Background())
	i.vector.wake, i.vector.stop = make(chan struct{}, 1), stop
	i.vector.done.Go(func() {
		for {
			select {
			case <-ctx.Done():
				return
			case <-i.vector.wake:
			}
			err := i.embedMissing(ctx)
			if ctx.Err() != nil {
				return
			}
			i.vector.mu.Lock()
			i.vector.failed = err
			i.vector.mu.Unlock()
			if err != nil && i.options.OnError != nil {
				i.options.OnError(fmt.Errorf("embed the full-text index: %w", err))
			}
		}
	})
}

func (i *Index) wakeEmbedding() {
	if i.options.Embedder == nil {
		return
	}
	select {
	case i.vector.wake <- struct{}{}:
	default:
	}
}

func (i *Index) stopEmbedding() {
	if i.vector.stop != nil {
		i.vector.stop()
		i.vector.done.Wait()
	}
}

// embedMissing embeds every text without vectors of the current model, and forgets the vectors no doc has used lately.
// Those of texts unknown here stay until then: another process, or a scope not read yet, may hold them.
func (i *Index) embedMissing(ctx context.Context) error {
	model, err := i.options.Embedder.Model(ctx)
	if err != nil {
		return err
	}
	if err := i.exec(ctx, "UPDATE vectors SET used = ? WHERE model = ? AND used < ? AND text_hash IN (SELECT text_hash FROM docs)", today(), model, today()); err != nil {
		return err
	}
	if err := i.exec(ctx, "DELETE FROM vectors WHERE used < ?", today()-unusedDays); err != nil {
		return err
	}
	for {
		texts, err := i.unembedded(ctx, model)
		if err != nil || len(texts) == 0 {
			return err
		}
		if err := i.embedTexts(ctx, model, texts); err != nil {
			return err
		}
	}
}

// today counts days, as the vectors record their last use.
func today() int64 { return time.Now().Unix() / int64((24 * time.Hour).Seconds()) }

type text struct{ hash, title, body string }

func (i *Index) unembedded(ctx context.Context, model string) ([]text, error) {
	rows, err := i.db.QueryContext(ctx, `SELECT DISTINCT text_hash, title, body FROM docs
		WHERE NOT EXISTS (SELECT 1 FROM vectors WHERE model = ? AND vectors.text_hash = docs.text_hash) LIMIT ?`, model, embedBatch)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []text
	for rows.Next() {
		var t text
		if err := rows.Scan(&t.hash, &t.title, &t.body); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

func (i *Index) embedTexts(ctx context.Context, model string, texts []text) error {
	var parts []string
	var owner []string
	for _, t := range texts {
		for _, part := range partsOf(prose(t.title + " " + t.body)) {
			parts, owner = append(parts, part), append(owner, t.hash)
		}
	}
	found := make([][]float32, 0, len(parts))
	for batch := range slices.Chunk(parts, embedBatch) {
		batchCtx, cancel := context.WithTimeout(ctx, embedBatchTimeout)
		embedded, err := i.embed(batchCtx, EmbedRequest{Texts: batch})
		cancel()
		if err != nil {
			return err
		}
		found = append(found, embedded...)
	}
	i.write.Lock()
	defer i.write.Unlock()
	tx, err := i.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	at := map[string]int{}
	for n, vector := range found {
		hash := owner[n]
		if _, err := tx.ExecContext(ctx, "INSERT OR REPLACE INTO vectors (model, text_hash, part, vector, used) VALUES (?, ?, ?, ?, ?)", model, hash, at[hash], encode(vector), today()); err != nil {
			return errors.Join(err, tx.Rollback())
		}
		at[hash]++
	}
	return tx.Commit()
}

func (i *Index) embed(ctx context.Context, request EmbedRequest) ([][]float32, error) {
	embedded, err := i.options.Embedder.Embed(ctx, request)
	if err == nil && len(embedded) != len(request.Texts) {
		err = fmt.Errorf("the embedder returned %d vectors for %d texts", len(embedded), len(request.Texts))
	}
	return embedded, err
}

func (i *Index) exec(ctx context.Context, statement string, args ...any) error {
	i.write.Lock()
	defer i.write.Unlock()
	_, err := i.db.ExecContext(ctx, statement, args...)
	return err
}

func partsOf(text string) []string {
	words := strings.Fields(text)
	if len(words) == 0 {
		return []string{""}
	}
	var parts []string
	for at := 0; at < len(words) && len(parts) < maxParts; at += partStep {
		parts = append(parts, strings.Join(words[at:min(len(words), at+partWords)], " "))
		if at+partWords >= len(words) {
			break
		}
	}
	return parts
}

// nearest ranks the docs of q's scope and kind by meaning. It fails while any of them is still without a vector:
// ranking only some would hide the others.
func (i *Index) nearest(ctx context.Context, q Query) ([]int64, error) {
	ctx, cancel := context.WithTimeout(ctx, embedQueryTimeout)
	defer cancel()
	model, err := i.options.Embedder.Model(ctx)
	if err != nil {
		return nil, fmt.Errorf("search by meaning: %w", err)
	}
	var total, missing int
	err = i.db.QueryRowContext(ctx, `SELECT COUNT(*), COUNT(*) - COUNT(v.text_hash) FROM docs LEFT JOIN vectors v ON v.model = ? AND v.text_hash = docs.text_hash AND v.part = 0
		WHERE docs.scope = ? AND docs.kind = ?`, model, q.Scope, q.Kind).Scan(&total, &missing)
	if err != nil {
		return nil, fmt.Errorf("search by meaning: %w", err)
	}
	if missing != 0 {
		i.vector.mu.Lock()
		failed := i.vector.failed
		i.vector.mu.Unlock()
		if failed != nil {
			return nil, fmt.Errorf("search by meaning: %w", failed)
		}
		return nil, fmt.Errorf("search by meaning is being prepared: %d of %d done", total-missing, total)
	}
	asked, err := i.embed(ctx, EmbedRequest{Texts: partsOf(prose(q.Text))[:1], Query: true})
	if err != nil {
		return nil, fmt.Errorf("search by meaning: %w", err)
	}
	rows, err := i.db.QueryContext(ctx, `SELECT docs.id, v.vector FROM docs JOIN vectors v ON v.model = ? AND v.text_hash = docs.text_hash
		WHERE docs.scope = ? AND docs.kind = ?`, model, q.Scope, q.Kind)
	if err != nil {
		return nil, fmt.Errorf("search by meaning: %w", err)
	}
	defer func() { _ = rows.Close() }()
	nearness := map[int64]float64{}
	for rows.Next() {
		var id int64
		var raw []byte
		if err := rows.Scan(&id, &raw); err != nil {
			return nil, fmt.Errorf("search by meaning: %w", err)
		}
		if len(raw) != 4*len(asked[0]) {
			return nil, fmt.Errorf("search by meaning: a stored vector has %d dimensions, the text %d", len(raw)/4, len(asked[0]))
		}
		near := dot(raw, asked[0])
		if held, ok := nearness[id]; !ok || near > held {
			nearness[id] = near
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("search by meaning: %w", err)
	}
	return ranked(nearness), nil
}

func encode(vector []float32) []byte {
	raw := make([]byte, 0, 4*len(vector))
	for _, x := range vector {
		raw = binary.LittleEndian.AppendUint32(raw, math.Float32bits(x))
	}
	return raw
}

func dot(raw []byte, vector []float32) float64 {
	var sum float64
	for at, x := range vector {
		sum += float64(x) * float64(math.Float32frombits(binary.LittleEndian.Uint32(raw[4*at:])))
	}
	return sum
}

// fuse merges rankings whose scores do not compare by the places they give (reciprocal rank fusion).
func fuse(rankings ...[]int64) []int64 {
	const damping = 60
	score := map[int64]float64{}
	for _, ranking := range rankings {
		for place, id := range ranking {
			score[id] += 1 / float64(damping+place)
		}
	}
	return ranked(score)
}

func ranked(score map[int64]float64) []int64 {
	return slices.SortedFunc(maps.Keys(score), func(a, b int64) int { return cmp.Or(cmp.Compare(score[b], score[a]), cmp.Compare(a, b)) })
}
