// Package fulltext ranks prose, such as issues, requirements and tests, by how well it answers a text: with BM25 over
// an SQLite FTS5 index of word stems and, given an Embedder, by meaning too.
package fulltext

import (
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/flanksource/clicky/cache/collection/textindex"
	_ "modernc.org/sqlite"     // registers the "sqlite" driver
	_ "modernc.org/sqlite/vec" // adds sqlite-vec's vec0 tables to it

	"github.com/flanksource/commons-db/search"
)

// Doc is one searchable record: what finding it shows, whose Title counts more, and the prose behind it.
type Doc struct {
	Hit  search.Hit
	Body string
}

type Options struct {
	// IndexPath is a file, created with its folder, that the index is saved to shortly after it changes and on Close, and
	// loaded from by Open, so that a new process has something to search before it has read its docs. It holds their text.
	// The index searched is always the one in memory: processes sharing the file do not see each other's changes, and the
	// last to save keeps its own. Empty saves nothing.
	IndexPath string
	// VectorPath is a file, created with its folder, that keeps the vectors for the next process; several processes
	// may share it. Empty keeps them in memory only.
	VectorPath string
	// Embedder adds a ranking by meaning; nil ranks by words alone.
	Embedder Embedder
	// OnError is told of a failure nothing returns.
	OnError func(error)
}

// Index holds the docs of many scopes, such as environments, each by kind. It is safe for concurrent use.
type Index struct {
	db      *sql.DB
	options Options
	write   sync.Mutex

	mu     sync.Mutex
	loads  map[loadKey]*load
	vector vectors
	saver  saver
}

// schema holds each doc under one id: words by their stems, parts by every three characters of its id, title and body as
// written, and spelled by its whole words, which terms lists. placed counts its vectors in near (see place), which are
// those of the model in placing. reads says when the docs of a scope and kind were last read, in Unix seconds.
const schema = `
CREATE TABLE docs (id INTEGER PRIMARY KEY, scope TEXT NOT NULL, kind TEXT NOT NULL, key TEXT NOT NULL, hash TEXT NOT NULL,
	text_hash TEXT NOT NULL, title TEXT NOT NULL, body TEXT NOT NULL, hit TEXT NOT NULL, placed INTEGER NOT NULL DEFAULT 0, UNIQUE (scope, kind, key));
CREATE INDEX docs_text ON docs (text_hash);
CREATE INDEX docs_unplaced ON docs (text_hash) WHERE placed = 0;
CREATE VIRTUAL TABLE words USING fts5(title, body, content='', contentless_delete=1, tokenize='porter unicode61 remove_diacritics 2');
CREATE VIRTUAL TABLE parts USING fts5(name, body, content='', contentless_delete=1, tokenize='trigram');
CREATE VIRTUAL TABLE spelled USING fts5(text, content='', contentless_delete=1, detail=none, tokenize='unicode61 remove_diacritics 2');
CREATE VIRTUAL TABLE terms USING fts5vocab(spelled, 'row');
CREATE TABLE reads (scope TEXT NOT NULL, kind TEXT NOT NULL, at INTEGER NOT NULL, PRIMARY KEY (scope, kind)) WITHOUT ROWID;
CREATE TABLE placing (id INTEGER PRIMARY KEY CHECK (id = 1), model TEXT NOT NULL);`

const vectorSchema = `CREATE TABLE IF NOT EXISTS kept.vectors (model TEXT NOT NULL, text_hash TEXT NOT NULL, part INTEGER NOT NULL, vector BLOB NOT NULL,
	used INTEGER NOT NULL, PRIMARY KEY (model, text_hash, part)) WITHOUT ROWID;`

func Open(options Options) (*Index, error) {
	index := &Index{options: options, loads: map[loadKey]*load{}}
	if err := index.openDatabase(context.Background()); err != nil {
		return nil, fmt.Errorf("open full-text index: %w", err)
	}
	index.startSaving()
	if options.Embedder != nil {
		index.startEmbedding()
	}
	return index, nil
}

// separateFiles fails when both paths of o name one file, which saving the index would replace. Names of a file that does
// not exist yet, such as those through a linked folder, are only known to be one once it does.
func (o Options) separateFiles() error {
	if o.IndexPath == "" || o.VectorPath == "" {
		return nil
	}
	index, err := filepath.Abs(o.IndexPath)
	if err != nil {
		return err
	}
	vectors, err := filepath.Abs(o.VectorPath)
	if err != nil {
		return err
	}
	same := index == vectors
	if !same {
		// A file that cannot be read is reported where it is opened.
		indexFile, indexErr := os.Stat(index)
		vectorFile, vectorErr := os.Stat(vectors)
		same = indexErr == nil && vectorErr == nil && os.SameFile(indexFile, vectorFile)
	}
	if same {
		return fmt.Errorf("%s is the same file for the index and its vectors in %s", o.IndexPath, o.VectorPath)
	}
	return nil
}

func (i *Index) openDatabase(ctx context.Context) error {
	if err := i.options.separateFiles(); err != nil {
		return err
	}
	db, err := i.openSaved(ctx)
	if err != nil {
		// What the file held is read again from where it came.
		i.report(fmt.Errorf("start with an empty full-text index, as %s cannot be loaded: %w", i.options.IndexPath, err))
	}
	if db == nil {
		if db, err = memoryDatabase(); err != nil {
			return err
		}
		if _, err := db.ExecContext(ctx, fmt.Sprintf("%s\nPRAGMA user_version = %d", schema, int32(indexVersion))); err != nil {
			return errors.Join(err, db.Close())
		}
	}
	if err := attachVectors(ctx, db, i.options.VectorPath); err != nil {
		return errors.Join(fmt.Errorf("vectors in %q: %w", i.options.VectorPath, err), db.Close())
	}
	if err := i.options.separateFiles(); err != nil { // the file of the vectors exists by now
		return errors.Join(err, db.Close())
	}
	if err := db.QueryRowContext(ctx, "SELECT COALESCE(MAX(model), '') FROM placing").Scan(&i.vector.model); err != nil {
		return errors.Join(err, db.Close())
	}
	i.db = db
	return nil
}

func memoryDatabase() (*sql.DB, error) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1) // each connection would be a database of its own
	return db, nil
}

func attachVectors(ctx context.Context, db *sql.DB, path string) error {
	if path != "" {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return err
		}
	}
	for _, statement := range []struct {
		text string
		args []any
	}{
		{text: "PRAGMA busy_timeout = 10000"},
		{text: "ATTACH DATABASE ? AS kept", args: []any{cmp.Or(path, ":memory:")}},
		{text: "PRAGMA kept.journal_mode = WAL"},
		{text: "PRAGMA kept.synchronous = NORMAL"},
		{text: vectorSchema},
	} {
		if _, err := db.ExecContext(ctx, statement.text, statement.args...); err != nil {
			return err
		}
	}
	return nil
}

// Close saves the index, when it is saved at all and has changed, and closes it.
func (i *Index) Close() error {
	i.stopEmbedding()
	return errors.Join(i.stopSaving(), i.db.Close())
}

// Sync makes docs the ones scope holds of kind, writing only what changed.
func (i *Index) Sync(ctx context.Context, scope string, kind search.Kind, docs []Doc) error {
	i.write.Lock()
	defer i.write.Unlock()
	tx, err := i.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("index %s: %w", kind, err)
	}
	changed, err := syncDocs(ctx, tx, scope, kind, docs)
	if err == nil {
		_, err = tx.ExecContext(ctx, "INSERT OR REPLACE INTO reads (scope, kind, at) VALUES (?, ?, ?)", scope, kind, time.Now().Unix())
	}
	if err != nil {
		return fmt.Errorf("index %s: %w", kind, errors.Join(err, tx.Rollback()))
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("index %s: %w", kind, err)
	}
	i.wakeEmbedding()
	i.saveSoon(changed)
	return nil
}

func syncDocs(ctx context.Context, tx *sql.Tx, scope string, kind search.Kind, docs []Doc) (changed bool, err error) {
	type row struct {
		id     int64
		hash   string
		placed int
	}
	held := map[string]row{}
	rows, err := tx.QueryContext(ctx, "SELECT key, id, hash, placed FROM docs WHERE scope = ? AND kind = ?", scope, kind)
	if err != nil {
		return false, err
	}
	for rows.Next() {
		var key string
		var r row
		if err := rows.Scan(&key, &r.id, &r.hash, &r.placed); err != nil {
			return false, errors.Join(err, rows.Close())
		}
		held[key] = r
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return false, err
	}
	remove := func(r row) error {
		changed = true
		for _, table := range []string{"words", "parts", "spelled"} {
			if _, err := tx.ExecContext(ctx, "DELETE FROM "+table+" WHERE rowid = ?", r.id); err != nil {
				return err
			}
		}
		for part := range r.placed {
			if _, err := tx.ExecContext(ctx, "DELETE FROM near WHERE rowid = ?", r.id*maxParts+int64(part)); err != nil {
				return err
			}
		}
		_, err := tx.ExecContext(ctx, "DELETE FROM docs WHERE id = ?", r.id)
		return err
	}
	seen := map[string]bool{}
	for _, doc := range docs {
		key := doc.Hit.ID
		if key == "" || seen[key] {
			return false, fmt.Errorf("document id %q is empty or listed twice", key)
		}
		seen[key] = true
		hit, err := json.Marshal(doc.Hit)
		if err != nil {
			return false, fmt.Errorf("document %s: %w", key, err)
		}
		title, body := prose(doc.Hit.Title), prose(doc.Body)
		sum := digest(string(hit), doc.Body)
		if r, ok := held[key]; ok {
			if r.hash == sum {
				continue
			}
			if err := remove(r); err != nil {
				return false, err
			}
		}
		changed = true
		result, err := tx.ExecContext(ctx, "INSERT INTO docs (scope, kind, key, hash, text_hash, title, body, hit) VALUES (?, ?, ?, ?, ?, ?, ?, ?)",
			scope, kind, key, sum, digest(title, body), doc.Hit.Title, doc.Body, string(hit))
		if err != nil {
			return false, err
		}
		id, err := result.LastInsertId()
		if err != nil {
			return false, err
		}
		for _, insert := range []struct {
			statement string
			args      []any
		}{
			{"INSERT INTO words (rowid, title, body) VALUES (?, ?, ?)", []any{id, title, body}},
			{"INSERT INTO parts (rowid, name, body) VALUES (?, ?, ?)", []any{id, key + " " + doc.Hit.Title, doc.Body}},
			{"INSERT INTO spelled (rowid, text) VALUES (?, ?)", []any{id, title + " " + body}},
		} {
			if _, err := tx.ExecContext(ctx, insert.statement, insert.args...); err != nil {
				return false, err
			}
		}
	}
	for key, r := range held {
		if !seen[key] {
			if err := remove(r); err != nil {
				return false, err
			}
		}
	}
	return changed, nil
}

func digest(parts ...string) string {
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(sum[:])
}

var guids = regexp.MustCompile(`(?i)\b[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\b`)

// prose is text with its names split into words and its GUIDs, which identify a record and say nothing of it, left out.
func prose(text string) string {
	return strings.Join(textindex.SplitName(guids.ReplaceAllString(text, " ")), " ")
}

// Query is one search of a scope's docs of a kind. Limit <= 0 returns every match.
type Query struct {
	Scope string
	Kind  search.Kind
	Text  string
	Limit int
}

// Search returns the doc whose id the text is, then the docs holding every word of it, the last possibly unfinished, best
// first, then those holding them only as parts of words. When there are none a word no doc holds is read as the ones it
// may be a misspelling of. When none hold every word even so, it returns the ones nearest to the text: holding any of its
// words, or of their corrections when none is held, ranked by the rarest, and with an Embedder those near in meaning. A text with a % is a pattern (textindex.Text).
// Hits come with a *search.Degraded error when the ranking by meaning is not available.
func (i *Index) Search(ctx context.Context, q Query) ([]search.Hit, error) {
	if strings.ContainsRune(q.Text, textindex.Wildcard) {
		return i.searchPattern(ctx, q)
	}
	words := queryWords(q.Text)
	ids, err := i.matchEvery(ctx, q, words)
	if err != nil {
		return nil, err
	}
	var degraded error
	if len(ids) == 0 && len(words) != 0 {
		if ids, degraded, err = i.matchNearest(ctx, q, words); err != nil {
			return nil, err
		}
	}
	if q.Limit > 0 && len(ids) > q.Limit {
		ids = ids[:q.Limit]
	}
	hits, err := i.hits(ctx, ids)
	if err != nil {
		return nil, err
	}
	return hits, degraded
}

func (i *Index) matchEvery(ctx context.Context, q Query, words []string) ([]int64, error) {
	named, err := i.named(ctx, q)
	if err != nil || len(words) == 0 {
		return named, err
	}
	groups := make([][]string, len(words))
	for at, word := range words {
		groups[at] = []string{word}
	}
	whole, err := i.match(ctx, q, everyWord(groups))
	if err != nil {
		return nil, err
	}
	parts, err := i.containing(ctx, q, words)
	if err != nil {
		return nil, err
	}
	var ids []int64
	seen := map[int64]bool{}
	for _, id := range slices.Concat(named, idsOf(whole), parts) {
		if !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	return ids, nil
}

func (i *Index) matchNearest(ctx context.Context, q Query, words []string) (ids []int64, degraded, err error) {
	groups, corrected, err := i.corrected(ctx, words)
	if err != nil {
		return nil, nil, err
	}
	if corrected {
		if found, err := i.match(ctx, q, everyWord(groups)); err != nil || len(found) != 0 {
			return idsOf(found), nil, err
		}
	}
	found, err := i.match(ctx, q, anyWord(words))
	if err == nil && len(found) == 0 && corrected {
		found, err = i.match(ctx, q, anyWord(slices.Concat(groups...)))
	}
	if err != nil || i.options.Embedder == nil {
		return idsOf(found), nil, err
	}
	near, err := i.nearest(ctx, q)
	if err != nil {
		return idsOf(found), &search.Degraded{Err: err}, nil
	}
	return fuse(found, near), nil, nil
}

func (i *Index) hits(ctx context.Context, ids []int64) ([]search.Hit, error) {
	hits := make([]search.Hit, 0, len(ids))
	for _, id := range ids {
		var raw string
		var hit search.Hit
		err := i.db.QueryRowContext(ctx, "SELECT hit FROM docs WHERE id = ?", id).Scan(&raw)
		if errors.Is(err, sql.ErrNoRows) {
			continue // removed since it was found
		}
		if err == nil {
			err = json.Unmarshal([]byte(raw), &hit)
		}
		if err != nil {
			return nil, fmt.Errorf("read the full-text index: %w", err)
		}
		hits = append(hits, hit)
	}
	return hits, nil
}
