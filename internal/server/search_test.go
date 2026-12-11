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
