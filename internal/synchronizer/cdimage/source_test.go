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

func TestResolveLinks(t *testing.T) {
	listing := `drwxr-xr-x          4,096 2026/04/23 12:34:56 noble
-rw-r--r--            100 2026/04/23 12:34:56 noble/ubuntu-24.04.5-desktop-amd64.iso
lrwxrwxrwx              0 2026/04/23 12:34:56 noble/ubuntu-24.04.3-desktop-amd64.iso -> ../.pool/ubuntu-24.04.3-desktop-amd64.iso
-rw-r--r--            200 2026/04/23 13:00:00 .pool/ubuntu-24.04.3-desktop-amd64.iso
lrwxrwxrwx              0 2026/04/23 12:34:56 noble/chain.iso -> ubuntu-24.04.3-desktop-amd64.iso
lrwxrwxrwx              0 2026/04/23 12:34:56 24.04 -> noble
lrwxrwxrwx              0 2026/04/23 12:34:56 noble/dangling.iso -> ../.pool/missing.iso
`
	files, issues := ParseListing(strings.NewReader(listing))
	if len(issues) > 0 {
		t.Fatalf("ParseListing: %v", issues)
	}
	resolved, issues := ResolveLinks(files)
	if len(issues) != 1 || !strings.Contains(issues[0].Error(), "dangling symlink") {
		t.Fatalf("ResolveLinks issues = %v; want one dangling link", issues)
	}
	byPath := make(map[string]SourceFile)
	for _, file := range resolved {
		byPath[file.Path] = file
	}
	if _, ok := byPath["24.04"]; ok {
		t.Error("directory symlink was not dropped")
	}
	if _, ok := byPath["noble/dangling.iso"]; ok {
		t.Error("dangling symlink was kept")
	}
	target := byPath[".pool/ubuntu-24.04.3-desktop-amd64.iso"]
	if !target.Regular() || target.Size != 200 {
		t.Errorf("pool target = %+v", target)
	}
	link := byPath["noble/ubuntu-24.04.3-desktop-amd64.iso"]
	if !link.IsLink || !link.LinkResolved || !link.Regular() || link.Size != 200 {
		t.Errorf("file symlink = %+v; want resolved size 200", link)
	}
	if !link.MTime.Equal(time.Date(2026, 4, 23, 13, 0, 0, 0, time.UTC)) {
		t.Errorf("file symlink mtime = %v; want the target's", link.MTime)
	}
	chain := byPath["noble/chain.iso"]
	if !chain.LinkResolved || chain.Size != 200 {
		t.Errorf("symlink chain = %+v; want the final target metadata", chain)
	}
}

func TestSelectSourceLayouts(t *testing.T) {
	cases := []struct {
		layout string
		path   string
		want   bool
	}{
		{layoutCDImage, "ubuntu/releases/24.04/release/ubuntu-24.04.5-desktop-amd64.iso", true},
		{layoutReleases, "noble/ubuntu-24.04.5-desktop-amd64.iso", true},
		{layoutReleases, "noble/SHA256SUMS", true},
		{layoutReleases, "include/foo", false},
		{layoutReleases, "streams/foo", false},
		{layoutReleases, "cdicons/foo", false},
		{layoutReleases, ".pool/foo", false},
		{layoutReleases, ".trace/foo", false},
		{layoutReleases, "netboot/foo", false},
		{layoutReleases, "noble/netboot/amd64/linux", false},
		{layoutOldReleases, "trusty/ubuntu-14.04.6-desktop-amd64.iso", true},
		{layoutOldReleases, "kubuntu/10.10/kubuntu-10.10-beta-desktop-amd64.iso", true},
		{layoutOldReleases, "ubuntustudio/jaunty/release/ubuntustudio-9.04-alternate-amd64.iso", true},
		{layoutOldReleases, "lubuntu/releases/disco/release/lubuntu-19.04-desktop-amd64.iso", true},
		{layoutOldReleases, "kubuntu/ports/releases/jaunty/release/kubuntu-9.04-alternate-hppa.iso", true},
		{layoutOldReleases, "releases/jaunty/release/ubuntu-9.04-dvd-amd64.iso", true},
		{layoutOldReleases, "ports/releases/gutsy/release/ubuntu-7.10-alternate-hppa.iso", true},
		{layoutOldReleases, "trusty/SHA256SUMS", true},
		{layoutOldReleases, "trusty/SHA256SUMS.gpg", true},
		{layoutOldReleases, ".pool/foo.iso", false},
		{layoutOldReleases, "trusty/.hidden", false},
		{layoutOldReleases, "trusty/source/foo.iso", false},
		{layoutOldReleases, "alpha-1/foo.iso", false},
		{layoutOldReleases, "trusty/beta-2/foo.iso", false},
		{layoutOldReleases, "pre-alpha/foo.iso", false},
		{layoutOldReleases, "pre-beta/foo.iso", false},
		{layoutOldReleases, "snapshot.1/foo.iso", false},
		{layoutOldReleases, "netboot/foo", false},
		{layoutOldReleases, "mobile/foo.iso", false},
		{layoutOldReleases, "ubuntu-core/releases/precise/release/ubuntu-core-12.04-core-amd64.tar.gz", false},
		{layoutOldReleases, "ubuntu-server/trusty/ubuntu-server-14.04-server-amd64.iso", false},
		{layoutOldReleases, "trusty/HEADER.html", false},
		{layoutOldReleases, "trusty/FOOTER.html", false},
		{layoutOldReleases, "trusty/index.html", false},
		{layoutOldReleases, "trusty/robots.txt", false},
		{layoutOldReleases, "trusty/favicon.ico", false},
		{layoutOldReleases, "trusty/CHECKSUMS", false},
		{layoutOldReleases, "trusty/MD5SUMS", false},
		{layoutOldReleases, "trusty/SHA1SUMS", false},
		{layoutOldReleases, "trusty/SHA512SUMS", false},
		{layoutOldReleases, "trusty/wubi.exe", false},
		{layoutOldReleases, "trusty/foo.iso.md5sum", false},
	}
	for _, tc := range cases {
		if got := IsReleasedPathFor(tc.layout, tc.path); got != tc.want {
			t.Errorf("IsReleasedPathFor(%q, %q) = %v; want %v", tc.layout, tc.path, got, tc.want)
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
