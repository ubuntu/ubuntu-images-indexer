package vfs

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"strings"
	"sync"

	"github.com/ubuntu/ubimi/internal/storage"
)

// metadataSuffix names the companion file generated next to every image. Its
// tags say whether the image is still supported or has reached end of life.
const metadataSuffix = ".metadata.json"

// endOfLifeTag is the metadata tag marking an image whose series is past end of
// life.
const endOfLifeTag = "end-of-life"

// maxMetadataSize bounds how much of a metadata companion is read. The files
// are tiny; anything larger is not a companion we understand.
const maxMetadataSize = 1 << 20

// metadataKey identifies an image object independently of a particular layout.
type metadataKey struct {
	container string
	object    string
}

// metadataCache remembers the end-of-life status of images for one index
// snapshot. Metadata companions are read from storage lazily, once per image
// and snapshot, because only the HTTP views need to filter them.
type metadataCache struct {
	mu      sync.Mutex
	version uint64
	eol     map[metadataKey]bool
}

// IsEndOfLife reports whether the image object in container carries the
// end-of-life tag in its metadata companion. An image without a companion, or
// whose companion cannot be read or parsed, is considered supported.
func (c *Catalog) IsEndOfLife(ctx context.Context, st storage.Storage, container, object string) bool {
	version := c.idx.Version()

	c.meta.mu.Lock()
	if c.meta.version != version || c.meta.eol == nil {
		c.meta.version = version
		c.meta.eol = make(map[metadataKey]bool)
	}
	key := metadataKey{container: container, object: object}
	if eol, ok := c.meta.eol[key]; ok {
		c.meta.mu.Unlock()
		return eol
	}
	c.meta.mu.Unlock()

	eol := c.readEndOfLife(ctx, st, container, object)

	c.meta.mu.Lock()
	if c.meta.version == version {
		c.meta.eol[key] = eol
	}
	c.meta.mu.Unlock()
	return eol
}

// readEndOfLife reads and parses the metadata companion of an image.
func (c *Catalog) readEndOfLife(ctx context.Context, st storage.Storage, container, object string) bool {
	name := object + metadataSuffix
	if _, ok := c.idx.Lookup(container, name); !ok {
		return false
	}

	rc, err := st.Open(ctx, container, name, 0)
	if err != nil {
		slog.Warn("read image metadata", "container", container, "object", name, "err", err)
		return false
	}
	defer rc.Close()

	data, err := io.ReadAll(io.LimitReader(rc, maxMetadataSize))
	if err != nil {
		slog.Warn("read image metadata", "container", container, "object", name, "err", err)
		return false
	}
	var meta struct {
		Tags []string `json:"tags"`
	}
	if err := json.Unmarshal(data, &meta); err != nil {
		slog.Warn("parse image metadata", "container", container, "object", name, "err", err)
		return false
	}
	for _, tag := range meta.Tags {
		if strings.EqualFold(tag, endOfLifeTag) {
			return true
		}
	}
	return false
}

// IsEndOfLife reports whether the object in container is an end-of-life image
// in v's view of the tree.
func (v *View) IsEndOfLife(container, object string) bool {
	return v.cat.IsEndOfLife(v.ctx, v.st, container, object)
}
