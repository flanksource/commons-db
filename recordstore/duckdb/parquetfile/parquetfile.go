// Package parquetfile writes and reads record rows as parquet files through
// DuckDB, laid out as the arrow-go codec in recordstore/parquet lays them out,
// so either reads what the other wrote.
//
// Each top-level key of the rows is a nullable VARCHAR, BOOLEAN, BIGINT or
// DOUBLE column, as its values allow. A nested value, a column mixing types,
// or a number whose text no BIGINT or DOUBLE reproduces is kept as its JSON
// text in a VARCHAR column that the file's recordstore.json key-value metadata
// names, and decoded back, so a row reads back as it was written. Numbers come
// back as json.Number. Column chunks are zstd-compressed.
package parquetfile

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/duckdb/duckdb-go/v2"

	"github.com/flanksource/commons-db/recordstore"
)

const (
	// SeqColumn holds a sealed stream row's seq, ahead of the row's columns.
	SeqColumn = "seq"

	// JSONMetadata is the key-value metadata naming the JSON text columns.
	JSONMetadata = "recordstore.json"

	// rowGroupRows is how many rows one row group holds.
	rowGroupRows = 64 << 10

	// emptyColumn is the one column of a file that holds no column, which
	// DuckDB cannot create.
	emptyColumn = "recordstore_empty"
)

// Write writes rows as one parquet file at path. With seqs, a seq column
// leads the columns, holding each row's seq, and an explicit null is kept
// apart from an absent value.
func Write(ctx context.Context, path string, rows []recordstore.Row, seqs []int64) error {
	sealed := seqs != nil
	found := columns{types: map[string]columnType{}, keepNulls: sealed}
	for _, row := range rows {
		found.add(row)
	}
	names := found.names()
	return withConn(ctx, func(conn *sql.Conn) error {
		if _, err := conn.ExecContext(ctx, createTable(sealed, names, found.types)); err != nil {
			return fmt.Errorf("create parquet staging table: %w", err)
		}
		if err := appendRows(conn, rows, seqs, names, found.types); err != nil {
			return err
		}
		copyTo := fmt.Sprintf("COPY records TO %s (FORMAT parquet, COMPRESSION zstd, ROW_GROUP_SIZE %d", literal(path), rowGroupRows)
		if jsonNames := found.jsonNames(); jsonNames != "" {
			copyTo += fmt.Sprintf(", KV_METADATA {%s: %s}", literal(JSONMetadata), literal(jsonNames))
		}
		if _, err := conn.ExecContext(ctx, copyTo+")"); err != nil {
			return fmt.Errorf("write parquet %s: %w", path, err)
		}
		return nil
	})
}

func createTable(sealed bool, names []string, types map[string]columnType) string {
	var definitions []string
	if sealed {
		definitions = append(definitions, quote(SeqColumn)+" BIGINT NOT NULL")
	}
	for _, name := range names {
		definitions = append(definitions, quote(name)+" "+sqlTypes[types[name]])
	}
	if len(definitions) == 0 {
		definitions = append(definitions, quote(emptyColumn)+" BOOLEAN")
	}
	return "CREATE TABLE records (" + strings.Join(definitions, ", ") + ")"
}

func appendRows(conn *sql.Conn, rows []recordstore.Row, seqs []int64, names []string, types map[string]columnType) error {
	return conn.Raw(func(raw any) error {
		appender, err := duckdb.NewAppenderFromConn(raw.(driver.Conn), "", "records")
		if err != nil {
			return fmt.Errorf("open parquet appender: %w", err)
		}
		values := make([]driver.Value, 0, len(names)+1)
		for index, row := range rows {
			values = values[:0]
			if seqs != nil {
				values = append(values, seqs[index])
			}
			for _, name := range names {
				value, present := row[name]
				converted, err := cell(types[name], value, present)
				if err != nil {
					return errors.Join(fmt.Errorf("row %d column %q: %w", index, name, err), appender.Close())
				}
				values = append(values, converted)
			}
			if err := appender.AppendRow(values...); err != nil {
				return errors.Join(fmt.Errorf("row %d: %w", index, err), appender.Close())
			}
		}
		return appender.Close()
	})
}

// Read calls fn with each row of the parquet file at path in order. With
// sealed, the file's first column is the seq column, handed to fn apart from
// the row; otherwise seq is zero.
func Read(ctx context.Context, path string, sealed bool, fn func(seq int64, row recordstore.Row) error) error {
	return withConn(ctx, func(conn *sql.Conn) error {
		jsonColumns, err := jsonColumnsOf(ctx, conn, path)
		if err != nil {
			return err
		}
		rows, err := conn.QueryContext(ctx, "SELECT * FROM read_parquet("+literal(path)+")")
		if err != nil {
			return fmt.Errorf("read parquet %s: %w", path, err)
		}
		defer func() { _ = rows.Close() }()
		names, err := rows.Columns()
		if err != nil {
			return err
		}
		if sealed && (len(names) == 0 || names[0] != SeqColumn) {
			return fmt.Errorf("read parquet %s: a sealed file leads with a %q column, found %v", path, SeqColumn, names)
		}
		values := make([]any, len(names))
		pointers := make([]any, len(names))
		for index := range values {
			pointers[index] = &values[index]
		}
		for rows.Next() {
			if err := rows.Scan(pointers...); err != nil {
				return fmt.Errorf("read parquet %s: %w", path, err)
			}
			seq, row, err := decodeRow(names, values, sealed, jsonColumns)
			if err != nil {
				return fmt.Errorf("read parquet %s: %w", path, err)
			}
			if err := fn(seq, row); err != nil {
				return err
			}
		}
		return rows.Err()
	})
}

func decodeRow(names []string, values []any, sealed bool, jsonColumns map[string]bool) (int64, recordstore.Row, error) {
	var seq int64
	row := recordstore.Row{}
	for index, name := range names {
		if sealed && index == 0 {
			whole, ok := values[0].(int64)
			if !ok {
				return 0, nil, fmt.Errorf("seq column holds %T, not a BIGINT", values[0])
			}
			seq = whole
			continue
		}
		if name == emptyColumn {
			continue
		}
		value, present, err := valueOf(values[index], jsonColumns[name])
		if err != nil {
			return 0, nil, fmt.Errorf("column %q: %w", name, err)
		}
		if present {
			row[name] = value
		}
	}
	return seq, row, nil
}

func valueOf(value any, isJSON bool) (any, bool, error) {
	switch typed := value.(type) {
	case nil:
		return nil, false, nil
	case string:
		if !isJSON {
			return typed, true, nil
		}
		decoded, err := decodeJSON(typed)
		return decoded, true, err
	case bool:
		return typed, true, nil
	case int64:
		return json.Number(strconv.FormatInt(typed, 10)), true, nil
	case float64:
		return json.Number(strconv.FormatFloat(typed, 'g', -1, 64)), true, nil
	default:
		return nil, false, fmt.Errorf("a %T value is not one the codec writes", value)
	}
}

// jsonColumnsOf is the columns the file's recordstore.json metadata names.
func jsonColumnsOf(ctx context.Context, conn *sql.Conn, path string) (map[string]bool, error) {
	var names []byte
	err := conn.QueryRowContext(ctx, "SELECT value FROM parquet_kv_metadata("+literal(path)+") WHERE decode(key) = "+literal(JSONMetadata)).Scan(&names)
	if errors.Is(err, sql.ErrNoRows) {
		return map[string]bool{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read parquet metadata %s: %w", path, err)
	}
	found := map[string]bool{}
	for _, name := range strings.Split(string(names), ",") {
		found[name] = true
	}
	return found, nil
}

func decodeJSON(text string) (any, error) {
	var value any
	decoder := json.NewDecoder(strings.NewReader(text))
	decoder.UseNumber()
	if err := decoder.Decode(&value); err != nil {
		return nil, fmt.Errorf("decode JSON column value: %w", err)
	}
	return value, nil
}

// withConn runs fn on a connection to a fresh in-memory database.
func withConn(ctx context.Context, fn func(*sql.Conn) error) error {
	db, err := sql.Open("duckdb", "")
	if err != nil {
		return fmt.Errorf("open duckdb: %w", err)
	}
	conn, err := db.Conn(ctx)
	if err != nil {
		return errors.Join(fmt.Errorf("open duckdb: %w", err), db.Close())
	}
	return errors.Join(fn(conn), conn.Close(), db.Close())
}

func quote(name string) string { return `"` + strings.ReplaceAll(name, `"`, `""`) + `"` }

func literal(text string) string { return "'" + strings.ReplaceAll(text, "'", "''") + "'" }
