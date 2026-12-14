package sqlitetier

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/flanksource/commons-db/recordstore/chunklog"
)

// Objects of a tier live flat under <prefix>/_sqlite/<tier>/, so a chunklog
// listing never takes them for a stream:
//
//	<partitionStart:020d>-<gen:019d>-<writtenAt:020d>-<token>.db
//	<gen:019d>.manifest.json
const (
	dbSuffix       = ".db"
	manifestSuffix = ".manifest.json"
	manifestReads  = 8
)

// Manifest is one committed generation of a tier: the partition dbs it is
// made of and, per stream, the gseq it holds every row up to. Generation Gen
// is written only if absent, so of two compactors racing to commit the same
// generation exactly one does.
type Manifest struct {
	Tier string `json:"tier"`
	Gen  int64  `json:"gen"`
	// Partition is the writer-time window of one partition db; zero is one db.
	Partition time.Duration `json:"partition"`
	// Watermarks is, per stream ("kind/stream"), the highest gseq folded in.
	Watermarks map[string]int64 `json:"watermarks,omitempty"`
	// Partitions are the dbs, by Start.
	Partitions []Partition `json:"partitions,omitempty"`
}

// Partition is one db: the rows written from Start (unix nanoseconds) for
// the manifest's Partition.
type Partition struct {
	Start int64  `json:"start"`
	Key   string `json:"key"`
}

// Covering are the partitions holding rows written in [from, to); a zero
// bound is open.
func (m Manifest) Covering(from, to time.Time) []Partition {
	var out []Partition
	for _, partition := range m.Partitions {
		if m.Partition > 0 && !from.IsZero() && partition.Start+int64(m.Partition) <= from.UnixNano() {
			continue
		}
		if m.Partition > 0 && !to.IsZero() && partition.Start >= to.UnixNano() {
			continue
		}
		out = append(out, partition)
	}
	return out
}

func (m Manifest) partition(start int64) (Partition, bool) {
	index := slices.IndexFunc(m.Partitions, func(p Partition) bool { return p.Start == start })
	if index < 0 {
		return Partition{}, false
	}
	return m.Partitions[index], true
}

// Dir is where tier's objects live under prefix.
func Dir(prefix, tier string) string { return path.Join(prefix, "_sqlite", tier) + "/" }

func manifestKey(prefix, tier string, gen int64) string {
	return Dir(prefix, tier) + fmt.Sprintf("%019d%s", gen, manifestSuffix)
}

// dbKey names an upload; the random token keeps two attempts at the same
// generation and instant from sharing a name, so a loser deletes only its own.
func dbKey(prefix, tier string, start, gen int64, writtenAt time.Time) (string, error) {
	token := make([]byte, 4)
	if _, err := rand.Read(token); err != nil {
		return "", err
	}
	return Dir(prefix, tier) + fmt.Sprintf("%020d-%019d-%020d-%s%s", start, gen, writtenAt.UnixNano(), hex.EncodeToString(token), dbSuffix), nil
}

// dbWrittenAt is when the db at key was written, or false for another key.
func dbWrittenAt(key string) (int64, bool) {
	parts := strings.Split(strings.TrimSuffix(path.Base(key), dbSuffix), "-")
	if !strings.HasSuffix(key, dbSuffix) || len(parts) != 4 {
		return 0, false
	}
	at, err := strconv.ParseInt(parts[2], 10, 64)
	return at, err == nil
}

// Latest reads tier's highest committed manifest; a tier nothing committed
// yet is the empty generation 0.
func Latest(ctx context.Context, store chunklog.Store, prefix, tier string) (Manifest, error) {
	for attempt := 0; attempt < manifestReads; attempt++ {
		keys, err := store.List(ctx, Dir(prefix, tier))
		if err != nil {
			return Manifest{}, err
		}
		manifests := slices.DeleteFunc(keys, func(key string) bool { return !strings.HasSuffix(key, manifestSuffix) })
		if len(manifests) == 0 {
			return Manifest{Tier: tier}, nil
		}
		manifest, err := readManifest(ctx, store, manifests[len(manifests)-1])
		if !errors.Is(err, chunklog.ErrNotFound) {
			return manifest, err
		}
	}
	return Manifest{}, fmt.Errorf("sqlite tier %s: manifests kept changing while read %d times", tier, manifestReads)
}

func readManifest(ctx context.Context, store chunklog.Store, key string) (Manifest, error) {
	body, err := store.Get(ctx, key)
	if err != nil {
		return Manifest{}, err
	}
	data, err := io.ReadAll(body)
	if err = errors.Join(err, body.Close()); err != nil {
		return Manifest{}, fmt.Errorf("sqlite tier manifest %s: %w", key, err)
	}
	var manifest Manifest
	if err := json.Unmarshal(data, &manifest); err != nil {
		return Manifest{}, fmt.Errorf("sqlite tier manifest %s: %w", key, err)
	}
	return manifest, nil
}
