// Package index keeps an in-memory snapshot of the object store contents,
// refreshed by a periodic full crawl.
package index

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/ubuntu/ubimi/internal/storage"
)

// Index holds a snapshot of every crawled container, keyed by container name
// and sorted by object name. It is safe for concurrent use.
type Index struct {
	mu      sync.RWMutex
	snap    map[string][]storage.Object
	tags    map[metadataKey][]string
	version uint64
}

// New returns an empty index.
func New() *Index {
	return &Index{
		snap: make(map[string][]storage.Object),
		tags: make(map[metadataKey][]string),
	}
}

// Refresh discovers every container, crawls the objects in each and atomically
// replaces the snapshot. Containers that fail to list retain their previous
// contents; the combined errors are returned but do not disturb the rest of
// the index.
func (i *Index) Refresh(ctx context.Context, st storage.Storage) error {
	start := time.Now()
	version, containers, objects := i.Status()
	slog.Info("index refresh started",
		"version", version,
		"containers", containers,
		"objects", objects,
	)

	names, err := st.Containers(ctx)
	if err != nil {
		err = fmt.Errorf("list containers: %w", err)
		slog.Info("index refresh complete",
			"version", version,
			"containers", containers,
			"objects", objects,
			"duration", time.Since(start),
			"err", err,
		)
		return err
	}

	next := make(map[string][]storage.Object, len(names))
	var errs []error
	for _, c := range names {
		var objs []storage.Object
		err := st.List(ctx, c, func(o storage.Object) error {
			objs = append(objs, o)
			return nil
		})
		if err != nil {
			errs = append(errs, fmt.Errorf("container %s: %w", c, err))
			continue
		}
		slices.SortFunc(objs, func(a, b storage.Object) int { return strings.Compare(a.Name, b.Name) })
		next[c] = objs
	}

	// Failed containers keep their previous contents, and so do their cached
	// metadata tags. Only metadata companions seen for the first time need to
	// be read; later refreshes reuse the tags already in the index.
	i.mu.RLock()
	for _, c := range names {
		if _, ok := next[c]; !ok {
			next[c] = i.snap[c]
		}
	}
	previousTags := make(map[metadataKey][]string, len(i.tags))
	for key, tags := range i.tags {
		previousTags[key] = tags
	}
	i.mu.RUnlock()

	tags := i.readTags(ctx, st, next, previousTags)

	i.mu.Lock()
	i.snap = next
	i.tags = tags
	i.version++
	i.mu.Unlock()

	err = errors.Join(errs...)
	version, containers, objects = i.Status()
	attrs := []any{
		"version", version,
		"containers", containers,
		"objects", objects,
		"duration", time.Since(start),
	}
	if err != nil {
		attrs = append(attrs, "err", err)
	}
	slog.Info("index refresh complete", attrs...)
	return err
}

// Status returns the snapshot version, the number of containers and the total
// number of objects currently held by the index.
func (i *Index) Status() (version uint64, containers, objects int) {
	i.mu.RLock()
	defer i.mu.RUnlock()

	for _, objs := range i.snap {
		objects += len(objs)
	}
	return i.version, len(i.snap), objects
}

// Run refreshes the index every interval until ctx is cancelled.
func (i *Index) Run(ctx context.Context, st storage.Storage, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := i.Refresh(ctx, st); err != nil {
				slog.Error("index refresh", "err", err)
			}
		}
	}
}

// Children returns the objects directly under prefix and the names of the
// immediate sub-directories, both in lexicographic order. prefix is the object
// prefix within container (without a leading slash).
func (i *Index) Children(container, prefix string) (files []storage.Object, dirs []string) {
	prefix = strings.Trim(prefix, "/")
	if prefix != "" {
		prefix += "/"
	}

	i.mu.RLock()
	defer i.mu.RUnlock()
	objs := i.snap[container]
	// The snapshot is sorted, so skip straight to the first object at or after
	// the prefix instead of scanning the whole container.
	start, _ := slices.BinarySearchFunc(objs, prefix, func(o storage.Object, target string) int {
		return strings.Compare(o.Name, target)
	})
	for _, o := range objs[start:] {
		rest, ok := strings.CutPrefix(o.Name, prefix)
		if !ok {
			break
		}
		if rest == "" {
			continue
		}
		if idx := strings.IndexByte(rest, '/'); idx >= 0 {
			if dir := rest[:idx]; len(dirs) == 0 || dirs[len(dirs)-1] != dir {
				dirs = append(dirs, dir)
			}
		} else {
			files = append(files, o)
		}
	}
	return files, dirs
}

// Lookup reports whether container/name is an indexed object.
func (i *Index) Lookup(container, name string) (storage.Object, bool) {
	i.mu.RLock()
	defer i.mu.RUnlock()
	objs := i.snap[container]
	idx, found := slices.BinarySearchFunc(objs, name, func(o storage.Object, target string) int {
		return strings.Compare(o.Name, target)
	})
	if !found {
		return storage.Object{}, false
	}
	return objs[idx], true
}

// Containers returns the names of every indexed container, sorted.
func (i *Index) Containers() []string {
	i.mu.RLock()
	defer i.mu.RUnlock()
	names := make([]string, 0, len(i.snap))
	for c := range i.snap {
		names = append(names, c)
	}
	slices.Sort(names)
	return names
}

// Objects returns a copy of the indexed objects in container.
func (i *Index) Objects(container string) []storage.Object {
	i.mu.RLock()
	defer i.mu.RUnlock()
	return slices.Clone(i.snap[container])
}

// Version returns a counter that increases whenever the snapshot is replaced.
func (i *Index) Version() uint64 {
	i.mu.RLock()
	defer i.mu.RUnlock()
	return i.version
}

// HasContainer reports whether container is present in the snapshot.
func (i *Index) HasContainer(container string) bool {
	i.mu.RLock()
	defer i.mu.RUnlock()
	_, ok := i.snap[container]
	return ok
}
