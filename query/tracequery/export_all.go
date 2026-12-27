package tracequery

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"strconv"
	"time"

	"github.com/flanksource/clicky/api"
	"github.com/flanksource/clicky/formatters"
	_ "modernc.org/sqlite"
)

type summaryRows struct {
	*sql.Rows
	current Summary
	err     error
}

func (r *summaryRows) Columns() []api.ColumnDef {
	cols := make([]api.ColumnDef, len(searchColumns))
	for i, c := range searchColumns {
		cols[i] = api.ColumnDef{Name: c.Name, Label: c.Name}
	}
	return cols
}
func (r *summaryRows) Row() map[string]any { return searchRow(r.current) }
func (r *summaryRows) Err() error          { return errors.Join(r.err, r.Rows.Err()) }
func (r *summaryRows) Next() bool {
	if !r.Rows.Next() {
		return false
	}
	var data []byte
	if r.err = r.Scan(&data); r.err != nil {
		return false
	}
	r.current = Summary{}
	r.err = json.Unmarshal(data, &r.current)
	return r.err == nil
}

func (s Service) collect(ctx context.Context, r Request, emit func(Summary, time.Time) error) error {
	if s.Read != nil {
		r.all = true
		result, err := s.searchWindow(ctx, r)
		if err != nil {
			return err
		}
		for _, row := range result.Traces {
			if err := emit(row, row.StartedAt); err != nil {
				return err
			}
		}
		return nil
	}
	source, err := s.source(ctx, r)
	if err != nil {
		return err
	}
	scan, err := source.snapshot(r)
	if err != nil {
		return err
	}
	for p := (position{seen: map[string]bool{}}); !p.done; p.pending = nil {
		if err := scan.discover(&p); err != nil {
			return err
		}
		ids, err := scan.eligible(p.pending, r.MinSpans)
		if err != nil {
			return err
		}
		err = scan.each(ids, func(t TraceSummary, at time.Time) error {
			if t.SpanCount < r.MinSpans {
				return nil
			}
			return emit(t.Summary(), at)
		})
		if err != nil {
			return err
		}
	}
	return nil
}

func (s Service) exportAll(ctx context.Context, w http.ResponseWriter, r Request, format string) error {
	if err := r.validate(); err != nil {
		return err
	}
	now := time.Now()
	var err error
	if r.AsOf != "" {
		now, err = time.Parse(time.RFC3339Nano, r.AsOf)
		if err != nil {
			return err
		}
	}
	if r, err = r.window(now); err != nil {
		return err
	}
	// A private temporary database gives the ordered export a disk-backed index.
	db, err := sql.Open("sqlite", "")
	if err != nil {
		return err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err = tx.ExecContext(ctx, "CREATE TABLE traces (started INTEGER, id TEXT, data BLOB, PRIMARY KEY(started DESC,id)) WITHOUT ROWID"); err != nil {
		return err
	}
	stmt, err := tx.PrepareContext(ctx, "INSERT INTO traces VALUES(?,?,?)")
	if err != nil {
		return err
	}
	defer stmt.Close()
	err = s.collect(ctx, r, func(t Summary, at time.Time) error {
		data, err := json.Marshal(t)
		if err != nil {
			return err
		}
		_, err = stmt.ExecContext(ctx, at.UnixNano(), t.TraceID, data)
		return err
	})
	if err != nil {
		return err
	}
	rows, err := tx.QueryContext(ctx, "SELECT data FROM traces ORDER BY started DESC,id")
	if err != nil {
		return err
	}
	defer rows.Close()
	return renderDownload(ctx, w, &summaryRows{Rows: rows}, format)
}

func renderDownload(ctx context.Context, w http.ResponseWriter, rows *summaryRows, format string) error {
	file, err := os.CreateTemp("", "traces-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	defer file.Close()
	if format == "json" {
		err = writeSummaries(file, rows)
	} else {
		_, err = formatters.WriteTableStream(ctx, file, rows, formatters.StreamOptions{Format: format})
	}
	if err != nil {
		return err
	}
	size, err := file.Seek(0, io.SeekCurrent)
	if err != nil {
		return err
	}
	if _, err = file.Seek(0, io.SeekStart); err != nil {
		return err
	}
	downloadHeaders(w, searchExportFormats[format], "traces")
	w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
	if _, err = io.Copy(w, file); err != nil {
		panic(http.ErrAbortHandler)
	}
	return nil
}

func writeSummaries(w io.Writer, rows *summaryRows) error {
	if _, err := io.WriteString(w, "["); err != nil {
		return err
	}
	enc := json.NewEncoder(w)
	first := true
	for rows.Next() {
		if !first {
			if _, err := io.WriteString(w, ","); err != nil {
				return err
			}
		}
		first = false
		if err := enc.Encode(rows.current); err != nil {
			return err
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	_, err := io.WriteString(w, "]")
	return err
}

func writeLoaded(w http.ResponseWriter, r *http.Request) {
	name := r.URL.Query().Get(exportParam)
	if _, ok := searchExportFormats[name]; !ok {
		http.Error(w, "invalid export format", 400)
		return
	}
	var result SearchResult
	if err := json.NewDecoder(r.Body).Decode(&result.Traces); err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	writeSearchExport(w, result, name)
}
