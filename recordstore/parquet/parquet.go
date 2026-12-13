// Package parquet keeps record rows as parquet files. Importing it registers
// two codecs: the spool's "parquet" format, for producers exporting large
// batches in columnar form, and the ndjson backend's "parquet" sealed format,
// which keeps a sealed stream as <file>.parquet.
//
// Each top-level key of the rows is a nullable string, boolean, int64 or
// double column, as its values allow. A nested value, a column mixing types,
// or a number whose text no int64 or double reproduces is kept as its JSON
// text in a string column that the file's recordstore.json key-value metadata
// names, and decoded back, so a
// row reads back as it was written. Numbers come back as json.Number, as the
// ndjson codecs return them. Column chunks are zstd-compressed.
package parquet

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/apache/arrow-go/v18/arrow"
	"github.com/apache/arrow-go/v18/arrow/array"
	"github.com/apache/arrow-go/v18/arrow/memory"
	parquetfile "github.com/apache/arrow-go/v18/parquet"
	"github.com/apache/arrow-go/v18/parquet/compress"
	"github.com/apache/arrow-go/v18/parquet/file"
	"github.com/apache/arrow-go/v18/parquet/pqarrow"

	"github.com/flanksource/commons-db/recordstore"
	"github.com/flanksource/commons-db/recordstore/ndjson"
	"github.com/flanksource/commons-db/recordstore/spool"
)

// Format is the spool format and ndjson sealed format the package registers.
const Format = "parquet"

const (
	// seqColumn holds a sealed stream row's seq.
	seqColumn = "seq"

	// rowGroupRows is how many rows one row group, and one record batch
	// built to write it, holds.
	rowGroupRows = 64 << 10

	// readBatchRows is how many rows a read decodes at a time.
	readBatchRows = 8 << 10
)

func init() {
	spool.Register(Format, Codec{})
	ndjson.RegisterSealed(Format, Sealed{})
}

// Codec is the spool codec: a data file is one parquet file.
type Codec struct{}

// Encode writes rows as one parquet file whose columns are every key the rows
// hold, sorted. A nil value is an absent one.
func (Codec) Encode(w io.Writer, rows []recordstore.Row) error {
	return write(w, rows, nil)
}

// Decode reads a parquet file, calling fn with each row in order: its
// non-null values, numbers as json.Number.
func (Codec) Decode(r io.Reader, fn func(recordstore.Row) error) error {
	source, ok := r.(parquetfile.ReaderAtSeeker)
	if !ok {
		data, err := io.ReadAll(r)
		if err != nil {
			return err
		}
		source = bytes.NewReader(data)
	}
	return read(source, func(_ int64, row recordstore.Row) error { return fn(row) })
}

// write writes rows as one parquet file. With seqs, a seq column leads the
// columns, holding each row's seq, and an explicit null is kept apart from an
// absent value.
func write(w io.Writer, rows []recordstore.Row, seqs []int64) error {
	sealed := seqs != nil
	found := columns{types: map[string]columnType{}, keepNulls: sealed}
	for _, row := range rows {
		found.add(row)
	}
	var leading []arrow.Field
	if sealed {
		leading = append(leading, arrow.Field{Name: seqColumn, Type: arrow.PrimitiveTypes.Int64})
	}
	schema, names, jsonNames := found.schema(leading...)
	properties := parquetfile.NewWriterProperties(
		parquetfile.WithCompression(compress.Codecs.Zstd), parquetfile.WithDictionaryDefault(true),
		parquetfile.WithMaxRowGroupLength(rowGroupRows))
	writer, err := pqarrow.NewFileWriter(schema, unclosed{w}, properties, pqarrow.NewArrowWriterProperties(pqarrow.WithStoreSchema()))
	if err != nil {
		return fmt.Errorf("write parquet: %w", err)
	}
	builder := array.NewRecordBuilder(memory.DefaultAllocator, schema)
	defer builder.Release()
	offset := len(leading)
	for start := 0; start < len(rows) || start == 0; start += rowGroupRows {
		for index := start; index < min(start+rowGroupRows, len(rows)); index++ {
			if sealed {
				builder.Field(0).(*array.Int64Builder).Append(seqs[index])
			}
			for column, name := range names {
				value, present := rows[index][name]
				if err := appendValue(builder.Field(offset+column), found.types[name], value, present); err != nil {
					return errors.Join(fmt.Errorf("row %d column %q: %w", index, name, err), writer.Close())
				}
			}
		}
		record := builder.NewRecordBatch()
		err := writer.Write(record)
		record.Release()
		if err != nil {
			return errors.Join(fmt.Errorf("write parquet: %w", err), writer.Close())
		}
	}
	if jsonNames != "" {
		if err := writer.AppendKeyValueMetadata(jsonMetadata, jsonNames); err != nil {
			return errors.Join(fmt.Errorf("write parquet: %w", err), writer.Close())
		}
	}
	return writer.Close()
}

// read calls fn with each row of a parquet file in order, and its seq when it
// has a seq column (zero otherwise).
func read(source parquetfile.ReaderAtSeeker, fn func(seq int64, row recordstore.Row) error) error {
	parquetReader, err := file.NewParquetReader(source)
	if err != nil {
		return fmt.Errorf("read parquet: %w", err)
	}
	defer func() { _ = parquetReader.Close() }()
	if parquetReader.MetaData().Schema.NumColumns() == 0 {
		return nil
	}
	fileReader, err := pqarrow.NewFileReader(parquetReader, pqarrow.ArrowReadProperties{BatchSize: readBatchRows}, memory.DefaultAllocator)
	if err != nil {
		return fmt.Errorf("read parquet: %w", err)
	}
	records, err := fileReader.GetRecordReader(context.Background(), nil, nil)
	if err != nil {
		return fmt.Errorf("read parquet: %w", err)
	}
	defer records.Release()
	isJSON := jsonColumns(parquetReader.MetaData().KeyValueMetadata())
	for records.Next() {
		if err := readRecord(records.RecordBatch(), isJSON, fn); err != nil {
			return err
		}
	}
	if err := records.Err(); err != nil && !errors.Is(err, io.EOF) {
		return fmt.Errorf("read parquet: %w", err)
	}
	return nil
}

func readRecord(record arrow.RecordBatch, isJSON map[string]bool, fn func(seq int64, row recordstore.Row) error) error {
	fields := record.Schema().Fields()
	for index := range int(record.NumRows()) {
		var seq int64
		row := recordstore.Row{}
		for column, field := range fields {
			if field.Name == seqColumn && column == 0 && field.Type.ID() == arrow.INT64 && !field.Nullable {
				seq = record.Column(column).(*array.Int64).Value(index)
				continue
			}
			value, present, err := valueAt(record.Column(column), isJSON[field.Name], index)
			if err != nil {
				return fmt.Errorf("column %q: %w", field.Name, err)
			}
			if present {
				row[field.Name] = value
			}
		}
		if err := fn(seq, row); err != nil {
			return err
		}
	}
	return nil
}

// unclosed keeps the parquet writer, which closes its sink, from closing w.
type unclosed struct{ io.Writer }
