package chunklog

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/flanksource/commons-db/recordstore"
)

// Object names are fixed-width numbers joined by "-", so a listing sorts by
// them. A node may itself contain "-", so names are parsed from both ends.
//
//	<prefix>/<kind>/<stream>/t0/<firstTs>-<lastTs>-<node>-<firstSeq>-<lastSeq>.ndjson
//	<prefix>/<kind>/<stream>/t<n>/<firstGseq>-<lastGseq>-<gen>-<token>-<node>.ndjson.zst
//	<prefix>/<kind>/<stream>/t<n>/<firstGseq>.manifest.json
//	<prefix>/<kind>/<stream>/floor/<gseq>.json
const (
	seqWidth = 19
	tsWidth  = 20

	interimSuffix  = ".ndjson"
	tierSuffix     = ".ndjson.zst"
	manifestSuffix = ".manifest.json"
	floorDir       = "floor"
)

var nodePattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// ValidateNode refuses a node identity a chunk name could not carry.
func ValidateNode(node string) error {
	if !nodePattern.MatchString(node) {
		return fmt.Errorf("chunklog: node %q must be 1-64 characters of A-Z a-z 0-9 _ -", node)
	}
	return nil
}

// LocalNode is the node identity kept in dir/node-id, created on first use as
// the sanitized host name and six random hex characters: stable across
// restarts of the process using dir, and distinct for hosts sharing a name.
// A node's local seqs restart when its directory does, so the identity must
// live and die with that directory.
func LocalNode(dir string) (string, error) {
	file := filepath.Join(dir, "node-id")
	if data, err := os.ReadFile(file); err == nil {
		node := strings.TrimSpace(string(data))
		return node, ValidateNode(node)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return "", fmt.Errorf("chunklog: read node id: %w", err)
	}
	host, err := os.Hostname()
	if err != nil {
		return "", fmt.Errorf("chunklog: host name: %w", err)
	}
	host = regexp.MustCompile(`[^A-Za-z0-9_-]+`).ReplaceAllString(host, "_")
	if len(host) > 50 {
		host = host[:50]
	}
	suffix := make([]byte, 3)
	if _, err := rand.Read(suffix); err != nil {
		return "", err
	}
	node := host + "-" + hex.EncodeToString(suffix)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	if err := os.WriteFile(file, []byte(node+"\n"), 0o644); err != nil {
		return "", fmt.Errorf("chunklog: write node id: %w", err)
	}
	return node, nil
}

// StreamRef names a stream in the store.
type StreamRef struct {
	Kind   string `json:"kind"`
	Stream string `json:"stream"`
}

func (r StreamRef) validate() error {
	if err := recordstore.ValidateKind(r.Kind); err != nil {
		return err
	}
	return recordstore.ValidateStream(r.Stream)
}

func (r StreamRef) String() string { return r.Kind + "/" + r.Stream }

func streamPrefix(prefix string, ref StreamRef) string {
	return path.Join(prefix, ref.Kind, ref.Stream) + "/"
}

func tierDir(tier int) string { return "t" + strconv.Itoa(tier) }

// interimChunk is a t0 chunk: one node's rows with local seqs first..last.
type interimChunk struct {
	Key               string
	Node              string
	FirstTS, LastTS   int64
	FirstSeq, LastSeq int64
}

func interimKey(prefix string, ref StreamRef, c interimChunk) string {
	return streamPrefix(prefix, ref) + fmt.Sprintf("t0/%0*d-%0*d-%s-%0*d-%0*d%s",
		tsWidth, c.FirstTS, tsWidth, c.LastTS, c.Node, seqWidth, c.FirstSeq, seqWidth, c.LastSeq, interimSuffix)
}

func parseInterim(key string) (interimChunk, bool) {
	name := path.Base(key)
	if path.Base(path.Dir(key)) != "t0" || !strings.HasSuffix(name, interimSuffix) {
		return interimChunk{}, false
	}
	parts := strings.Split(strings.TrimSuffix(name, interimSuffix), "-")
	if len(parts) < 5 {
		return interimChunk{}, false
	}
	numbers, ok := parseInts(parts[0], parts[1], parts[len(parts)-2], parts[len(parts)-1])
	node := strings.Join(parts[2:len(parts)-2], "-")
	if !ok || ValidateNode(node) != nil {
		return interimChunk{}, false
	}
	return interimChunk{Key: key, Node: node, FirstTS: numbers[0], LastTS: numbers[1], FirstSeq: numbers[2], LastSeq: numbers[3]}, true
}

// tierChunkKey names a compacted chunk written at gen. The random token makes
// each attempt's name unique, so a compactor that loses the commit deletes only
// its own output.
func tierChunkKey(prefix string, ref StreamRef, c tierChunk, gen int64, node string) string {
	return streamPrefix(prefix, ref) + fmt.Sprintf("%s/%0*d-%0*d-%0*d-%s-%s%s",
		tierDir(c.Tier), seqWidth, c.First, seqWidth, c.Last, tsWidth, gen, rand.Text(), node, tierSuffix)
}

// tierChunk is the range of gseqs that a compacted chunk was written for.
type tierChunk struct {
	Tier        int
	First, Last int64
}

func parseTierChunk(key string) (tierChunk, bool) {
	name := path.Base(key)
	dir, isTier := strings.CutPrefix(path.Base(path.Dir(key)), "t")
	if !strings.HasSuffix(name, tierSuffix) || !isTier {
		return tierChunk{}, false
	}
	parts := strings.Split(strings.TrimSuffix(name, tierSuffix), "-")
	if len(parts) < 4 {
		return tierChunk{}, false
	}
	tier, err := strconv.Atoi(dir)
	numbers, ok := parseInts(parts[0], parts[1], parts[2])
	if err != nil || !ok {
		return tierChunk{}, false
	}
	return tierChunk{Tier: tier, First: numbers[0], Last: numbers[1]}, true
}

func manifestKey(prefix string, ref StreamRef, tier int, firstGseq int64) string {
	return streamPrefix(prefix, ref) + fmt.Sprintf("%s/%0*d%s", tierDir(tier), seqWidth, firstGseq, manifestSuffix)
}

func floorKey(prefix string, ref StreamRef, gseq int64) string {
	return streamPrefix(prefix, ref) + fmt.Sprintf("%s/%0*d.json", floorDir, seqWidth, gseq)
}

func parseInts(values ...string) ([]int64, bool) {
	out := make([]int64, len(values))
	for index, value := range values {
		parsed, err := strconv.ParseInt(value, 10, 64)
		if err != nil {
			return nil, false
		}
		out[index] = parsed
	}
	return out, true
}

// streamOf is the stream a key under prefix belongs to.
func streamOf(prefix, key string) (StreamRef, bool) {
	rest := strings.TrimPrefix(key, strings.TrimSuffix(prefix, "/")+"/")
	if prefix == "" {
		rest = key
	}
	parts := strings.Split(rest, "/")
	if len(parts) < 4 {
		return StreamRef{}, false
	}
	ref := StreamRef{Kind: parts[0], Stream: parts[1]}
	return ref, ref.validate() == nil
}
