package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ubuntu/ubimi/internal/storage"
	"github.com/ubuntu/ubimi/internal/vfs"
)

func searchTestServer(t *testing.T) *Server {
	t.Helper()
	st := fakeStorage{objects: map[string][]storage.Object{
		"noble": {
			{Name: "24.04.3/ubuntu/ubuntu_desktop_24.04.3_amd64_20240418.iso", Size: 2048},
			{Name: "24.04.3/ubuntu/ubuntu_desktop_24.04.3_amd64_20240418.iso.sha256", Size: 64},
			{Name: "24.04.3/ubuntu/ubuntu_desktop_24.04.3_arm64_20240418.iso", Size: 2048},
			{Name: "24.04.3/kubuntu/kubuntu_desktop_24.04.3_amd64_20240418.iso", Size: 2048},
		},
		"resolute": {
			{Name: "26.04/ubuntu/ubuntu_desktop_26.04_amd64_20260418.iso", Size: 2048},
		},
	}}
	return newServer(t, st, nil)
}

func search(t *testing.T, s *Server, target string) string {
	t.Helper()
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, target, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s status = %d, want 200", target, rec.Code)
	}
	return rec.Body.String()
}

func TestSearchListsImagesWithDirectAndFolderLinks(t *testing.T) {
	body := search(t, searchTestServer(t), "/search")

	if !strings.Contains(body, `href="https://store/noble/24.04.3/ubuntu/ubuntu_desktop_24.04.3_amd64_20240418.iso"`) {
		t.Errorf("search missing direct image link: %s", body)
	}
	if !strings.Contains(body, `href="/noble/24.04.3/ubuntu/"`) {
		t.Errorf("search missing folder link: %s", body)
	}
	if strings.Contains(body, "ubuntu_desktop_24.04.3_amd64_20240418.iso.sha256") {
		t.Errorf("search listed a companion checksum: %s", body)
	}
}

func TestSearchFilters(t *testing.T) {
	s := searchTestServer(t)
	cases := map[string]string{
		"?q=kubuntu":                   "kubuntu_desktop_24.04.3_amd64_20240418.iso",
		"?release=noble&arch=arm64":    "ubuntu_desktop_24.04.3_arm64_20240418.iso",
		"?series=26.04&product=ubuntu": "ubuntu_desktop_26.04_amd64_20260418.iso",
	}
	for query, want := range cases {
		body := search(t, s, "/search"+query)
		if !strings.Contains(body, want) {
			t.Errorf("%s missing %q", query, want)
		}
	}

	body := search(t, s, "/search?release=noble&arch=arm64")
	for _, unwanted := range []string{
		"ubuntu_desktop_24.04.3_amd64_20240418.iso",
		"kubuntu_desktop_24.04.3_amd64_20240418.iso",
		"ubuntu_desktop_26.04_amd64_20260418.iso",
	} {
		if strings.Contains(body, unwanted) {
			t.Errorf("filtered search still contains %q: %s", unwanted, body)
		}
	}
}

func TestSearchDropdownsListIndexValues(t *testing.T) {
	body := search(t, searchTestServer(t), "/search?series=noble&project=kubuntu&arch=amd64")

	for _, want := range []string{
		`<select name="series">`,
		`<option value="noble" selected>noble</option>`,
		`<option value="resolute">resolute</option>`,
		`<option value="kubuntu" selected>kubuntu</option>`,
		`<option value="ubuntu">ubuntu</option>`,
		`<option value="amd64" selected>amd64</option>`,
		`<option value="arm64">arm64</option>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("search dropdowns missing %q: %s", want, body)
		}
	}
}

func TestListingDropdownsListIndexValues(t *testing.T) {
	body := search(t, searchTestServer(t), "/noble/")

	for _, want := range []string{
		`<option value="noble">noble</option>`,
		`<option value="resolute">resolute</option>`,
		`<option value="kubuntu">kubuntu</option>`,
		`<option value="ubuntu">ubuntu</option>`,
		`<option value="amd64">amd64</option>`,
		`<option value="arm64">arm64</option>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("listing dropdowns missing %q: %s", want, body)
		}
	}
}

// endOfLifeTestServer holds one end-of-life image, one supported image with
// metadata and one image without a metadata companion.
func endOfLifeTestServer(t *testing.T) *Server {
	t.Helper()
	const (
		eol       = "24.04.6/ubuntu/ubuntu_desktop_24.04.6_amd64_20240418.iso"
		supported = "24.04.5/ubuntu/ubuntu_desktop_24.04.5_amd64_20240418.iso"
		noMeta    = "24.04.4/kubuntu/kubuntu_desktop_24.04.4_amd64_20240418.iso"
	)
	st := fakeStorage{
		objects: map[string][]storage.Object{
			"noble": {
				{Name: eol, Size: 2048},
				{Name: eol + ".metadata.json", Size: 64},
				{Name: eol + ".sha256", Size: 64},
				{Name: supported, Size: 2048},
				{Name: supported + ".metadata.json", Size: 64},
				{Name: supported + ".sha256", Size: 64},
				{Name: noMeta, Size: 2048},
			},
		},
		content: map[string]string{
			"noble/" + eol + ".metadata.json":       `{"tags": ["canonical", "supported", "end-of-life"]}`,
			"noble/" + supported + ".metadata.json": `{"tags": ["canonical", "supported"]}`,
		},
	}
	return newServer(t, st, nil)
}

func TestSearchHidesEndOfLifeByDefault(t *testing.T) {
	s := endOfLifeTestServer(t)
	const eol = "ubuntu_desktop_24.04.6_amd64_20240418.iso"

	body := search(t, s, "/search")
	if strings.Contains(body, eol) {
		t.Errorf("search displayed an end-of-life image by default: %s", body)
	}
	for _, want := range []string{
		"ubuntu_desktop_24.04.5_amd64_20240418.iso",
		"kubuntu_desktop_24.04.4_amd64_20240418.iso",
		`type="checkbox" name="show-eol"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("search missing %q: %s", want, body)
		}
	}

	body = search(t, s, "/search?show-eol=1")
	if !strings.Contains(body, eol) {
		t.Errorf("search with show-eol missing the end-of-life image: %s", body)
	}
	if !strings.Contains(body, `type="checkbox" name="show-eol" value="1" checked`) {
		t.Errorf("end-of-life checkbox is not checked: %s", body)
	}
}

func TestListingHidesEndOfLifeByDefault(t *testing.T) {
	s := endOfLifeTestServer(t)
	const dir = "/noble/24.04.6/ubuntu/"
	const eol = "ubuntu_desktop_24.04.6_amd64_20240418.iso"

	body := search(t, s, dir)
	for _, hidden := range []string{
		`>` + eol + `<`,
		eol + ".metadata.json",
		eol + ".sha256",
	} {
		if strings.Contains(body, hidden) {
			t.Errorf("listing displayed end-of-life companion %q by default: %s", hidden, body)
		}
	}
	if !strings.Contains(body, `type="checkbox" name="show-eol"`) {
		t.Errorf("listing missing the end-of-life checkbox: %s", body)
	}

	// The folder that only carried the end-of-life image is hidden from its
	// parents, including through the nested release directory.
	if body := search(t, s, "/noble/24.04.6/"); strings.Contains(body, `>ubuntu/</a>`) {
		t.Errorf("release listing still shows the empty product folder: %s", body)
	}
	if body := search(t, s, "/noble/"); strings.Contains(body, `>24.04.6/</a>`) {
		t.Errorf("series listing still shows the empty release folder: %s", body)
	}
	// A supported image keeps its folder and companions visible.
	body = search(t, s, "/noble/24.04.5/ubuntu/")
	for _, want := range []string{
		"ubuntu_desktop_24.04.5_amd64_20240418.iso",
		"ubuntu_desktop_24.04.5_amd64_20240418.iso.metadata.json",
		"ubuntu_desktop_24.04.5_amd64_20240418.iso.sha256",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("supported folder missing %q: %s", want, body)
		}
	}

	body = search(t, s, dir+"?show-eol=1")
	for _, want := range []string{
		eol,
		eol + ".metadata.json",
		eol + ".sha256",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("listing with show-eol missing %q: %s", want, body)
		}
	}
}

func TestSearchOnLegacyHost(t *testing.T) {
	st := fakeStorage{objects: map[string][]storage.Object{
		"noble": {
			{Name: "24.04.3/ubuntu/ubuntu_desktop_24.04.3_amd64_20240418.iso", Size: 2048},
		},
	}}
	s := newServer(t, st, map[string]vfs.Layout{"cdimage.ubuntu.com": vfs.LayoutCDImage})
	req := httptest.NewRequest(http.MethodGet, "/search?q=desktop", nil)
	req.Host = "cdimage.ubuntu.com"
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, `href="/ubuntu/releases/24.04/release/"`) {
		t.Errorf("legacy search missing legacy folder link: %s", body)
	}
	if !strings.Contains(body, `href="https://store/noble/24.04.3/ubuntu/ubuntu_desktop_24.04.3_amd64_20240418.iso"`) {
		t.Errorf("legacy search missing direct image link: %s", body)
	}
}
