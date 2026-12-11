package index

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"strings"

	"github.com/ubuntu/ubimi/internal/storage"
)

// MetadataSuffix names the companion file generated next to every image.
const MetadataSuffix = ".metadata.json"

// maxMetadataSize bounds how much of a metadata companion is read. The files
// are tiny; anything larger is not a companion we understand.
const maxMetadataSize = 1 << 20

// metadataKey identifies the image a metadata companion describes.
type metadataKey struct {
	container string
	object    string
}

// MetadataTags returns the tags recorded in an image's metadata companion, if
// the index has read one.
func (i *Index) MetadataTags(container, object string) ([]string, bool) {
	i.mu.RLock()
	defer i.mu.RUnlock()
	tags, ok := i.tags[metadataKey{container: container, object: object}]
	if !ok {
		return nil, false
	}
	return append([]string(nil), tags...), true
}

// readTags reads the metadata companions present in snap that were not read
// before. previousTags carries the tags of the current snapshot, so a refresh
// only pays for images it discovers for the first time.
func (i *Index) readTags(ctx context.Context, st storage.Storage, snap map[string][]storage.Object, previousTags map[metadataKey][]string) map[metadataKey][]string {
	tags := make(map[metadataKey][]string)
	for container, objects := range snap {
		for _, object := range objects {
			image, ok := strings.CutSuffix(object.Name, MetadataSuffix)
			if !ok || image == "" {
				continue
			}
			key := metadataKey{container: container, object: image}
			if cached, ok := previousTags[key]; ok {
				tags[key] = cached
				continue
			}
			read, err := i.readTagsObject(ctx, st, container, object.Name)
			if err != nil {
				// Keep the image out of the cache so a later refresh can retry
				// reading its companion. Without tags it is supported.
				slog.Warn("read image metadata", "container", container, "object", object.Name, "err", err)
				continue
			}
			tags[key] = read
		}
	}
	return tags
}

// readTagsObject reads and parses one metadata companion.
func (i *Index) readTagsObject(ctx context.Context, st storage.Storage, container, object string) ([]string, error) {
	rc, err := st.Open(ctx, container, object, 0)
	if err != nil {
		return nil, err
	}
	defer rc.Close()

	data, err := io.ReadAll(io.LimitReader(rc, maxMetadataSize))
	if err != nil {
		return nil, err
	}
	var metadata struct {
		Tags []string `json:"tags"`
	}
	if err := json.Unmarshal(data, &metadata); err != nil {
		return nil, err
	}
	return metadata.Tags, nil
}
