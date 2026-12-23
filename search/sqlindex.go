package search

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/flanksource/clicky/cache"
	"github.com/flanksource/clicky/cache/collection/textindex"
	"github.com/flanksource/clicky/cache/memory"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/flanksource/commons-db/query"
)

// SQLIndex is a textindex.Adapter that searches the source database, for a collection that holds only part of a
// scope. A pattern is matched with LIKE in Columns, which scans what Base selects.
//
// SQL cannot split names into words, so text without a wildcard departs from textindex.Text: it is matched as the
// start of one of Prefixes, and not supported without any.
type SQLIndex struct {
	// Base is the scope's rows: a table with its joins and conditions, each id once, without a projection, order or
	// limit.
	Base func(ctx context.Context, scope string) (*gorm.DB, error)
	// ID is the SQL expression of a record's id, as text.
	ID      string
	Columns []SQLColumn
	// Prefixes are the SQL expressions a text without a wildcard may begin. They are compared as they are, in their
	// own collation, so that an index of a column serves its search.
	Prefixes []string
	// TTL keeps the ids of a search in this process, so that repeating it does not reach the database; 0 keeps none.
	TTL time.Duration
	// Filters are the SQL expressions of the collection's indexes a query may filter by.
	Filters map[string]string
}

// SQLColumn is one searched SQL text expression; a match on Title columns alone ranks first.
type SQLColumn struct {
	Expr  string
	Title bool
}

func (s SQLIndex) Open(scope string) (textindex.Searcher, error) {
	if s.Base == nil || s.ID == "" || len(s.Columns) == 0 {
		return nil, fmt.Errorf("SQL text index needs a base query, an id and a column")
	}
	searcher := sqlSearcher{SQLIndex: s, scope: scope}
	if s.TTL <= 0 {
		return searcher, nil
	}
	found, err := memory.NewCache[textindex.Result](memory.Options{MaxEntries: maxCachedSearches})
	if err != nil {
		return nil, fmt.Errorf("SQL text index: %w", err)
	}
	return cachedSearcher{sqlSearcher: searcher, found: found}, nil
}

const maxCachedSearches = 1000

// cachedSearcher answers a repeated search from memory. A failed one is not kept.
type cachedSearcher struct {
	sqlSearcher
	found *memory.Cache[textindex.Result]
}

func (s cachedSearcher) Search(ctx context.Context, q textindex.Query) (textindex.Result, error) {
	key, err := json.Marshal([]any{q.Text.String(), q.Filters, q.Limit})
	if err != nil {
		return textindex.Result{}, fmt.Errorf("SQL text index: %w", err)
	}
	result, err := s.found.Get(ctx, string(key))
	if errors.Is(err, cache.ErrKeyNotFound) {
		if result, err = s.sqlSearcher.Search(ctx, q); err == nil {
			err = s.found.Set(ctx, string(key), result, s.TTL)
		}
	}
	if err != nil {
		return textindex.Result{}, err
	}
	result.IDs = slices.Clone(result.IDs)
	return result, nil
}

type sqlSearcher struct {
	SQLIndex
	scope string
}

func (s sqlSearcher) Supports(q textindex.Query) bool {
	return q.Text.IsPattern() || len(s.Prefixes) != 0 && !q.Text.IsApproximate()
}

func (s sqlSearcher) Search(ctx context.Context, q textindex.Query) (textindex.Result, error) {
	if q.Text.IsZero() {
		return textindex.Result{}, nil
	}
	db, err := s.Base(ctx, s.scope)
	if err != nil {
		return textindex.Result{}, err
	}
	dialect := db.Name()
	var titles, all []string
	for _, column := range s.Columns {
		all = append(all, column.Expr)
		if column.Title {
			titles = append(titles, column.Expr)
		}
	}
	db = db.WithContext(ctx).Where(s.matches(q.Text, all, dialect))
	for name, patterns := range q.Filters {
		column, ok := s.Filters[name]
		if !ok {
			return textindex.Result{}, fmt.Errorf("SQL text index has no column for filter %q", name)
		}
		if filter := filterPredicate(column, patterns, dialect); filter.SQL != "" {
			db = db.Where(filter)
		}
	}
	db = db.Select(s.ID).Clauses(clause.OrderBy{Expression: s.order(q.Text, titles, dialect)})
	if q.Limit > 0 {
		db = db.Limit(q.Limit + 1)
	}
	var ids []string
	if err := db.Scan(&ids).Error; err != nil {
		return textindex.Result{}, fmt.Errorf("search text in the database: %w", err)
	}
	out := textindex.Result{IDs: ids, Total: len(ids)}
	if q.Limit > 0 && len(ids) > q.Limit {
		out.IDs, out.More = ids[:q.Limit], true
	}
	return out, nil
}

// order is textindex.Text.Compare of a pattern, and by title for a prefix: by code point, which SQL Server's linguistic collations do not sort by.
func (s sqlSearcher) order(text textindex.Text, titles []string, dialect string) clause.Expr {
	collate := ""
	if dialect == "sqlserver" {
		collate = " COLLATE Latin1_General_BIN2"
	}
	if len(titles) == 0 {
		return clause.Expr{SQL: s.ID + collate}
	}
	var order []string
	var vars []any
	if text.IsPattern() {
		tier := s.matches(text, titles, dialect)
		order, vars = append(order, "CASE WHEN "+tier.SQL+" THEN 0 ELSE 1 END"), tier.Vars
	}
	for _, title := range titles {
		order = append(order, "LOWER("+title+")"+collate)
	}
	return clause.Expr{SQL: strings.Join(append(order, s.ID+collate), ", "), Vars: vars}
}

// matches admits a pattern in any one of columns, or a text without a wildcard beginning any one of Prefixes.
func (s sqlSearcher) matches(text textindex.Text, columns []string, dialect string) clause.Expr {
	if !text.IsPattern() {
		var likes []clause.Expr
		for _, column := range s.Prefixes {
			likes = append(likes, clause.Expr{SQL: column + " LIKE ? ESCAPE '!'", Vars: []any{escapeLike(text.String(), dialect) + "%"}})
		}
		return joinExpr(" OR ", likes)
	}
	segments := text.Segments()
	for i, segment := range segments {
		segments[i] = escapeLike(segment, dialect)
	}
	return likeAny(columns, "%"+strings.Join(segments, "%")+"%")
}

func likeAny(columns []string, patterns ...string) clause.Expr {
	var likes []clause.Expr
	for _, column := range columns {
		for _, pattern := range patterns {
			likes = append(likes, clause.Expr{SQL: "LOWER(" + column + ") LIKE ? ESCAPE '!'", Vars: []any{pattern}})
		}
	}
	return joinExpr(" OR ", likes)
}

// filterPredicate reads patterns as a collection filter does: `!` excludes, `*` globs, any inclusion admits.
func filterPredicate(column string, patterns []string, dialect string) clause.Expr {
	var includes, conditions []clause.Expr
	for _, raw := range patterns {
		bare, excluded := strings.CutPrefix(raw, "!")
		match := globPredicate(column, query.ParseMatchPattern(bare), dialect)
		if excluded {
			conditions = append(conditions, clause.Expr{SQL: "(" + column + " IS NULL OR NOT " + match.SQL + ")", Vars: match.Vars})
		} else {
			includes = append(includes, match)
		}
	}
	if len(includes) != 0 {
		conditions = append(conditions, joinExpr(" OR ", includes))
	}
	if len(conditions) == 0 {
		return clause.Expr{}
	}
	return joinExpr(" AND ", conditions)
}

func globPredicate(column string, pattern query.MatchPattern, dialect string) clause.Expr {
	text := escapeLike(strings.ToLower(pattern.Text), dialect)
	switch pattern.Mode {
	case query.MatchAny:
		return clause.Expr{SQL: "(1 = 1)"}
	case query.MatchPrefix:
		return likeAny([]string{column}, text+"%")
	case query.MatchSuffix:
		return likeAny([]string{column}, "%"+text)
	case query.MatchContains:
		return likeAny([]string{column}, "%"+text+"%")
	}
	return clause.Expr{SQL: "(LOWER(" + column + ") = ?)", Vars: []any{strings.ToLower(pattern.Text)}}
}

func joinExpr(separator string, parts []clause.Expr) clause.Expr {
	sql := make([]string, len(parts))
	var vars []any
	for i, part := range parts {
		sql[i], vars = part.SQL, slices.Concat(vars, part.Vars)
	}
	return clause.Expr{SQL: "(" + strings.Join(sql, separator) + ")", Vars: vars}
}

func escapeLike(text, dialect string) string {
	specials := []string{"!", "!!", "%", "!%", "_", "!_"}
	if dialect == "sqlserver" {
		specials = append(specials, "[", "![")
	}
	return strings.NewReplacer(specials...).Replace(text)
}
