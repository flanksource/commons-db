package parquet

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/flanksource/commons-db/recordstore"
)

// Sealed is the ndjson backend's parquet sealed format: a sealed stream's
// lines become one parquet file, a seq column leading the row's columns, and
// read back as the same lines.
//
// A parquet file is written from every row at once, so sealing holds the
// stream's rows in memory; the ndjson backend's per-stream byte cap bounds
// them.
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
		seqs []int64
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
	if seqs == nil {
		seqs = []int64{}
	}
	return write(w, rows, seqs)
}

func (Sealed) Decode(file *os.File) (io.ReadCloser, error) {
	reader, writer := io.Pipe()
	go func() {
		buffered := bufio.NewWriter(writer)
		err := read(file, func(seq int64, row recordstore.Row) error {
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
		writer.CloseWithError(err)
	}()
	return reader, nil
}
