package sqlite

import (
	"context"
	"database/sql"
	"fmt"
	"slices"

	"github.com/flanksource/commons-db/db/sqlitetable"
	"github.com/flanksource/commons-db/recordstore"
)

var _ recordstore.PageReader = (*Backend)(nil)

// ReadPage reads committed rows using the file's catalog in a read transaction.
// A column declared by the reader alone is never added to the file.
func (b *Backend) ReadPage(ctx context.Context, stream string, req recordstore.PageRequest) (recordstore.Page, error) {
	reader := pageReader{database: b.database.Reader(), schema: b.schema, now: b.now, path: b.Path()}
	return reader.ReadPage(ctx, stream, req)
}

func (b *pageReader) ReadPage(ctx context.Context, stream string, req recordstore.PageRequest) (recordstore.Page, error) {
	if err := recordstore.ValidateStream(stream); err != nil {
		return recordstore.Page{}, err
	}
	if err := req.Validate(); err != nil {
		return recordstore.Page{}, err
	}
	tx, err := b.database.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return recordstore.Page{}, fmt.Errorf("stream %q: begin page: %w", stream, err)
	}
	defer func() { _ = tx.Rollback() }()
	meta, err := readMeta(ctx, tx, stream, b.now())
	if err != nil {
		return recordstore.Page{}, err
	}
	if err := req.CheckRetention(meta); err != nil {
		return recordstore.Page{}, err
	}
	table, err := b.pageTable(ctx, tx, meta.Kind)
	if err != nil {
		return recordstore.Page{}, err
	}
	rows, err := pageRows(ctx, tx, table, stream, req)
	if err != nil {
		return recordstore.Page{}, err
	}
	return recordstore.Page{Meta: meta, Rows: rows}, nil
}

func (b *pageReader) pageTable(ctx context.Context, tx *sql.Tx, kind string) (sqlitetable.Table, error) {
	schema, err := recordstore.ResolveKind(b.schema, kind)
	if err != nil {
		return sqlitetable.Table{}, err
	}
	table, err := newKindTable(schema)
	if err != nil {
		return sqlitetable.Table{}, err
	}
	adopted, _, err := readTableTx(ctx, tx, kind, table, b.path)
	if err != nil {
		return sqlitetable.Table{}, err
	}
	if adopted.Name == "" {
		return sqlitetable.Table{}, fmt.Errorf("kind %q has streams but no table in %s", kind, b.path)
	}
	return adopted.Table, nil
}

func pageRows(ctx context.Context, tx *sql.Tx, table sqlitetable.Table, stream string, req recordstore.PageRequest) ([]recordstore.SequencedRow, error) {
	streamID, err := table.Physical(streamColumn)
	if err != nil {
		return nil, err
	}
	seqCol, err := table.Physical(seqColumn)
	if err != nil {
		return nil, err
	}
	bound, operator, direction := int64(0), ">", "DESC"
	switch {
	case req.AfterSeq != nil:
		bound, direction = *req.AfterSeq, "ASC"
	case req.BeforeSeq != nil:
		bound, operator = *req.BeforeSeq, "<"
	}
	statement := table.Select() + fmt.Sprintf(` WHERE %s = ? AND %s %s ? ORDER BY %s %s LIMIT ?`, streamID, seqCol, operator, seqCol, direction)
	rows, err := scanRowsPage(ctx, tx, table, statement, stream, bound, req.Limit)
	if err != nil {
		return nil, err
	}
	if req.AfterSeq == nil {
		slices.Reverse(rows)
	}
	page := make([]recordstore.SequencedRow, 0, len(rows))
	for _, row := range rows {
		seq, ok := row[seqColumn].(int64)
		if !ok {
			return nil, fmt.Errorf("stream %q: seq %v is not an integer", stream, row[seqColumn])
		}
		delete(row, seqColumn)
		delete(row, streamColumn)
		page = append(page, recordstore.SequencedRow{Seq: seq, Row: row})
	}
	return page, nil
}
