package chunklog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"
	"sync"
	"time"
)

// Manifest commits one tier chunk: written only if absent, under a key named
// by the chunk's first gseq, after the chunk itself.
type Manifest struct {
	Tier      int    `json:"tier"`
	Chunk     string `json:"chunk"`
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

	// Inputs are the chunks this commit supersedes. Manifest keys stay fenced.
	Inputs []string `json:"inputs,omitempty"`

	// Nodes is, per node, the highest local seq sequenced by this commit or
	// any before it.
	Nodes map[string]int64 `json:"nodes,omitempty"`

	Compactor string `json:"compactor"`
}

// floor records how far expired ranges reached, so gseqs are never reused and
// a cursor behind them is reported expired rather than silently skipped.
type floor struct {
	Gseq  int64            `json:"gseq"`
	Nodes map[string]int64 `json:"nodes,omitempty"`
}

// view is a stream as the store holds it at one listing.
type view struct {
	ref StreamRef

	// Chunks are the committed tier chunks no later commit superseded, by
	// first gseq; they cover disjoint gseq ranges.
	Chunks []Manifest

	// Interim are the t0 chunks holding rows no commit sequenced yet.
	Interim []interimChunk

	// LastGseq is the highest gseq ever committed and Nodes, per node, the
	// highest local seq ever sequenced.
	LastGseq int64
	Nodes    map[string]int64

	// FloorGseq is the highest gseq expiry removed.
	FloorGseq int64

	// Garbage are keys a commit superseded, interim chunks every row of which
	// is sequenced, tier chunks that can no longer be committed, and floors below
	// the highest.
	Garbage []string
}

// manifests caches manifests and floors by key: each key is written once.
type manifests struct {
	mu    sync.Mutex
	cache map[string][]byte
}

func (m *manifests) get(ctx context.Context, store Store, key string) ([]byte, error) {
	m.mu.Lock()
	data, ok := m.cache[key]
	m.mu.Unlock()
	if ok {
		return data, nil
	}
	data, err := read(ctx, store, key)
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	if m.cache == nil {
		m.cache = map[string][]byte{}
	}
	m.cache[key] = data
	m.mu.Unlock()
	return data, nil
}

func (m *manifests) forget(keys ...string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, key := range keys {
		delete(m.cache, key)
	}
}

// loadView lists ref and reads what its keys say. A manifest deleted between
// the listing and its read was superseded or expired meanwhile, so it is
// skipped; the next listing shows what replaced it.
func loadView(ctx context.Context, store Store, cache *manifests, prefix string, ref StreamRef) (view, error) {
	keys, err := store.List(ctx, streamPrefix(prefix, ref))
	if err != nil {
		return view{}, err
	}
	v := view{ref: ref, Nodes: map[string]int64{}}
	var (
		all       []Manifest
		interim   []interimChunk
		chunkKeys = map[string]tierChunk{}
		floors    []string
	)
	for _, key := range keys {
		switch name := path.Base(key); {
		case strings.HasSuffix(name, manifestSuffix):
			data, err := cache.get(ctx, store, key)
			if errors.Is(err, ErrNotFound) {
				continue
			}
			if err != nil {
				return view{}, err
			}
			var manifest Manifest
			if err := json.Unmarshal(data, &manifest); err != nil {
				return view{}, fmt.Errorf("manifest %s: %w", key, err)
			}
			all = append(all, manifest)
		case path.Base(path.Dir(key)) == floorDir:
			floors = append(floors, key)
		default:
			if chunk, ok := parseInterim(key); ok {
				interim = append(interim, chunk)
			} else if chunk, ok := parseTierChunk(key); ok {
				chunkKeys[key] = chunk
			}
		}
	}
	if err := v.readFloor(ctx, store, cache, floors); err != nil {
		return view{}, err
	}
	superseded, taken := map[string]bool{}, map[string]bool{}
	for _, manifest := range all {
		taken[manifestKey(prefix, ref, manifest.Tier, manifest.FirstGseq)] = true
		for _, input := range manifest.Inputs {
			superseded[input] = true
		}
	}
	for _, manifest := range all {
		v.LastGseq = max(v.LastGseq, manifest.LastGseq)
		for node, seq := range manifest.Nodes {
			v.Nodes[node] = max(v.Nodes[node], seq)
		}
		if superseded[manifest.Chunk] || manifest.LastGseq <= v.FloorGseq {
			superseded[manifest.Chunk] = true
			continue
		}
		v.Chunks = append(v.Chunks, manifest)
	}
	if err := v.dropLate(superseded); err != nil {
		return view{}, err
	}
	for _, chunk := range v.Chunks {
		delete(chunkKeys, chunk.Chunk)
	}
	// A chunk without a manifest can be about to get it, whatever its age, unless
	// another chunk has that manifest, which stays, or the floor covers it.
	for key, chunk := range chunkKeys {
		if superseded[key] || taken[manifestKey(prefix, ref, chunk.Tier, chunk.First)] || chunk.Last <= v.FloorGseq {
			v.Garbage = append(v.Garbage, key)
		}
	}
	for _, chunk := range interim {
		if superseded[chunk.Key] || chunk.LastSeq <= v.Nodes[chunk.Node] {
			v.Garbage = append(v.Garbage, chunk.Key)
			continue
		}
		v.Interim = append(v.Interim, chunk)
	}
	slices.SortFunc(v.Interim, func(a, b interimChunk) int {
		if a.Node != b.Node {
			return strings.Compare(a.Node, b.Node)
		}
		return compareInt(a.FirstSeq, b.FirstSeq)
	})
	return v, nil
}

// dropLate sorts Chunks, and leaves out a merge that was committed late, after its
// first inputs expired and the others were merged without them. A manifest only
// fences its first gseq, so both are there, with the same rows above the floor.
func (v *view) dropLate(superseded map[string]bool) error {
	slices.SortFunc(v.Chunks, func(a, b Manifest) int { return compareInt(a.FirstGseq, b.FirstGseq) })
	var kept []Manifest
next:
	for _, chunk := range v.Chunks {
		for len(kept) > 0 {
			last := kept[len(kept)-1]
			if chunk.FirstGseq > last.LastGseq {
				break
			}
			switch {
			case chunk.FirstGseq > last.FirstGseq && chunk.FirstGseq <= v.FloorGseq+1 && chunk.LastGseq >= last.LastGseq:
				superseded[last.Chunk] = true
				kept = kept[:len(kept)-1]
			case chunk.Tier < last.Tier && chunk.LastGseq <= last.LastGseq:
				superseded[chunk.Chunk] = true
				continue next
			default:
				return fmt.Errorf("stream %s: committed chunks %s and %s overlap in gseq", v.ref, last.Chunk, chunk.Chunk)
			}
		}
		kept = append(kept, chunk)
	}
	v.Chunks = kept
	return nil
}

func (v *view) readFloor(ctx context.Context, store Store, cache *manifests, keys []string) error {
	if len(keys) == 0 {
		return nil
	}
	slices.Sort(keys)
	highest := keys[len(keys)-1]
	v.Garbage = append(v.Garbage, keys[:len(keys)-1]...)
	data, err := cache.get(ctx, store, highest)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	var f floor
	if err := json.Unmarshal(data, &f); err != nil {
		return fmt.Errorf("floor %s: %w", highest, err)
	}
	v.FloorGseq, v.LastGseq = f.Gseq, f.Gseq
	maps.Copy(v.Nodes, f.Nodes)
	return nil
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

func compareInt(a, b int64) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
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
