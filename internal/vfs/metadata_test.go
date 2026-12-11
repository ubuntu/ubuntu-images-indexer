package vfs

import (
	"context"
	"testing"

	"github.com/ubuntu/ubimi/internal/index"
	"github.com/ubuntu/ubimi/internal/storage"
)

func TestIsEndOfLife(t *testing.T) {
	const image = "24.04.6/ubuntu/ubuntu_desktop_24.04.6_amd64_20240418.iso"

	cases := map[string]struct {
		metadata string
		want     bool
	}{
		"supported image": {
			metadata: `{"tags": ["canonical", "supported"]}`,
			want:     false,
		},
		"end of life image": {
			metadata: `{"tags": ["canonical", "supported", "end-of-life"]}`,
			want:     true,
		},
		"end of life tag ignores case": {
			metadata: `{"tags": ["canonical", "End-Of-Life"]}`,
			want:     true,
		},
		"missing metadata means supported": {
			metadata: "",
			want:     false,
		},
		"malformed metadata means supported": {
			metadata: `{"tags":`,
			want:     false,
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			objects := map[string][]storage.Object{
				"noble": {{Name: image}},
			}
			content := map[string]string{"noble/" + image: "image"}
			if tc.metadata != "" {
				objects["noble"] = append(objects["noble"], storage.Object{Name: image + index.MetadataSuffix})
				content["noble/"+image+index.MetadataSuffix] = tc.metadata
			}
			st := fakeStorage{objects: objects, content: content}
			idx := index.New()
			if err := idx.Refresh(context.Background(), st); err != nil {
				t.Fatal(err)
			}
			v := NewCatalog(idx).View(context.Background(), st, LayoutImages)

			if got := v.IsEndOfLife("noble", image); got != tc.want {
				t.Errorf("IsEndOfLife = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestIsEndOfLifeReadsNewMetadata checks that a metadata companion appearing
// in a later index snapshot is read when the image is first discovered with it.
func TestIsEndOfLifeReadsNewMetadata(t *testing.T) {
	const image = "24.04.6/ubuntu/ubuntu_desktop_24.04.6_amd64_20240418.iso"

	st := fakeStorage{
		objects: map[string][]storage.Object{"noble": {{Name: image}}},
		content: map[string]string{"noble/" + image: "image"},
	}
	idx := index.New()
	if err := idx.Refresh(context.Background(), st); err != nil {
		t.Fatal(err)
	}
	v := NewCatalog(idx).View(context.Background(), st, LayoutImages)

	if v.IsEndOfLife("noble", image) {
		t.Fatal("image without metadata reported end of life")
	}

	st.objects["noble"] = append(st.objects["noble"], storage.Object{Name: image + index.MetadataSuffix})
	st.content["noble/"+image+index.MetadataSuffix] = `{"tags": ["end-of-life"]}`
	if err := idx.Refresh(context.Background(), st); err != nil {
		t.Fatal(err)
	}
	if !v.IsEndOfLife("noble", image) {
		t.Error("image with end-of-life metadata still reported supported")
	}
}
