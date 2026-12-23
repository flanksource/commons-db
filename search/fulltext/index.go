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
	"strings"
	"sync"

	"github.com/flanksource/clicky/cache/collection/textindex"
	_ "modernc.org/sqlite" // registers the "sqlite" driver

	"github.com/flanksource/commons-db/search"
)

// Doc is one searchable record: what finding it shows, whose Title counts more, and the prose behind it.
type Doc struct {
	Hit  search.Hit
	Body string
}

type Options struct {
	// VectorPath is a file, created with its folder, that keeps the vectors for the next process; several processes
	// may share it. Empty keeps them in memory, where the docs always are.
	VectorPath string
	// Embedder adds a ranking by meaning; nil ranks by words alone.
	Embedder Embedder
	// OnError is told of a failure no search returns.
	OnError func(error)
}

// Index holds the docs of many scopes, such as environments, each by kind. It is safe for concurrent use.
type Index struct {
	db      *sql.DB
	options Options
	write   sync.Mutex

	mu     sync.Mutex
	loads  map[string]*load
	vector vectors
}

const schema = `
CREATE TABLE docs (id INTEGER PRIMARY KEY, scope TEXT NOT NULL, kind TEXT NOT NULL, key TEXT NOT NULL, hash TEXT NOT NULL,
	text_hash TEXT NOT NULL, title TEXT NOT NULL, body TEXT NOT NULL, hit TEXT NOT NULL, UNIQUE (scope, kind, key));
CREATE VIRTUAL TABLE words USING fts5(title, body, content='', contentless_delete=1, tokenize='porter unicode61 remove_diacritics 2');
CREATE TABLE IF NOT EXISTS kept.vectors (model TEXT NOT NULL, text_hash TEXT NOT NULL, part INTEGER NOT NULL, vector BLOB NOT NULL,
	used INTEGER NOT NULL, PRIMARY KEY (model, text_hash, part)) WITHOUT ROWID;`

func Open(options Options) (*Index, error) {
	db, err := openDatabase(options.VectorPath)
	if err != nil {
		return nil, fmt.Errorf("open full-text index: %w", err)
	}
	index := &Index{db: db, options: options, loads: map[string]*load{}}
	if options.Embedder != nil {
		index.startEmbedding()
	}
	return index, nil
}

func openDatabase(vectorPath string) (*sql.DB, error) {
	if vectorPath != "" {
		if err := os.MkdirAll(filepath.Dir(vectorPath), 0o700); err != nil {
			return nil, err
		}
	}
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1) // each connection would be a database of its own
	for _, statement := range []struct {
		text string
		args []any
	}{
		{text: "PRAGMA busy_timeout = 10000"},
		{text: "ATTACH DATABASE ? AS kept", args: []any{cmp.Or(vectorPath, ":memory:")}},
		{text: "PRAGMA kept.journal_mode = WAL"},
		{text: "PRAGMA kept.synchronous = NORMAL"},
		{text: schema},
	} {
		if _, err := db.Exec(statement.text, statement.args...); err != nil {
			return nil, errors.Join(fmt.Errorf("vectors in %q: %w", vectorPath, err), db.Close())
		}
	}
	return db, nil
}

func (i *Index) Close() error {
	i.stopEmbedding()
	return i.db.Close()
}

// Sync makes docs the ones scope holds of kind, writing only what changed.
func (i *Index) Sync(ctx context.Context, scope string, kind search.Kind, docs []Doc) error {
	i.write.Lock()
	defer i.write.Unlock()
	tx, err := i.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("index %s: %w", kind, err)
	}
	if err := syncDocs(ctx, tx, scope, kind, docs); err != nil {
		return fmt.Errorf("index %s: %w", kind, errors.Join(err, tx.Rollback()))
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("index %s: %w", kind, err)
	}
	i.wakeEmbedding()
	return nil
}

func syncDocs(ctx context.Context, tx *sql.Tx, scope string, kind search.Kind, docs []Doc) error {
	type row struct {
		id   int64
		hash string
	}
	held := map[string]row{}
	rows, err := tx.QueryContext(ctx, "SELECT key, id, hash FROM docs WHERE scope = ? AND kind = ?", scope, kind)
	if err != nil {
		return err
	}
	for rows.Next() {
		var key string
		var r row
		if err := rows.Scan(&key, &r.id, &r.hash); err != nil {
			return errors.Join(err, rows.Close())
		}
		held[key] = r
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}
	remove := func(r row) error {
		if _, err := tx.ExecContext(ctx, "DELETE FROM words WHERE rowid = ?", r.id); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, "DELETE FROM docs WHERE id = ?", r.id)
		return err
	}
	seen := map[string]bool{}
	for _, doc := range docs {
		key := doc.Hit.ID
		if key == "" || seen[key] {
			return fmt.Errorf("document id %q is empty or listed twice", key)
		}
		seen[key] = true
		hit, err := json.Marshal(doc.Hit)
		if err != nil {
			return fmt.Errorf("document %s: %w", key, err)
		}
		title, body := prose(doc.Hit.Title), prose(doc.Body)
		sum := digest(string(hit), doc.Body)
		if r, ok := held[key]; ok {
			if r.hash == sum {
				continue
			}
			if err := remove(r); err != nil {
				return err
			}
		}
		result, err := tx.ExecContext(ctx, "INSERT INTO docs (scope, kind, key, hash, text_hash, title, body, hit) VALUES (?, ?, ?, ?, ?, ?, ?, ?)",
			scope, kind, key, sum, digest(title, body), doc.Hit.Title, doc.Body, string(hit))
		if err != nil {
			return err
		}
		id, err := result.LastInsertId()
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO words (rowid, title, body) VALUES (?, ?, ?)", id, title, body); err != nil {
			return err
		}
	}
	for key, r := range held {
		if !seen[key] {
			if err := remove(r); err != nil {
				return err
			}
		}
	}
	return nil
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

// Search returns the docs holding every word of the text, the last possibly unfinished, best first. When none does it
// returns the ones nearest to it: holding any of its words, ranked by the rarest, and with an Embedder those near in
// meaning. A text with a % is a pattern (textindex.Text). Hits come with a *search.Degraded error when the ranking by
// meaning is not available.
func (i *Index) Search(ctx context.Context, q Query) ([]search.Hit, error) {
	if strings.ContainsRune(q.Text, textindex.Wildcard) {
		return i.searchPattern(ctx, q)
	}
	words := queryWords(q.Text)
	if len(words) == 0 {
		return []search.Hit{}, nil
	}
	quoted := make([]string, len(words))
	for at, word := range words {
		quoted[at] = `"` + word + `"`
	}
	ids, err := i.match(ctx, q, strings.Join(quoted, " AND ")+"*")
	if err != nil {
		return nil, err
	}
	var degraded error
	if len(ids) == 0 {
		if ids, err = i.match(ctx, q, strings.Join(quoted, " OR ")); err != nil {
			return nil, err
		}
		if i.options.Embedder != nil {
			near, err := i.nearest(ctx, q)
			if err != nil {
				degraded = &search.Degraded{Err: err}
			} else {
				ids = fuse(ids, near)
			}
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

// maxWords bounds what a pasted text searches for.
const maxWords = 100

func queryWords(text string) []string {
	var words []string
	seen := map[string]bool{}
	for word := range strings.FieldsSeq(prose(text)) {
		if !seen[word] && len(words) < maxWords {
			seen[word] = true
			words = append(words, word)
		}
	}
	return words
}

// titleWeight is how much more a word in the title counts than one in the body.
const titleWeight = 2.0

func (i *Index) match(ctx context.Context, q Query, expression string) ([]int64, error) {
	rows, err := i.db.QueryContext(ctx, `SELECT docs.id FROM words JOIN docs ON docs.id = words.rowid
		WHERE words MATCH ? AND docs.scope = ? AND docs.kind = ? ORDER BY bm25(words, ?, 1.0), docs.key`, expression, q.Scope, q.Kind, titleWeight)
	if err != nil {
		return nil, fmt.Errorf("search the full-text index: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("read the full-text index: %w", err)
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func (i *Index) searchPattern(ctx context.Context, q Query) ([]search.Hit, error) {
	pattern := textindex.Parse(q.Text)
	rows, err := i.db.QueryContext(ctx, "SELECT hit, body FROM docs WHERE scope = ? AND kind = ? ORDER BY key", q.Scope, q.Kind)
	if err != nil {
		return nil, fmt.Errorf("search the full-text index: %w", err)
	}
	defer func() { _ = rows.Close() }()
	hits := []search.Hit{}
	for rows.Next() && (q.Limit <= 0 || len(hits) < q.Limit) {
		var raw, body string
		var hit search.Hit
		if err := rows.Scan(&raw, &body); err != nil {
			return nil, fmt.Errorf("read the full-text index: %w", err)
		}
		if err := json.Unmarshal([]byte(raw), &hit); err != nil {
			return nil, fmt.Errorf("read the full-text index: %w", err)
		}
		if pattern.Match(textindex.Doc{Fields: []textindex.Field{{Text: hit.ID}, {Text: hit.Title}, {Text: body}}}) {
			hits = append(hits, hit)
		}
	}
	return hits, rows.Err()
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
