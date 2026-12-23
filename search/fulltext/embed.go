package fulltext

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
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

// vectors is the embedding of docs behind the searches. The vectors searched are in the vec0 table near, in memory.
type vectors struct {
	wake   chan struct{}
	stop   context.CancelFunc
	done   sync.WaitGroup
	mu     sync.Mutex
	failed error
	model  string // whose vectors near holds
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
			if err != nil {
				i.report(fmt.Errorf("embed the full-text index: %w", err))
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

// embedMissing puts a vector of the current model behind every doc, embedding the texts without one, and forgets the
// vectors no doc has used lately. Those of texts unknown here stay until then: another process, or a scope not read
// yet, may hold them.
func (i *Index) embedMissing(ctx context.Context) error {
	model, err := i.options.Embedder.Model(ctx)
	if err != nil {
		return err
	}
	if err := i.adopt(ctx, model); err != nil {
		return err
	}
	if err := i.exec(ctx, "UPDATE vectors SET used = ? WHERE model = ? AND used < ? AND text_hash IN (SELECT text_hash FROM docs)", today(), model, today()); err != nil {
		return err
	}
	if err := i.exec(ctx, "DELETE FROM vectors WHERE used < ?", today()-unusedDays); err != nil {
		return err
	}
	for {
		hashes, err := i.unplaced(ctx)
		if err != nil || len(hashes) == 0 {
			return err
		}
		for batch := range slices.Chunk(hashes, embedBatch) {
			list, err := json.Marshal(batch)
			if err != nil {
				return err
			}
			texts, err := i.unembedded(ctx, model, string(list))
			if err != nil {
				return err
			}
			if err := i.embedTexts(ctx, model, texts); err != nil {
				return err
			}
			if err := i.place(ctx, model, string(list)); err != nil {
				return err
			}
			i.saveSoon(true)
		}
	}
}

// adopt empties near of another model's vectors, which do not compare with model's.
func (i *Index) adopt(ctx context.Context, model string) error {
	if i.placedModel() == model {
		return nil
	}
	if err := i.exec(ctx, "DROP TABLE IF EXISTS near; UPDATE docs SET placed = 0 WHERE placed != 0"); err != nil {
		return err
	}
	if err := i.exec(ctx, "INSERT OR REPLACE INTO placing (id, model) VALUES (1, ?)", model); err != nil {
		return err
	}
	i.vector.mu.Lock()
	defer i.vector.mu.Unlock()
	i.vector.model = model
	return nil
}

func (i *Index) placedModel() string {
	i.vector.mu.Lock()
	defer i.vector.mu.Unlock()
	return i.vector.model
}

// today counts days, as the vectors record their last use.
func today() int64 { return time.Now().Unix() / int64((24 * time.Hour).Seconds()) }

type text struct{ hash, title, body string }

func (i *Index) unplaced(ctx context.Context) ([]string, error) {
	rows, err := i.db.QueryContext(ctx, "SELECT DISTINCT text_hash FROM docs WHERE placed = 0")
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var hashes []string
	for rows.Next() {
		var hash string
		if err := rows.Scan(&hash); err != nil {
			return nil, err
		}
		hashes = append(hashes, hash)
	}
	return hashes, rows.Err()
}

// unembedded returns the texts without a vector among hashes, a JSON array.
func (i *Index) unembedded(ctx context.Context, model, hashes string) ([]text, error) {
	rows, err := i.db.QueryContext(ctx, `SELECT text_hash, title, body FROM docs WHERE text_hash IN (SELECT value FROM json_each(?))
		AND NOT EXISTS (SELECT 1 FROM vectors WHERE model = ? AND vectors.text_hash = docs.text_hash) GROUP BY text_hash`, hashes, model)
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

// place copies the vectors of the docs with these text hashes, a JSON array, into near, which keeps each scope's docs of
// a kind together and each part of a doc under the id doc*maxParts+part.
func (i *Index) place(ctx context.Context, model, hashes string) error {
	i.write.Lock()
	defer i.write.Unlock()
	tx, err := i.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	if err := placeVectors(ctx, tx, model, hashes); err != nil {
		return errors.Join(fmt.Errorf("place the vectors: %w", err), tx.Rollback())
	}
	return tx.Commit()
}

func placeVectors(ctx context.Context, tx *sql.Tx, model, hashes string) error {
	var dimensions int
	err := tx.QueryRowContext(ctx, "SELECT length(vector) / 4 FROM vectors WHERE model = ? AND text_hash IN (SELECT value FROM json_each(?)) LIMIT 1", model, hashes).Scan(&dimensions)
	if errors.Is(err, sql.ErrNoRows) {
		return nil // every doc of these texts was removed meanwhile
	}
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, fmt.Sprintf("CREATE VIRTUAL TABLE IF NOT EXISTS near USING vec0(space TEXT PARTITION KEY, vector FLOAT[%d], chunk_size=256)", dimensions)); err != nil {
		return err
	}
	const unplaced = "placed = 0 AND docs.text_hash IN (SELECT value FROM json_each(?))"
	if _, err := tx.ExecContext(ctx, `INSERT INTO near (rowid, space, vector) SELECT docs.id * ? + v.part, docs.scope || char(31) || docs.kind, v.vector
		FROM docs JOIN vectors v ON v.model = ? AND v.text_hash = docs.text_hash WHERE `+unplaced, maxParts, model, hashes); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "UPDATE docs SET placed = (SELECT COUNT(*) FROM vectors v WHERE v.model = ? AND v.text_hash = docs.text_hash) WHERE "+unplaced, model, hashes)
	return err
}

func (i *Index) embedTexts(ctx context.Context, model string, texts []text) error {
	if len(texts) == 0 {
		return nil
	}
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

// maxNear is how many parts of docs a search by meaning ranks: those further away say nothing about the text.
const maxNear = 200

// nearest ranks the docs of q's scope and kind by meaning. It fails while any of them is still without a vector:
// ranking only some would hide the others.
func (i *Index) nearest(ctx context.Context, q Query) ([]ranked, error) {
	ctx, cancel := context.WithTimeout(ctx, embedQueryTimeout)
	defer cancel()
	model, err := i.options.Embedder.Model(ctx)
	if err != nil {
		return nil, fmt.Errorf("search by meaning: %w", err)
	}
	var total, missing int
	if err := i.db.QueryRowContext(ctx, "SELECT COUNT(*), COALESCE(SUM(placed = 0), 0) FROM docs WHERE scope = ? AND kind = ?", q.Scope, q.Kind).Scan(&total, &missing); err != nil {
		return nil, fmt.Errorf("search by meaning: %w", err)
	}
	if total == 0 {
		return nil, nil
	}
	if i.placedModel() != model {
		missing = total
	}
	if missing != 0 {
		i.wakeEmbedding() // a loaded index may be one whose embedding was cut short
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
	// Of vectors of length 1, this is the cosine of the angle between them.
	parts, err := i.ranking(ctx, "SELECT rowid, 1 - distance * distance / 2 FROM near WHERE vector MATCH ? AND k = ? AND space = ? || char(31) || ? ORDER BY distance", encode(asked[0]), maxNear, q.Scope, q.Kind)
	if err != nil {
		return nil, fmt.Errorf("search by meaning: %w", err)
	}
	var docs []ranked
	seen := map[int64]bool{}
	for _, part := range parts {
		if id := part.id / maxParts; !seen[id] {
			seen[id] = true
			docs = append(docs, ranked{id, part.score})
		}
	}
	return docs, nil
}

func encode(vector []float32) []byte {
	raw := make([]byte, 0, 4*len(vector))
	for _, x := range vector {
		raw = binary.LittleEndian.AppendUint32(raw, math.Float32bits(x))
	}
	return raw
}

const (
	// fuseWindow is how many docs of each ranking fuse scores: so many hold some word of a long text that the worst of
	// them say nothing.
	fuseWindow = 50
	// nearWeight is how much more being near in meaning counts than holding some of the words.
	nearWeight = 1.5
)

// fuse merges the rankings by words and by meaning, whose scores do not compare, by where each score lies between the
// best and the worst of its ranking's window (relative score fusion). Docs past both windows come last.
func fuse(words, near []ranked) []int64 {
	score := map[int64]float64{}
	var ids []int64
	add := func(ranking []ranked, weight float64) {
		if len(ranking) == 0 {
			return
		}
		best, worst := ranking[0].score, ranking[min(fuseWindow, len(ranking))-1].score
		for place, r := range ranking {
			if _, seen := score[r.id]; !seen {
				score[r.id] = 0
				ids = append(ids, r.id)
			}
			switch {
			case place >= fuseWindow:
			case best > worst:
				score[r.id] += weight * (r.score - worst) / (best - worst)
			default:
				score[r.id] += weight
			}
		}
	}
	add(words, 1)
	add(near, nearWeight)
	slices.SortStableFunc(ids, func(a, b int64) int { return cmp.Compare(score[b], score[a]) })
	return ids
}
