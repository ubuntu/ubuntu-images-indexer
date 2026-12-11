package vfs

import (
	"context"
	"strings"

	"github.com/ubuntu/ubimi/internal/storage"
)

// endOfLifeTag is the metadata tag marking an image whose series is past end of
// life.
const endOfLifeTag = "end-of-life"

// IsEndOfLife reports whether the image object in container carries the
// end-of-life tag in its metadata companion. An image without a companion, or
// whose companion could not be read, is considered supported.
func (c *Catalog) IsEndOfLife(ctx context.Context, st storage.Storage, container, object string) bool {
	tags, ok := c.idx.MetadataTags(container, object)
	if !ok {
		return false
	}
	for _, tag := range tags {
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
