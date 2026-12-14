package sqlitetier

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"

	"github.com/flanksource/commons-db/db/sqlitetable"
	"github.com/flanksource/commons-db/query"
	"github.com/flanksource/commons-db/recordstore"
	"github.com/flanksource/commons-db/recordstore/chunklog"
	"github.com/flanksource/commons-db/sqlite"
)

// Reserved columns every kind table begins with, in this order.
const (
	StreamColumn = "stream"
	GseqColumn   = "gseq"
	TSColumn     = "chunk_ts"
	NodeColumn   = "chunk_node"
	SeqColumn    = "chunk_seq"
)

var reservedColumns = []query.ColumnDef{
	{Name: StreamColumn, Type: query.ColumnTypeString},
	{Name: GseqColumn, Type: query.ColumnTypeNumber},
	{Name: TSColumn, Type: query.ColumnTypeDateTime},
	{Name: NodeColumn, Type: query.ColumnTypeString},
	{Name: SeqColumn, Type: query.ColumnTypeNumber},
}

// ReservedNames are the reserved columns' names.
func ReservedNames() []string {
	names := make([]string, len(reservedColumns))
	for index, column := range reservedColumns {
		names[index] = column.Name
	}
	return names
}

// TableName is the table a kind's rows are stored in; the view named kind
// reads it under the declared column names.
func TableName(kind string) string { return "records_" + kind }

const catalogSchema = `CREATE TABLE IF NOT EXISTS chunklog_tables (kind TEXT PRIMARY KEY, columns TEXT NOT NULL, stored TEXT NOT NULL)`

// kindTable is a kind's table as a partition db declares it.
type kindTable struct{ sqlitetable.Table }

func newKindTable(schema recordstore.KindSchema) (kindTable, error) {
	for _, column := range schema.Columns {
		if slices.Contains(ReservedNames(), column.Name) {
			return kindTable{}, fmt.Errorf("kind %q declares %q, which the sqlite tier reserves", schema.Kind, column.Name)
		}
	}
	return kindTable{sqlitetable.Table{
		Name:       TableName(schema.Kind),
		Columns:    append(slices.Clone(reservedColumns), schema.Columns...),
		Reserved:   ReservedNames(),
		PrimaryKey: []string{StreamColumn, NodeColumn, SeqColumn},
		Compressed: slices.Clone(schema.Options.Compressed),
	}}, nil
}

// ensure creates the table in db, or adopts the physical names it was created
// with. A table created from other columns is refused: its rows would read
// as something else.
func (t kindTable) ensure(ctx context.Context, db *sql.DB, kind string) (kindTable, error) {
	if _, err := db.ExecContext(ctx, catalogSchema); err != nil {
		return t, err
	}
	shape := make([]string, len(t.Columns))
	for index, column := range t.Columns {
		shape[index] = column.Name + ":" + string(column.Type) + ":" + fmt.Sprint(slices.Contains(t.Compressed, column.Name))
	}
	declared, err := json.Marshal(shape)
	if err != nil {
		return t, err
	}
	var columns, stored string
	err = db.QueryRowContext(ctx, `SELECT columns, stored FROM chunklog_tables WHERE kind = ?`, kind).Scan(&columns, &stored)
	if err == nil {
		if columns != string(declared) {
			return t, fmt.Errorf("kind %q table was built from columns %s, now %s", kind, columns, declared)
		}
		return t, json.Unmarshal([]byte(stored), &t.StoredAs)
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return t, err
	}
	if t.Table, err = t.Create(ctx, db); err != nil {
		return t, err
	}
	if _, err := db.ExecContext(ctx, fmt.Sprintf(`CREATE VIEW %s AS %s`, sqlitetable.QuoteIdentifier(kind), t.Select())); err != nil {
		return t, fmt.Errorf("kind %q view: %w", kind, err)
	}
	physical, err := json.Marshal(t.StoredAs)
	if err != nil {
		return t, err
	}
	_, err = db.ExecContext(ctx, `INSERT INTO chunklog_tables (kind, columns, stored) VALUES (?, ?, ?)`, kind, string(declared), string(physical))
	return t, err
}

// record is one row as a partition table stores it.
func record(ref chunklog.StreamRef, row chunklog.Row, data map[string]any) query.Row {
	out := make(query.Row, len(data)+len(reservedColumns))
	for key, value := range data {
		out[key] = chunklog.CELValue(value)
	}
	out[StreamColumn], out[GseqColumn], out[TSColumn] = ref.Stream, row.Seq.Global, row.TS
	out[NodeColumn], out[SeqColumn] = row.Seq.Node, row.Seq.Local
	return out
}

// build appends rows to the partition db at from (none for a new one) and
// returns a compacted copy written to a new file under dir.
func build(ctx context.Context, dir, from string, table kindTable, kind string, rows []query.Row) (string, error) {
	work, err := os.CreateTemp(dir, "partition-*.db")
	if err != nil {
		return "", err
	}
	defer func() { _ = os.Remove(work.Name()) }()
	if err := work.Close(); err != nil {
		return "", err
	}
	if from != "" {
		if err := os.Rename(from, work.Name()); err != nil {
			return "", err
		}
	}
	out := work.Name() + ".sealed"
	db, err := sql.Open("sqlite", sqlite.FileURI(work.Name()))
	if err != nil {
		return "", err
	}
	db.SetMaxOpenConns(1)
	err = appendRows(ctx, db, table, kind, rows)
	if err == nil {
		_, err = db.ExecContext(ctx, `VACUUM INTO ?`, out)
	}
	if err = errors.Join(err, db.Close()); err != nil {
		return "", errors.Join(fmt.Errorf("build partition of kind %q: %w", kind, err), removeIfExists(out))
	}
	return out, nil
}

func appendRows(ctx context.Context, db *sql.DB, table kindTable, kind string, rows []query.Row) error {
	table, err := table.ensure(ctx, db, kind)
	if err != nil {
		return err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	if err := table.Insert(ctx, tx, rows); err != nil {
		return errors.Join(err, tx.Rollback())
	}
	return tx.Commit()
}

// download writes the object at key to a new file under dir.
func download(ctx context.Context, store chunklog.Store, dir, key string) (string, error) {
	body, err := store.Get(ctx, key)
	if err != nil {
		return "", err
	}
	defer func() { _ = body.Close() }()
	file, err := os.CreateTemp(dir, "download-*.db")
	if err != nil {
		return "", err
	}
	_, err = io.Copy(file, body)
	if err = errors.Join(err, file.Close()); err != nil {
		return "", errors.Join(fmt.Errorf("download %s: %w", key, err), os.Remove(file.Name()))
	}
	return file.Name(), nil
}

func removeIfExists(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// upload puts the file at path under key and removes the file.
func upload(ctx context.Context, store chunklog.Store, path, key string) error {
	file, err := os.Open(filepath.Clean(path))
	if err != nil {
		return err
	}
	err = store.Put(ctx, key, file)
	return errors.Join(err, file.Close(), os.Remove(path))
}
