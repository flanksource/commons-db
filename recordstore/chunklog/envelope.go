package chunklog

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"github.com/flanksource/commons-db/recordstore/compression"
)

// errCorrupt is a chunk whose data cannot be decoded.
var errCorrupt = errors.New("corrupt chunk")

// line is one row as a chunk stores it. TS is the writer's clock in unix
// nanoseconds, Seq the node's local seq; Gseq is set once compacted.
type line struct {
	TS   int64           `json:"ts"`
	Node string          `json:"node"`
	Seq  int64           `json:"seq"`
	Gseq int64           `json:"gseq,omitempty"`
	Row  json.RawMessage `json:"row"`
}

// before orders lines the way the compactor merges nodes: writer time, then
// node, then local seq.
func (l line) before(other line) bool {
	if l.TS != other.TS {
		return l.TS < other.TS
	}
	if l.Node != other.Node {
		return l.Node < other.Node
	}
	return l.Seq < other.Seq
}

// encodeLines writes lines as ndjson in format.
func encodeLines(format compression.Format, lines []line) ([]byte, error) {
	var buf bytes.Buffer
	writer, err := format.NewWriter(&buf)
	if err != nil {
		return nil, err
	}
	encoder := json.NewEncoder(writer)
	encoder.SetEscapeHTML(false)
	for _, l := range lines {
		if err := encoder.Encode(l); err != nil {
			return nil, fmt.Errorf("encode line %s/%d: %w", l.Node, l.Seq, err)
		}
	}
	if err := writer.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// decodeLines reads the lines of a chunk stored under key; the key's suffix
// says how it is compressed.
func decodeLines(key string, data []byte) ([]line, error) {
	reader, err := compression.FromName(key).NewReader(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("%w %s: %w", errCorrupt, key, err)
	}
	defer func() { _ = reader.Close() }()
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 64*1024), 256*1024*1024)
	var lines []line
	for scanner.Scan() {
		if len(bytes.TrimSpace(scanner.Bytes())) == 0 {
			continue
		}
		var l line
		if err := json.Unmarshal(scanner.Bytes(), &l); err != nil {
			return nil, fmt.Errorf("%w %s line %d: %w", errCorrupt, key, len(lines)+1, err)
		}
		lines = append(lines, l)
	}
	if err := scanner.Err(); err != nil && err != io.EOF {
		return nil, fmt.Errorf("%w %s: %w", errCorrupt, key, err)
	}
	return lines, nil
}
