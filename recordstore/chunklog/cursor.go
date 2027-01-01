package chunklog

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"maps"
)

// Seq is where a row sits. Global is its gseq, zero until the row is
// compacted; (Node, Local) is its identity everywhere, before and after.
type Seq struct {
	Global int64  `json:"global,omitempty"`
	Node   string `json:"node"`
	Local  int64  `json:"local"`
}

// Cursor is how far a reader has read a stream: every compacted row up to
// Gseq, and, of the rows not yet compacted when they were delivered, each
// node's rows up to Pending[node]. A node's rows keep their local order under
// gseq, so these bounds say exactly which rows were delivered whatever
// compaction did since. The zero Cursor reads from the start.
type Cursor struct {
	Gseq    int64            `json:"gseq,omitempty"`
	Pending map[string]int64 `json:"pending,omitempty"`
}

// delivered reports whether the reader holding the cursor was given the
// row of node with local seq.
func (c Cursor) delivered(node string, seq int64) bool {
	return seq <= c.Pending[node]
}

// Clone is a copy the reader may keep while the original moves on.
func (c Cursor) Clone() Cursor {
	return Cursor{Gseq: c.Gseq, Pending: maps.Clone(c.Pending)}
}

// collapse forgets pending bounds compaction has caught up with: nodes whose
// rows up to the bound all have a gseq the cursor has passed.
func (c *Cursor) collapse(sequenced map[string]NodeMark) {
	for node, seq := range c.Pending {
		if seq <= sequenced[node].Seq {
			delete(c.Pending, node)
		}
	}
	if len(c.Pending) == 0 {
		c.Pending = nil
	}
}

// Token is the cursor as an opaque string for API callers.
func (c Cursor) Token() string {
	data, _ := json.Marshal(c)
	return base64.RawURLEncoding.EncodeToString(data)
}

// ParseCursor reads a Token back; the empty token is the zero cursor.
func ParseCursor(token string) (Cursor, error) {
	if token == "" {
		return Cursor{}, nil
	}
	data, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil {
		return Cursor{}, fmt.Errorf("chunklog: cursor token: %w", err)
	}
	var cursor Cursor
	if err := json.Unmarshal(data, &cursor); err != nil {
		return Cursor{}, fmt.Errorf("chunklog: cursor token: %w", err)
	}
	return cursor, nil
}
