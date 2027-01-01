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
//	<prefix>/<kind>/<stream>/t<tier>/<firstGseq>-<lastGseq>-<n>-<token>-<node>.ndjson.zst
//	<prefix>/<kind>/<stream>/head/<n>.json
//	<prefix>/<kind>/<stream>/quarantine/<t0 chunk name>
//
// n numbers the stream's commits: a tier chunk names the commit it was written for.
const (
	seqWidth = 19
	tsWidth  = 20

	interimSuffix = ".ndjson"
	tierSuffix    = ".ndjson.zst"
	headSuffix    = ".json"

	interimDir    = "t0"
	headDir       = "head"
	quarantineDir = "quarantine"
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
	// Linked into place, so of two processes starting at once both take the
	// identity of the first.
	temporary := file + "." + hex.EncodeToString(suffix)
	if err := os.WriteFile(temporary, []byte(node+"\n"), 0o644); err != nil {
		return "", fmt.Errorf("chunklog: write node id: %w", err)
	}
	err = os.Link(temporary, file)
	if removeErr := os.Remove(temporary); removeErr != nil {
		return "", fmt.Errorf("chunklog: write node id: %w", removeErr)
	}
	if errors.Is(err, fs.ErrExist) {
		return LocalNode(dir)
	}
	if err != nil {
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

func interimPrefix(prefix string, ref StreamRef) string {
	return streamPrefix(prefix, ref) + interimDir + "/"
}

func headPrefix(prefix string, ref StreamRef) string {
	return streamPrefix(prefix, ref) + headDir + "/"
}

func headKey(prefix string, ref StreamRef, n int64) string {
	return headPrefix(prefix, ref) + fmt.Sprintf("%0*d%s", seqWidth, n, headSuffix)
}

func parseHead(key string) (int64, bool) {
	name, ok := strings.CutSuffix(path.Base(key), headSuffix)
	if !ok || path.Base(path.Dir(key)) != headDir {
		return 0, false
	}
	n, err := strconv.ParseInt(name, 10, 64)
	return n, err == nil
}

// quarantineKey is where the interim chunk at key is kept once it is set aside.
func quarantineKey(prefix string, ref StreamRef, key string) string {
	return streamPrefix(prefix, ref) + quarantineDir + "/" + path.Base(key)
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
	return interimPrefix(prefix, ref) + fmt.Sprintf("%0*d-%0*d-%s-%0*d-%0*d%s",
		tsWidth, c.FirstTS, tsWidth, c.LastTS, c.Node, seqWidth, c.FirstSeq, seqWidth, c.LastSeq, interimSuffix)
}

func parseInterim(key string) (interimChunk, bool) {
	name := path.Base(key)
	if path.Base(path.Dir(key)) != interimDir || !strings.HasSuffix(name, interimSuffix) {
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

// tierChunkKey names a chunk written for commit n. The random token makes each
// attempt's name unique, so a compactor that loses the commit deletes only its
// own output.
func tierChunkKey(prefix string, ref StreamRef, chunk Chunk, n int64, node string) string {
	return streamPrefix(prefix, ref) + fmt.Sprintf("%s/%0*d-%0*d-%0*d-%s-%s%s",
		tierDir(chunk.Tier), seqWidth, chunk.FirstGseq, seqWidth, chunk.LastGseq, seqWidth, n, rand.Text(), node, tierSuffix)
}

// parseTierChunk is the commit a tier chunk was written for.
func parseTierChunk(key string) (int64, bool) {
	name := path.Base(key)
	dir, isTier := strings.CutPrefix(path.Base(path.Dir(key)), "t")
	if !strings.HasSuffix(name, tierSuffix) || !isTier {
		return 0, false
	}
	parts := strings.Split(strings.TrimSuffix(name, tierSuffix), "-")
	if len(parts) < 5 {
		return 0, false
	}
	_, err := strconv.Atoi(dir)
	numbers, ok := parseInts(parts[0], parts[1], parts[2])
	if err != nil || !ok {
		return 0, false
	}
	return numbers[2], true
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
