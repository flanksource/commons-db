package engine

import (
	"container/list"
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/flanksource/commons-db/recordstore/chunklog"
)

const cachedSuffix = ".db"

// diskCache keeps downloaded partition dbs as files named by their object
// key, least recently used evicted first once they exceed limit bytes. Keys
// are immutable, so a cached file is never stale.
type diskCache struct {
	dir   string
	limit int64
	store chunklog.Store

	mu      sync.Mutex
	size    int64
	entries map[string]*list.Element
	order   *list.List
}

type cachedFile struct {
	key  string
	size int64
}

// openCache indexes the files a previous engine left in dir, oldest first.
func openCache(dir string, limit int64, store chunklog.Store) (*diskCache, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("chunklog engine: cache directory: %w", err)
	}
	c := &diskCache{dir: dir, limit: limit, store: store, entries: map[string]*list.Element{}, order: list.New()}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("chunklog engine: cache directory: %w", err)
	}
	var found []os.FileInfo
	for _, entry := range entries {
		info, err := entry.Info()
		if err != nil {
			return nil, err
		}
		if info.Mode().IsRegular() && strings.HasSuffix(entry.Name(), cachedSuffix) {
			found = append(found, info)
		}
	}
	slices.SortFunc(found, func(a, b os.FileInfo) int { return a.ModTime().Compare(b.ModTime()) })
	for _, info := range found {
		key, err := url.PathUnescape(strings.TrimSuffix(info.Name(), cachedSuffix))
		if err != nil {
			return nil, fmt.Errorf("chunklog engine: cache file %s: %w", info.Name(), err)
		}
		c.add(key, info.Size())
	}
	return c, nil
}

func (c *diskCache) path(key string) string {
	return filepath.Join(c.dir, url.PathEscape(key)+cachedSuffix)
}

// fetch is the local file holding key, downloaded when not cached. A file
// fetch evicts may already be attached by a running query; unlinking it
// leaves that query reading it.
func (c *diskCache) fetch(ctx context.Context, key string) (string, error) {
	c.mu.Lock()
	element, ok := c.entries[key]
	if ok {
		c.order.MoveToFront(element)
	}
	c.mu.Unlock()
	if ok {
		return c.path(key), nil
	}
	size, err := c.download(ctx, key)
	if err != nil {
		return "", err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.entries[key]; !ok {
		c.add(key, size)
	}
	return c.path(key), c.trim()
}

func (c *diskCache) download(ctx context.Context, key string) (int64, error) {
	body, err := c.store.Get(ctx, key)
	if err != nil {
		return 0, err
	}
	defer func() { _ = body.Close() }()
	file, err := os.CreateTemp(c.dir, ".fetch-*")
	if err != nil {
		return 0, err
	}
	size, err := io.Copy(file, body)
	err = errors.Join(err, file.Close())
	if err == nil {
		err = os.Rename(file.Name(), c.path(key))
	}
	if err != nil {
		return 0, errors.Join(fmt.Errorf("chunklog engine: fetch %s: %w", key, err), removeIfExists(file.Name()))
	}
	return size, nil
}

func (c *diskCache) add(key string, size int64) {
	c.entries[key] = c.order.PushFront(&cachedFile{key: key, size: size})
	c.size += size
}

// trim evicts least recently used files until the cache fits, keeping at
// least the newest.
func (c *diskCache) trim() error {
	for c.size > c.limit && c.order.Len() > 1 {
		if err := c.remove(c.order.Back()); err != nil {
			return err
		}
	}
	return nil
}

// evict removes keys from the cache: what a SQLiteUpdated event removed.
func (c *diskCache) evict(keys ...string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, key := range keys {
		if element, ok := c.entries[key]; ok {
			if err := c.remove(element); err != nil {
				return err
			}
		}
	}
	return nil
}

func (c *diskCache) remove(element *list.Element) error {
	cached := element.Value.(*cachedFile)
	c.order.Remove(element)
	delete(c.entries, cached.key)
	c.size -= cached.size
	return removeIfExists(c.path(cached.key))
}

func removeIfExists(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}
