// Package parquet registers DuckDB's parquet codec as the spool's "parquet"
// format and the ndjson backend's "parquet" sealed format: the same file
// layout as recordstore/parquet, written and read by DuckDB instead of
// arrow-go. Import one of the two; both register the same format names.
package parquet

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/flanksource/commons-db/recordstore"
	"github.com/flanksource/commons-db/recordstore/duckdb/parquetfile"
	"github.com/flanksource/commons-db/recordstore/ndjson"
	"github.com/flanksource/commons-db/recordstore/spool"
)

// Format is the spool format and ndjson sealed format the package registers.
const Format = "parquet"

func init() {
	spool.Register(Format, Codec{})
	ndjson.RegisterSealed(Format, Sealed{})
}

// Codec is the spool codec: a data file is one parquet file.
type Codec struct{}

// Encode writes rows as one parquet file whose columns are every key the rows
// hold, sorted. A nil value is an absent one.
func (Codec) Encode(w io.Writer, rows []recordstore.Row) error {
	return encode(w, rows, nil)
}

// Decode reads a parquet file, calling fn with each row in order: its
// non-null values, numbers as json.Number.
func (Codec) Decode(r io.Reader, fn func(recordstore.Row) error) error {
	path, done, err := onDisk(r)
	if err != nil {
		return err
	}
	return errors.Join(parquetfile.Read(context.Background(), path, false, func(_ int64, row recordstore.Row) error { return fn(row) }), done())
}

// Sealed is the ndjson backend's parquet sealed format: a sealed stream's
// lines become one parquet file, a seq column leading the row's columns, and
// read back as the same lines. Sealing holds the stream's rows in memory; the
// ndjson backend's per-stream byte cap bounds them.
type Sealed struct{}

// line is one ndjson backend line, encoded as that backend encodes it.
type line struct {
	Seq int64           `json:"seq"`
	Row json.RawMessage `json:"row"`
}

func (Sealed) Suffix() string { return "." + Format }

func (Sealed) Encode(w io.Writer, lines io.Reader) error {
	var (
		rows []recordstore.Row
		seqs = []int64{}
	)
	reader := bufio.NewReader(lines)
	for {
		raw, err := reader.ReadBytes('\n')
		if errors.Is(err, io.EOF) && len(raw) == 0 {
			break
		}
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		var decoded line
		if err := json.Unmarshal(raw, &decoded); err != nil {
			return fmt.Errorf("line %d: %w", len(rows)+1, err)
		}
		row, err := recordstore.DecodeRow(decoded.Row)
		if err != nil {
			return fmt.Errorf("seq %d: %w", decoded.Seq, err)
		}
		rows, seqs = append(rows, row), append(seqs, decoded.Seq)
	}
	return encode(w, rows, seqs)
}

func (Sealed) Decode(file *os.File) (io.ReadCloser, error) {
	// Reopen can unlink or replace the sealed path while DuckDB is reading
	// metadata and rows. Give both queries the same open file's contents.
	path, done, err := snapshot(file)
	if err != nil {
		return nil, err
	}
	reader, writer := io.Pipe()
	go func() {
		buffered := bufio.NewWriter(writer)
		err := parquetfile.Read(context.Background(), path, true, func(seq int64, row recordstore.Row) error {
			payload, err := json.Marshal(row)
			if err != nil {
				return fmt.Errorf("seq %d: %w", seq, err)
			}
			entry, err := json.Marshal(line{Seq: seq, Row: payload})
			if err != nil {
				return fmt.Errorf("seq %d: %w", seq, err)
			}
			if _, err := buffered.Write(entry); err != nil {
				return err
			}
			return buffered.WriteByte('\n')
		})
		if err == nil {
			err = buffered.Flush()
		}
		writer.CloseWithError(errors.Join(err, done()))
	}()
	return reader, nil
}

// encode writes the parquet file to a temporary file, as DuckDB writes only
// to paths, and copies it to w.
func encode(w io.Writer, rows []recordstore.Row, seqs []int64) error {
	dir, err := os.MkdirTemp("", "recordstore-parquet-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	path := dir + "/data.parquet"
	if err := parquetfile.Write(context.Background(), path, rows, seqs); err != nil {
		return err
	}
	written, err := os.Open(path)
	if err != nil {
		return err
	}
	_, err = io.Copy(w, written)
	return errors.Join(err, written.Close())
}

// onDisk is a path holding r's bytes: r's own file, or a temporary copy that
// done removes.
func onDisk(r io.Reader) (string, func() error, error) {
	if file, ok := r.(*os.File); ok {
		return file.Name(), func() error { return nil }, nil
	}
	return snapshot(r)
}

func snapshot(r io.Reader) (string, func() error, error) {
	copied, err := os.CreateTemp("", "recordstore-parquet-*.parquet")
	if err != nil {
		return "", nil, err
	}
	done := func() error { return os.Remove(copied.Name()) }
	if _, err := io.Copy(copied, r); err != nil {
		return "", nil, errors.Join(err, copied.Close(), done())
	}
	if err := copied.Close(); err != nil {
		return "", nil, errors.Join(err, done())
	}
	return copied.Name(), done, nil
}
