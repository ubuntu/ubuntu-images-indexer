package index

import (
	"context"
	"io"
	"strings"
	"testing"

	"github.com/ubuntu/ubimi/internal/storage"
)

type countingStorage struct {
	fakeStorage
	content map[string]string
	opens   int
}

func (c *countingStorage) Open(_ context.Context, container, object string, offset int64) (io.ReadCloser, error) {
	c.opens++
	data := c.content[container+"/"+object]
	if offset > 0 {
		data = data[offset:]
	}
	return io.NopCloser(strings.NewReader(data)), nil
}

func TestRefreshReadsMetadataOnce(t *testing.T) {
	const (
		first  = "24.04.6/ubuntu/ubuntu_desktop_24.04.6_amd64_20240418.iso"
		second = "24.04.5/ubuntu/ubuntu_desktop_24.04.5_amd64_20240418.iso"
	)
	st := &countingStorage{
		fakeStorage: fakeStorage{objects: map[string][]storage.Object{
			"noble": {
				{Name: first},
				{Name: first + MetadataSuffix},
			},
		}},
		content: map[string]string{
			"noble/" + first + MetadataSuffix: `{"tags": ["canonical", "supported", "end-of-life"]}`,
		},
	}
	idx := New()
	if err := idx.Refresh(context.Background(), st); err != nil {
		t.Fatalf("Refresh: %v", err)
	}
	if st.opens != 1 {
		t.Fatalf("first refresh opened metadata %d times, want 1", st.opens)
	}
	tags, ok := idx.MetadataTags("noble", first)
	if !ok || len(tags) != 3 || tags[2] != "end-of-life" {
		t.Errorf("MetadataTags = %v, %v", tags, ok)
	}

	// A second crawl of the same tree must not reread the companion.
	if err := idx.Refresh(context.Background(), st); err != nil {
		t.Fatalf("second Refresh: %v", err)
	}
	if st.opens != 1 {
		t.Errorf("second refresh opened metadata %d times, want 1", st.opens)
	}

	// Only the image discovered by the later refresh is read.
	st.objects["noble"] = append(st.objects["noble"],
		storage.Object{Name: second},
		storage.Object{Name: second + MetadataSuffix},
	)
	st.content["noble/"+second+MetadataSuffix] = `{"tags": ["canonical", "supported"]}`
	if err := idx.Refresh(context.Background(), st); err != nil {
		t.Fatalf("third Refresh: %v", err)
	}
	if st.opens != 2 {
		t.Errorf("third refresh opened metadata %d times, want 2", st.opens)
	}
	if tags, ok := idx.MetadataTags("noble", second); !ok || len(tags) != 2 {
		t.Errorf("second image MetadataTags = %v, %v", tags, ok)
	}
}

func TestMetadataTagsMissingImage(t *testing.T) {
	idx := New()
	if _, ok := idx.MetadataTags("noble", "missing"); ok {
		t.Error("MetadataTags reported tags for an unknown image")
	}
}
