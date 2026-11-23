package cdimage

import (
	"slices"
	"strings"
	"testing"
	"time"
)

func TestParseListing(t *testing.T) {
	listing := `drwxr-xr-x          4,096 2026/04/23 12:34:56 .
drwxr-xr-x          4,096 2026/04/23 12:34:56 ubuntu
drwxr-xr-x          4,096 2026/04/23 12:34:56 ubuntu/releases
-rw-r--r--  1,234,567,890 2026/04/23 12:34:56 ubuntu/releases/24.04/release/ubuntu-24.04.5-desktop-amd64.iso
lrwxrwxrwx              0 2026/04/23 12:34:56 ubuntu-core/24/stable/current -> 20261015.1
`
	files, issues := ParseListing(strings.NewReader(listing))
	if len(issues) > 0 {
		t.Fatalf("ParseListing: %v", issues)
	}
	if len(files) != 5 {
		t.Fatalf("files = %+v; want 5 entries", files)
	}
	if !files[0].IsDir || files[0].Path != "" {
		t.Errorf("root entry = %+v", files[0])
	}
	iso := files[3]
	if iso.IsDir || iso.IsLink || iso.Size != 1234567890 || iso.Path != "ubuntu/releases/24.04/release/ubuntu-24.04.5-desktop-amd64.iso" {
		t.Errorf("iso entry = %+v", iso)
	}
	wantTime := time.Date(2026, 4, 23, 12, 34, 56, 0, time.UTC)
	if !iso.MTime.Equal(wantTime) {
		t.Errorf("iso mtime = %v; want %v", iso.MTime, wantTime)
	}
	link := files[4]
	if !link.IsLink || link.Path != "ubuntu-core/24/stable/current" || link.LinkTo != "20261015.1" {
		t.Errorf("link entry = %+v", link)
	}
}

func TestParseListingReportsAllIssues(t *testing.T) {
	listing := `-rw-r--r-- 10 not-a-date ubuntu/releases/24.04/release/bad.iso
-rw-r--r-- 20 2026/04/23 12:34:56 ubuntu/releases/24.04/release/good.iso
garbage
`
	files, issues := ParseListing(strings.NewReader(listing))
	if len(issues) != 2 {
		t.Fatalf("ParseListing issues = %v; want 2", issues)
	}
	if len(files) != 1 || files[0].Path != "ubuntu/releases/24.04/release/good.iso" {
		t.Errorf("files = %+v; want the one valid entry", files)
	}
	for _, want := range []string{"listing line 1:", "listing line 3:"} {
		if !slices.ContainsFunc(issues, func(issue error) bool { return strings.HasPrefix(issue.Error(), want) }) {
			t.Errorf("issues = %v; want one starting with %q", issues, want)
		}
	}
}

func TestSelectReleasedPaths(t *testing.T) {
	cases := map[string]bool{
		"ubuntu/releases/24.04/release/ubuntu-24.04.5-desktop-amd64.iso":            true,
		"ubuntu/releases/noble/release/SHA256SUMS":                                  true,
		"ubuntu/releases/24.04/release/ubuntu-24.04.5-netboot-arm64.tar.gz":         true,
		"ubuntu-core/24/stable/20261015.1/ubuntu-core-24-amd64.img.xz":              true,
		"ubuntu-core/24/stable/current/ubuntu-core-24-amd64.img.xz":                 true,
		"ubuntu/releases/24.04/release/netboot/amd64/linux":                         false,
		"netboot/noble/amd64/linux":                                                 false,
		"ubuntu-server/noble/daily-live/current/noble-live-server-amd64.iso":        false,
		"ubuntu/releases/24.04/daily-live/current/ubuntu-24.04.5-desktop-amd64.iso": false,
		"ubuntu-wsl/noble/daily-live/current/noble-wsl-amd64.wsl":                   false,
		"HEADER.html": false,
	}
	for path, want := range cases {
		if got := IsReleasedPath(path); got != want {
			t.Errorf("IsReleasedPath(%q) = %v; want %v", path, got, want)
		}
	}
}

func TestSelectSkipsDirectoriesAndLinks(t *testing.T) {
	files := []SourceFile{
		{Path: "ubuntu/releases/24.04/release", IsDir: true},
		{Path: "ubuntu/releases/24.04/release/current", IsLink: true},
		{Path: "ubuntu/releases/24.04/release/ubuntu-24.04.5-desktop-amd64.iso"},
		{Path: "netboot/noble/amd64/linux"},
		{Path: "ubuntu-core/24/stable/20261015.1/ubuntu-core-24-amd64.img.xz"},
		{Path: "ubuntu-core/24/stable/current/ubuntu-core-24-amd64.img.xz"},
	}
	got := Select(files)
	if len(got) != 2 ||
		got[0].Path != "ubuntu/releases/24.04/release/ubuntu-24.04.5-desktop-amd64.iso" ||
		got[1].Path != "ubuntu-core/24/stable/20261015.1/ubuntu-core-24-amd64.img.xz" {
		t.Errorf("Select = %+v", got)
	}
}
