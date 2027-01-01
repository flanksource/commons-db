package chunklog

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"
)

// StreamHead is a stream's whole committed state. Every commit creates the next
// one, N higher, only if absent: of two compactors racing to make the same
// commit exactly one does, and the highest N is the truth.
type StreamHead struct {
	N int64 `json:"n"`

	// LastGseq is the highest gseq ever given and FloorGseq the highest expiry
	// removed. Gseqs are never reused, and a cursor behind the floor is reported
	// expired rather than silently skipped.
	LastGseq  int64 `json:"lastGseq"`
	FloorGseq int64 `json:"floorGseq,omitempty"`

	// Nodes is how far each node is sequenced. A node is forgotten once every
	// row of it expired.
	Nodes map[string]NodeMark `json:"nodes,omitempty"`

	// Chunks are the tier chunks holding the stream's rows, by gseq; they cover
	// disjoint gseq ranges.
	Chunks []Chunk `json:"chunks,omitempty"`

	// Compactor made the commit, and Token tells its content from that of any
	// other attempt at the same N.
	Compactor string `json:"compactor"`
	Token     string `json:"token"`
}

// NodeMark is the last row of a node that was sequenced, and the gseq it got.
type NodeMark struct {
	Seq  int64 `json:"seq"`
	Gseq int64 `json:"gseq"`
}

// Chunk is one committed tier chunk.
type Chunk struct {
	Tier      int    `json:"tier"`
	Key       string `json:"key"`
	FirstGseq int64  `json:"firstGseq"`
	LastGseq  int64  `json:"lastGseq"`
	Rows      int    `json:"rows"`
	Bytes     int64  `json:"bytes"`
	FirstTS   int64  `json:"firstTs,omitempty"`
	LastTS    int64  `json:"lastTs,omitempty"`

	// CommittedFrom and CommittedTo span the first-tier commits the chunk's
	// rows came from; they only grow with gseq, and tiers age chunks by them.
	CommittedFrom time.Time `json:"committedFrom"`
	CommittedTo   time.Time `json:"committedTo"`
}

// NodeSeqs is, per node, the highest local seq sequenced.
func (h StreamHead) NodeSeqs() map[string]int64 {
	seqs := make(map[string]int64, len(h.Nodes))
	for node, mark := range h.Nodes {
		seqs[node] = mark.Seq
	}
	return seqs
}

// AddedSince is the chunks of h that commits after n wrote.
func (h StreamHead) AddedSince(n int64) []Chunk {
	var added []Chunk
	for _, chunk := range h.Chunks {
		if commit, ok := parseTierChunk(chunk.Key); ok && commit > n {
			added = append(added, chunk)
		}
	}
	return added
}

// clone is h with maps and slices of its own, for the next commit to edit.
func (h StreamHead) clone() StreamHead {
	h.Nodes, h.Chunks = maps.Clone(h.Nodes), slices.Clone(h.Chunks)
	if h.Nodes == nil {
		h.Nodes = map[string]NodeMark{}
	}
	return h
}

// names reports whether h holds the chunk at key.
func (h StreamHead) names(key string) bool {
	return slices.ContainsFunc(h.Chunks, func(chunk Chunk) bool { return chunk.Key == key })
}

// lostRows are rows of a node that were gone before they were shipped.
type lostRows struct {
	Node      string
	From, To  int64
	FoundAtT0 string
}

// view is a stream as the store holds it.
type view struct {
	ref  StreamRef
	head StreamHead

	// Interim are the t0 chunks holding rows no commit sequenced yet, by node
	// and seq, each node's up to the first chunk that may have another before it.
	Interim []interimChunk

	// Lost are the gaps in Interim that no chunk will fill.
	Lost []lostRows
}

// heads caches the latest head of each stream.
type heads struct {
	mu    sync.Mutex
	cache map[StreamRef]StreamHead
}

// latest reads the highest head of ref, or the zero head before any commit.
func (h *heads) latest(ctx context.Context, store Store, prefix string, ref StreamRef) (StreamHead, error) {
	for range readAttempts {
		keys, err := store.List(ctx, headPrefix(prefix, ref))
		if err != nil {
			return StreamHead{}, err
		}
		if len(keys) == 0 {
			return StreamHead{}, nil
		}
		key := keys[len(keys)-1]
		h.mu.Lock()
		cached, ok := h.cache[ref]
		h.mu.Unlock()
		if ok && headKey(prefix, ref, cached.N) == key {
			return cached, nil
		}
		data, err := read(ctx, store, key)
		// A later commit deleted it after the listing.
		if errors.Is(err, ErrNotFound) {
			continue
		}
		if err != nil {
			return StreamHead{}, err
		}
		var head StreamHead
		if err := json.Unmarshal(data, &head); err != nil {
			return StreamHead{}, fmt.Errorf("head %s: %w", key, err)
		}
		h.put(ref, head)
		return head, nil
	}
	return StreamHead{}, fmt.Errorf("stream %s: heads kept changing while read %d times", ref, readAttempts)
}

func (h *heads) put(ref StreamRef, head StreamHead) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.cache == nil {
		h.cache = map[StreamRef]StreamHead{}
	}
	h.cache[ref] = head
}

// loadView reads ref's interim chunks, then its head. In that order a chunk a
// compactor deletes in between is one the head already covers.
//
// A listing of several pages is not a snapshot: it can show a node's chunk and
// miss an earlier one. A writer ships a node's chunks in order, so a listing
// begun after a chunk was seen shows every earlier one that exists. So when a
// node's chunks have a gap the listing is taken again, and a gap still before a
// chunk the first one showed is rows that were lost; the chunks behind any other
// gap are left out until a later view.
func loadView(ctx context.Context, store Store, cache *heads, prefix string, ref StreamRef) (view, error) {
	v := view{ref: ref}
	seen := map[string]bool{}
	for pass := range 2 {
		keys, err := store.List(ctx, interimPrefix(prefix, ref))
		if err != nil {
			return view{}, err
		}
		if v.head, err = cache.latest(ctx, store, prefix, ref); err != nil {
			return view{}, err
		}
		chunks := v.unsequenced(keys)
		complete := v.admit(chunks, seen)
		if complete || pass == 1 {
			break
		}
		for _, chunk := range chunks {
			seen[chunk.Key] = true
		}
	}
	return v, nil
}

// unsequenced are the chunks among keys with rows the head does not cover.
func (v *view) unsequenced(keys []string) []interimChunk {
	var chunks []interimChunk
	for _, key := range keys {
		if chunk, ok := parseInterim(key); ok && chunk.LastSeq > v.head.Nodes[chunk.Node].Seq {
			chunks = append(chunks, chunk)
		}
	}
	slices.SortFunc(chunks, func(a, b interimChunk) int {
		return cmp.Or(strings.Compare(a.Node, b.Node), cmp.Compare(a.FirstSeq, b.FirstSeq), cmp.Compare(a.LastSeq, b.LastSeq))
	})
	return chunks
}

// admit sets Interim and Lost from chunks, and reports whether every chunk was
// admitted. A gap before a chunk in seen is lost rows; any other hides the rest
// of its node's chunks.
func (v *view) admit(chunks []interimChunk, seen map[string]bool) bool {
	v.Interim, v.Lost = nil, nil
	complete := true
	node, high, hidden := "", int64(0), false
	for _, chunk := range chunks {
		if chunk.Node != node {
			node, high, hidden = chunk.Node, v.head.Nodes[chunk.Node].Seq, false
		}
		if chunk.FirstSeq > high+1 && !hidden {
			if hidden = !seen[chunk.Key]; !hidden {
				_, known := v.head.Nodes[node]
				// A node whose rows all expired was forgotten, and comes back
				// with the seqs after them.
				if known || high > 0 {
					v.Lost = append(v.Lost, lostRows{Node: node, From: high + 1, To: chunk.FirstSeq - 1, FoundAtT0: chunk.Key})
				}
			}
		}
		if hidden {
			complete = false
			continue
		}
		high = max(high, chunk.LastSeq)
		v.Interim = append(v.Interim, chunk)
	}
	return complete
}

// interimByNode groups the unsequenced interim chunks by node, each in local
// seq order.
func (v view) interimByNode() map[string][]interimChunk {
	out := map[string][]interimChunk{}
	for _, chunk := range v.Interim {
		out[chunk.Node] = append(out[chunk.Node], chunk)
	}
	return out
}

// garbage is the keys under ref that head says no reader needs: older heads,
// interim chunks every row of which is sequenced, and tier chunks written for a
// commit up to head's that head does not name. Those were superseded or lost
// their commit; a chunk written for a later one may still get it.
func garbage(ctx context.Context, store Store, prefix string, ref StreamRef, head StreamHead) ([]string, error) {
	keys, err := store.List(ctx, streamPrefix(prefix, ref))
	if err != nil {
		return nil, err
	}
	var out []string
	for _, key := range keys {
		if n, ok := parseHead(key); ok {
			if n < head.N {
				out = append(out, key)
			}
		} else if chunk, ok := parseInterim(key); ok {
			if chunk.LastSeq <= head.Nodes[chunk.Node].Seq {
				out = append(out, key)
			}
		} else if n, ok := parseTierChunk(key); ok && n <= head.N && !head.names(key) {
			out = append(out, key)
		}
	}
	return out, nil
}

// listStreams is every stream with an object under prefix.
func listStreams(ctx context.Context, store Store, prefix string) ([]StreamRef, error) {
	root := prefix
	if root != "" {
		root = strings.TrimSuffix(root, "/") + "/"
	}
	keys, err := store.List(ctx, root)
	if err != nil {
		return nil, err
	}
	seen := map[StreamRef]bool{}
	var refs []StreamRef
	for _, key := range keys {
		if ref, ok := streamOf(prefix, key); ok && !seen[ref] {
			seen[ref] = true
			refs = append(refs, ref)
		}
	}
	return refs, nil
}
