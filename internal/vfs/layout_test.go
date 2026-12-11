package vfs

import (
	"context"
	"io"
	"io/fs"
	"slices"
	"strings"
	"testing"

	"github.com/ubuntu/ubimi/internal/index"
	"github.com/ubuntu/ubimi/internal/storage"
)

func TestLayoutVirtual(t *testing.T) {
	cases := []struct {
		layout    Layout
		canonical string
		want      []string
	}{
		{LayoutImages, "24.04.3/ubuntu/ubuntu_desktop_24.04.3_amd64_20240418.iso", []string{"noble/24.04.3/ubuntu/ubuntu_desktop_24.04.3_amd64_20240418.iso"}},
		{LayoutReleases, "24.04.3/ubuntu/ubuntu_desktop_24.04.3_amd64_20240418.iso", []string{"24.04/ubuntu-24.04.3-desktop-amd64.iso", "noble/ubuntu-24.04.3-desktop-amd64.iso"}},
		{LayoutReleases, "24.04-beta/ubuntu/ubuntu_desktop_24.04-beta_amd64_20240322.iso", []string{"noble/ubuntu-24.04-beta-desktop-amd64.iso"}},
		{LayoutReleases, "24.04/netboot/amd64/linux", []string{"24.04/netboot/amd64/linux"}},
		{LayoutReleases, "24.04/kubuntu/a.iso", nil},
		{LayoutCDImage, "24.04.3/ubuntu/ubuntu_desktop_24.04.3_amd64_20240418.iso", []string{"ubuntu/releases/24.04/release/ubuntu-24.04.3-desktop-amd64.iso", "ubuntu/releases/noble/release/ubuntu-24.04.3-desktop-amd64.iso"}},
		{LayoutCDImage, "24.04-beta/ubuntu/ubuntu_desktop_24.04-beta_amd64_20240322.iso", []string{"ubuntu/releases/noble/release/ubuntu-24.04-beta-desktop-amd64.iso"}},
		{LayoutCDImage, "24.04.3/ubuntu-base/ubuntu-base_24.04.3_amd64_20240418.tar.gz", []string{"ubuntu-base/releases/24.04/release/ubuntu-base-24.04.3-base-amd64.tar.gz", "ubuntu-base/releases/noble/release/ubuntu-base-24.04.3-base-amd64.tar.gz"}},
		{LayoutCDImage, "24.04.5/ubuntu-mini-iso/ubuntu-mini-iso_24.04.5_amd64_20240418.iso", []string{"ubuntu-mini-iso/releases/24.04/release/ubuntu-mini-iso-24.04.5-mini-iso-amd64.iso", "ubuntu-mini-iso/releases/noble/release/ubuntu-mini-iso-24.04.5-mini-iso-amd64.iso"}},
		{LayoutCDImage, "24.04.3/xubuntu/xubuntu_minimal_24.04.3_amd64_20240418.iso", []string{"xubuntu/releases/24.04/release/xubuntu-24.04.3-minimal-amd64.iso", "xubuntu/releases/noble/release/xubuntu-24.04.3-minimal-amd64.iso"}},
		{LayoutCDImage, "24.04.3/ubuntu-server/ubuntu-server_live_24.04.3_amd64_20240418.iso", []string{
			"ubuntu-server/noble/daily-live/current/noble-live-server-amd64.iso",
			"ubuntu/releases/24.04/release/ubuntu-24.04.3-live-server-amd64.iso",
			"ubuntu/releases/noble/release/ubuntu-24.04.3-live-server-amd64.iso",
		}},
		{LayoutCDImage, "24.04/ubuntu-server/ubuntu-server_preinstalled_24.04_arm64_20240418.img.xz", []string{
			"ubuntu-server/noble/daily-preinstalled/current/noble-preinstalled-server-arm64.img.xz",
			"ubuntu/releases/24.04/release/ubuntu-24.04-preinstalled-server-arm64.img.xz",
			"ubuntu/releases/noble/release/ubuntu-24.04-preinstalled-server-arm64.img.xz",
		}},
		{LayoutCDImage, "24.04/ubuntu-wsl/ubuntu-wsl_24.04_amd64_20240418.wsl", []string{
			"ubuntu-wsl/noble/daily-live/current/noble-wsl-amd64.wsl",
			"ubuntu/releases/24.04/release/ubuntu-24.04-wsl-amd64.wsl",
			"ubuntu/releases/noble/release/ubuntu-24.04-wsl-amd64.wsl",
		}},
		{LayoutReleases, "24.04/ubuntu-server/ubuntu-server_live_24.04_amd64_20240418.iso", []string{"24.04/ubuntu-24.04-live-server-amd64.iso", "noble/ubuntu-24.04-live-server-amd64.iso"}},
		{LayoutReleases, "24.04/ubuntu-wsl/ubuntu-wsl_24.04_amd64_20240418.wsl", []string{"24.04/ubuntu-24.04-wsl-amd64.wsl", "noble/ubuntu-24.04-wsl-amd64.wsl"}},
		{LayoutCDImage, "24.04/ubuntu-core/ubuntu-core_24_amd64_20240419.img.xz", []string{"ubuntu-core/24/stable/current/ubuntu-core-24-amd64.img.xz"}},
		{LayoutCDImage, "24.04/netboot/amd64/linux", []string{"netboot/noble/amd64/linux"}},
		{LayoutCDImage, "24.04.5/ubuntu/ubuntu_netboot_24.04.5_arm64+largemem_20260423-1.tar.gz", []string{
			"ubuntu/releases/24.04/release/ubuntu-24.04.5-netboot-arm64+largemem.tar.gz",
			"ubuntu/releases/noble/release/ubuntu-24.04.5-netboot-arm64+largemem.tar.gz",
		}},
		{LayoutCDImage, "24.04.5/ubuntu/ubuntu_desktop_24.04.5_amd64_20240423-1.iso.manifest", []string{
			"ubuntu/releases/24.04/release/ubuntu-24.04.5-desktop-amd64.iso.manifest",
			"ubuntu/releases/noble/release/ubuntu-24.04.5-desktop-amd64.iso.manifest",
			"ubuntu/releases/24.04/release/ubuntu-24.04.5-desktop-amd64.manifest",
			"ubuntu/releases/noble/release/ubuntu-24.04.5-desktop-amd64.manifest",
		}},
		{LayoutImages, "24.04.5/ubuntu/ubuntu_desktop_24.04.5_amd64_20240423-1.iso.manifest", []string{
			"noble/24.04.5/ubuntu/ubuntu_desktop_24.04.5_amd64_20240423-1.iso.manifest",
		}},
	}
	for _, tc := range cases {
		got := tc.layout.virtual("noble", tc.canonical)
		if strings.Join(got, ",") != strings.Join(tc.want, ",") {
			t.Errorf("%s virtual(%q) = %v; want %v", tc.layout, tc.canonical, got, tc.want)
		}
	}
}

// TestLayoutAliases checks the legacy paths that are not materialised by the
// projection but name the same object, such as dated cdimage build dirs.
func TestLayoutAliases(t *testing.T) {
	cases := []struct {
		layout  Layout
		virtual string
		want    []string
	}{
		{LayoutCDImage, "ubuntu-core/24/stable/20261015.1/ubuntu-core-24-amd64.img.xz", []string{"ubuntu-core/24/stable/current/ubuntu-core-24-amd64.img.xz"}},
		{LayoutCDImage, "ubuntu-server/noble/daily-live/20260908/noble-live-server-amd64.iso", []string{"ubuntu-server/noble/daily-live/current/noble-live-server-amd64.iso"}},
		{LayoutCDImage, "ubuntu-server/noble/daily-live/current/noble-live-server-amd64.iso", nil},
		{LayoutReleases, "24.04/ubuntu-24.04.3-desktop-amd64.iso", nil},
	}
	for _, tc := range cases {
		got := tc.layout.aliases(tc.virtual)
		if strings.Join(got, ",") != strings.Join(tc.want, ",") {
			t.Errorf("%s aliases(%q) = %v; want %v", tc.layout, tc.virtual, got, tc.want)
		}
	}
}

func newLayoutView(t *testing.T, layout Layout) *View {
	t.Helper()
	// The canonical tree is spread across one container per series: the
	// container is the series codename and each object is named
	// {release}/{product}/{path}.
	content := map[string]map[string]string{
		"noble": {
			"24.04.3/ubuntu/ubuntu_desktop_24.04.3_amd64_20240418.iso":             "desktop",
			"24.04.5/ubuntu/ubuntu_desktop_24.04.5_amd64_20240418.iso":             "noble-desktop",
			"24.04.3/ubuntu/ubuntu_desktop_24.04.3_amd64_20240418.iso.sha256":      "sums",
			"24.04.3/ubuntu/ubuntu_desktop_24.04.3_amd64_20240418.iso.sha256.gpg":  "signed sums",
			"24.04.5/ubuntu/ubuntu_desktop_24.04.5_amd64_20240418.iso.sha256":      "sums5",
			"24.04.5/ubuntu/ubuntu_desktop_24.04.5_amd64_20240418.iso.sha256.gpg":  "signed sums5",
			"24.04/ubuntu-server/ubuntu-server_live_24.04_amd64_20240418.iso":      "server",
			"24.04/ubuntu-wsl/ubuntu-wsl_24.04_amd64_20240418.wsl":                 "wsl",
			"24.04.5/ubuntu/ubuntu_netboot_24.04.5_arm64+largemem_20260423.tar.gz": "netboot tarball",
			"24.04/ubuntu-core/ubuntu-core_24_amd64_20240419.img.xz":               "core",
			"24.04/netboot/amd64/linux":                                            "kernel",
			"24.04.3/ubuntu-base/ubuntu-base_24.04.3_amd64_20240418.tar.gz":        "base",
			"24.04.5/kubuntu/kubuntu_desktop_24.04.5_amd64_20240418.iso":           "kubuntu",
		},
		"resolute": {
			"26.04.1/ubuntu/ubuntu_desktop_26.04.1_amd64_20260418.iso": "resolute-desktop",
		},
	}
	objects := map[string][]storage.Object{}
	flat := map[string]string{}
	for container, files := range content {
		for name, body := range files {
			objects[container] = append(objects[container], storage.Object{Name: name, Size: int64(len(body))})
			flat[container+"/"+name] = body
		}
	}
	st := fakeStorage{objects: objects, content: flat}
	idx := index.New()
	if err := idx.Refresh(context.Background(), st); err != nil {
		t.Fatal(err)
	}
	return NewCatalog(idx).View(context.Background(), st, layout)
}

func TestViewResolve(t *testing.T) {
	cases := []struct {
		layout    Layout
		virtual   string
		container string
		object    string
	}{
		{LayoutImages, "noble/24.04.3/ubuntu/ubuntu_desktop_24.04.3_amd64_20240418.iso", "noble", "24.04.3/ubuntu/ubuntu_desktop_24.04.3_amd64_20240418.iso"},
		{LayoutReleases, "24.04/ubuntu-24.04.3-desktop-amd64.iso", "noble", "24.04.3/ubuntu/ubuntu_desktop_24.04.3_amd64_20240418.iso"},
		{LayoutCDImage, "ubuntu/releases/24.04/release/ubuntu-24.04.3-desktop-amd64.iso", "noble", "24.04.3/ubuntu/ubuntu_desktop_24.04.3_amd64_20240418.iso"},
		{LayoutCDImage, "ubuntu/releases/24.04/release/SHA256SUMS", "noble", "24.04.5/ubuntu/ubuntu_desktop_24.04.5_amd64_20240418.iso.sha256"},
		{LayoutCDImage, "ubuntu/releases/24.04/release/SHA256SUMS.gpg", "noble", "24.04.5/ubuntu/ubuntu_desktop_24.04.5_amd64_20240418.iso.sha256.gpg"},
		{LayoutCDImage, "ubuntu/releases/24.04/release/ubuntu-24.04-live-server-amd64.iso", "noble", "24.04/ubuntu-server/ubuntu-server_live_24.04_amd64_20240418.iso"},
		{LayoutCDImage, "ubuntu/releases/noble/release/ubuntu-24.04-live-server-amd64.iso", "noble", "24.04/ubuntu-server/ubuntu-server_live_24.04_amd64_20240418.iso"},
		{LayoutCDImage, "ubuntu/releases/24.04/release/ubuntu-24.04-wsl-amd64.wsl", "noble", "24.04/ubuntu-wsl/ubuntu-wsl_24.04_amd64_20240418.wsl"},
		{LayoutCDImage, "ubuntu/releases/24.04/release/ubuntu-24.04.5-netboot-arm64+largemem.tar.gz", "noble", "24.04.5/ubuntu/ubuntu_netboot_24.04.5_arm64+largemem_20260423.tar.gz"},
		{LayoutCDImage, "ubuntu-core/24/stable/20261015.1/ubuntu-core-24-amd64.img.xz", "noble", "24.04/ubuntu-core/ubuntu-core_24_amd64_20240419.img.xz"},
	}
	for _, tc := range cases {
		v := newLayoutView(t, tc.layout)
		container, object, ok := v.Resolve(tc.virtual)
		if !ok || container != tc.container || object != tc.object {
			t.Errorf("%s Resolve(%q) = %q, %q, %v; want %q, %q, true", tc.layout, tc.virtual, container, object, ok, tc.container, tc.object)
		}
	}
}

func TestViewCDImageTree(t *testing.T) {
	v := newLayoutView(t, LayoutCDImage)
	entries, err := fs.ReadDir(v, "ubuntu")
	if err != nil {
		t.Fatalf("ReadDir ubuntu: %v", err)
	}
	if len(entries) != 1 || entries[0].Name() != "releases" {
		t.Fatalf("ubuntu entries = %v", entries)
	}
	entries, err = fs.ReadDir(v, "ubuntu/releases/24.04/release")
	if err != nil {
		t.Fatalf("ReadDir release: %v", err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	for _, want := range []string{"SHA256SUMS", "SHA256SUMS.gpg", "ubuntu-24.04.3-desktop-amd64.iso.sha256", "ubuntu-24.04.3-desktop-amd64.iso", "ubuntu-24.04.5-desktop-amd64.iso"} {
		if !slices.Contains(names, want) {
			t.Errorf("release entries = %v, missing %q", names, want)
		}
	}
	if got := readFile(t, v, "ubuntu/releases/24.04/release/ubuntu-24.04.3-desktop-amd64.iso"); got != "desktop" {
		t.Errorf("content = %q", got)
	}
	// The folder-level checksums alias the newest per-artifact one served in
	// that directory, as the old cdimage tree served them in every image
	// folder.
	if got := readFile(t, v, "ubuntu/releases/24.04/release/SHA256SUMS"); got != "sums5" {
		t.Errorf("SHA256SUMS content = %q", got)
	}
	if got := readFile(t, v, "ubuntu/releases/24.04/release/SHA256SUMS.gpg"); got != "signed sums5" {
		t.Errorf("SHA256SUMS.gpg content = %q", got)
	}
	if got := readFile(t, v, "ubuntu-server/noble/daily-live/current/noble-live-server-amd64.iso"); got != "server" {
		t.Errorf("daily content = %q", got)
	}
	if got := readFile(t, v, "ubuntu-core/24/stable/20261015.1/ubuntu-core-24-amd64.img.xz"); got != "core" {
		t.Errorf("dated core content = %q", got)
	}
	if got := readFile(t, v, "netboot/noble/amd64/linux"); got != "kernel" {
		t.Errorf("netboot content = %q", got)
	}
}

// TestViewChecksumAliases checks that folder-level checksums are only
// synthesised by the cdimage layout, and only beside an image they belong to.
func TestViewChecksumAliases(t *testing.T) {
	st := fakeStorage{
		objects: map[string][]storage.Object{
			"noble": {
				{Name: "24.04.3/ubuntu/ubuntu_desktop_24.04.3_amd64_20240418.iso"},
				{Name: "24.04.3/ubuntu/ubuntu_desktop_24.04.3_amd64_20240418.iso.sha256"},
				{Name: "24.04.3/lubuntu/lubuntu_desktop_24.04.3_amd64_20240418.iso.sha256"},
			},
		},
		content: map[string]string{"noble/24.04.3/ubuntu/ubuntu_desktop_24.04.3_amd64_20240418.iso.sha256": "sums"},
	}
	idx := index.New()
	if err := idx.Refresh(context.Background(), st); err != nil {
		t.Fatal(err)
	}
	cat := NewCatalog(idx)

	cdimage := cat.View(context.Background(), st, LayoutCDImage)
	if got := readFile(t, cdimage, "ubuntu/releases/24.04/release/SHA256SUMS"); got != "sums" {
		t.Errorf("cdimage SHA256SUMS content = %q", got)
	}
	if _, err := fs.Stat(cdimage, "lubuntu/releases/24.04/release/SHA256SUMS"); err == nil {
		t.Error("cdimage synthesised SHA256SUMS without an image")
	}
	if _, err := fs.Stat(cdimage, "ubuntu/releases/24.04/release/SHA256SUMS.gpg"); err == nil {
		t.Error("cdimage synthesised SHA256SUMS.gpg without a signature")
	}

	releases := cat.View(context.Background(), st, LayoutReleases)
	if got := readFile(t, releases, "24.04/SHA256SUMS"); got != "sums" {
		t.Errorf("releases SHA256SUMS content = %q", got)
	}
	if _, err := fs.Stat(releases, "24.04/SHA256SUMS.gpg"); err == nil {
		t.Error("releases synthesised SHA256SUMS.gpg without a signature")
	}
	old := cat.View(context.Background(), st, LayoutOldReleases)
	if got := readFile(t, old, "24.04/SHA256SUMS"); got != "sums" {
		t.Errorf("old-releases SHA256SUMS content = %q", got)
	}
	images := cat.View(context.Background(), st, LayoutImages)
	if _, err := fs.Stat(images, "noble/24.04.3/ubuntu/SHA256SUMS"); err == nil {
		t.Error("images layout synthesised SHA256SUMS")
	}
}

// TestLayoutOldReleasesVirtual checks the historical archive shapes the old
// layout exposes for official and flavour artifacts.
func TestLayoutOldReleasesVirtual(t *testing.T) {
	cases := []struct {
		canonical string
		want      []string
	}{
		{
			"24.04.3/ubuntu/ubuntu_desktop_24.04.3_amd64_20240418.iso",
			[]string{
				"24.04/ubuntu-24.04.3-desktop-amd64.iso",
				"noble/ubuntu-24.04.3-desktop-amd64.iso",
				"24.04.3/ubuntu-24.04.3-desktop-amd64.iso",
				"releases/24.04/release/ubuntu-24.04.3-desktop-amd64.iso",
				"releases/noble/release/ubuntu-24.04.3-desktop-amd64.iso",
				"releases/24.04.3/release/ubuntu-24.04.3-desktop-amd64.iso",
				"ports/releases/24.04/release/ubuntu-24.04.3-desktop-amd64.iso",
				"ports/releases/noble/release/ubuntu-24.04.3-desktop-amd64.iso",
				"ports/releases/24.04.3/release/ubuntu-24.04.3-desktop-amd64.iso",
			},
		},
		{
			"24.04.5/kubuntu/kubuntu_desktop_24.04.5_amd64_20240418.iso",
			[]string{
				"kubuntu/24.04/kubuntu-24.04.5-desktop-amd64.iso",
				"kubuntu/noble/kubuntu-24.04.5-desktop-amd64.iso",
				"kubuntu/24.04.5/kubuntu-24.04.5-desktop-amd64.iso",
				"kubuntu/24.04/release/kubuntu-24.04.5-desktop-amd64.iso",
				"kubuntu/noble/release/kubuntu-24.04.5-desktop-amd64.iso",
				"kubuntu/24.04.5/release/kubuntu-24.04.5-desktop-amd64.iso",
				"kubuntu/releases/24.04/release/kubuntu-24.04.5-desktop-amd64.iso",
				"kubuntu/releases/noble/release/kubuntu-24.04.5-desktop-amd64.iso",
				"kubuntu/releases/24.04.5/release/kubuntu-24.04.5-desktop-amd64.iso",
				"kubuntu/ports/releases/24.04/release/kubuntu-24.04.5-desktop-amd64.iso",
				"kubuntu/ports/releases/noble/release/kubuntu-24.04.5-desktop-amd64.iso",
				"kubuntu/ports/releases/24.04.5/release/kubuntu-24.04.5-desktop-amd64.iso",
			},
		},
	}
	for _, tc := range cases {
		got := LayoutOldReleases.virtual("noble", tc.canonical)
		for _, want := range tc.want {
			if !slices.Contains(got, want) {
				t.Errorf("old-releases virtual(%q) = %v; missing %q", tc.canonical, got, want)
			}
		}
	}
}

func TestViewOldReleasesTree(t *testing.T) {
	v := newLayoutView(t, LayoutOldReleases)
	if got := readFile(t, v, "24.04.3/ubuntu-24.04.3-desktop-amd64.iso"); got != "desktop" {
		t.Errorf("flat official content = %q", got)
	}
	if got := readFile(t, v, "releases/24.04/release/ubuntu-24.04.3-desktop-amd64.iso"); got != "desktop" {
		t.Errorf("nested official content = %q", got)
	}
	if got := readFile(t, v, "ports/releases/24.04/release/ubuntu-24.04.3-desktop-amd64.iso"); got != "desktop" {
		t.Errorf("ports official content = %q", got)
	}
	if got := readFile(t, v, "kubuntu/releases/24.04/release/kubuntu-24.04.5-desktop-amd64.iso"); got != "kubuntu" {
		t.Errorf("flavour release content = %q", got)
	}
	if got := readFile(t, v, "kubuntu/24.04/kubuntu-24.04.5-desktop-amd64.iso"); got != "kubuntu" {
		t.Errorf("flavour flat content = %q", got)
	}
	if got := readFile(t, v, "24.04/SHA256SUMS"); got != "sums5" {
		t.Errorf("old-releases SHA256SUMS content = %q", got)
	}
}

func TestViewReleasesTree(t *testing.T) {
	v := newLayoutView(t, LayoutReleases)
	if got := readFile(t, v, "24.04/ubuntu-24.04.3-desktop-amd64.iso"); got != "desktop" {
		t.Errorf("content = %q", got)
	}
	if got := readFile(t, v, "noble/ubuntu-24.04.5-desktop-amd64.iso"); got != "noble-desktop" {
		t.Errorf("noble content = %q", got)
	}
	if got := readFile(t, v, "24.04/netboot/amd64/linux"); got != "kernel" {
		t.Errorf("netboot content = %q", got)
	}
	if got := readFile(t, v, "24.04/ubuntu-24.04-live-server-amd64.iso"); got != "server" {
		t.Errorf("server content = %q", got)
	}
	if got := readFile(t, v, "24.04/ubuntu-24.04-wsl-amd64.wsl"); got != "wsl" {
		t.Errorf("wsl content = %q", got)
	}
	entries, err := fs.ReadDir(v, "24.04")
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	for _, want := range []string{"netboot", "ubuntu-24.04.3-desktop-amd64.iso"} {
		if !slices.Contains(names, want) {
			t.Errorf("24.04 entries = %v, missing %q", names, want)
		}
	}
	for _, unwanted := range []string{"kubuntu-24.04.5-desktop-amd64.iso"} {
		if slices.Contains(names, unwanted) {
			t.Errorf("24.04 entries = %v, unexpectedly contains %q", names, unwanted)
		}
	}
}

func TestViewImagesTree(t *testing.T) {
	v := newLayoutView(t, LayoutImages)
	// The images layout keeps the canonical tree but prefixes each path with
	// the object's (per-series) container.
	if got := readFile(t, v, "noble/24.04.3/ubuntu/ubuntu_desktop_24.04.3_amd64_20240418.iso"); got != "desktop" {
		t.Errorf("content = %q", got)
	}
	if got := readFile(t, v, "noble/24.04.5/kubuntu/kubuntu_desktop_24.04.5_amd64_20240418.iso"); got != "kubuntu" {
		t.Errorf("kubuntu content = %q", got)
	}
	// The codename-based alias exists only in the virtual latest folder, not
	// beside the real artifact.
	const stable = "noble/latest/kubuntu/kubuntu_desktop_noble_amd64.iso"
	if got, err := fs.ReadLink(v, stable); err != nil || got != "kubuntu_desktop_24.04.5_amd64_20240418.iso" {
		t.Errorf("ReadLink(%q) = %q, %v", stable, got, err)
	}
	if got := readFile(t, v, stable); got != "kubuntu" {
		t.Errorf("stable latest content = %q", got)
	}
	if _, err := fs.Lstat(v, "noble/24.04.5/kubuntu/kubuntu_desktop_noble_amd64.iso"); err == nil {
		t.Error("codename-based alias leaked into the real release folder")
	}
	if got := readFile(t, v, "resolute/26.04.1/ubuntu/ubuntu_desktop_26.04.1_amd64_20260418.iso"); got != "resolute-desktop" {
		t.Errorf("resolute content = %q", got)
	}
}

// TestViewLatest checks the synthetic "latest" segment, resolved from the
// discovered catalog, and the canonical layout's latest symlink.
func TestViewLatest(t *testing.T) {
	st := fakeStorage{
		objects: map[string][]storage.Object{
			"noble": {
				{Name: "24.04.3/ubuntu/ubuntu_desktop_24.04.3_amd64_20240418.iso"},
				{Name: "24.04.5/ubuntu/ubuntu_desktop_24.04.5_amd64_20240418.iso"},
				{Name: "24.04.5/ubuntu/ubuntu_desktop_24.04.5_amd64_20240418.iso.sha256"},
				{Name: "24.04/ubuntu-server/ubuntu-server_live_24.04_amd64_20240418.iso"},
			},
			"resolute": {
				{Name: "26.04.1/ubuntu/ubuntu_desktop_26.04.1_amd64_20260418.iso"},
				// A stray object from a later series must not become resolute's
				// latest release.
				{Name: "26.10/ubuntu/ubuntu_desktop_26.10_amd64_20260418.iso"},
			},
		},
		content: map[string]string{"noble/24.04.5/ubuntu/ubuntu_desktop_24.04.5_amd64_20240418.iso.sha256": "sums"},
	}
	idx := index.New()
	if err := idx.Refresh(context.Background(), st); err != nil {
		t.Fatal(err)
	}
	cat := NewCatalog(idx)
	v := cat.View(context.Background(), st, LayoutImages)

	cases := []struct {
		virtual string
		want    string
		ok      bool
	}{
		{"noble/latest/ubuntu", "noble/24.04.5/ubuntu", true},
		{"noble/latest/ubuntu/ubuntu_desktop_24.04.5_amd64_20240418.iso", "noble/24.04.5/ubuntu/ubuntu_desktop_24.04.5_amd64_20240418.iso", true},
		{"noble/latest/ubuntu/ubuntu_desktop_24.04.5_amd64_20240418.iso.sha256", "noble/24.04.5/ubuntu/ubuntu_desktop_24.04.5_amd64_20240418.iso.sha256", true},
		{"noble/latest/ubuntu-server", "noble/24.04/ubuntu-server", true},
		{"resolute/latest/ubuntu", "resolute/26.04.1/ubuntu", true},
		{"noble/latest/nope", "", false},
		{"noble/latest", "", false},
		{"nope/latest/ubuntu", "", false},
	}
	for _, tc := range cases {
		got, ok := v.Latest(tc.virtual)
		if ok != tc.ok || got != tc.want {
			t.Errorf("Latest(%q) = %q, %v; want %q, %v", tc.virtual, got, ok, tc.want, tc.ok)
		}
	}

	// The canonical layout also exposes latest as a real symlink, so rsync
	// clients get a symlink that follows every new point release.
	if got, err := fs.ReadLink(v, "noble/latest"); err != nil || got != "24.04.5" {
		t.Errorf("ReadLink(noble/latest) = %q, %v; want 24.04.5", got, err)
	}
	info, err := fs.Lstat(v, "noble/latest")
	if err != nil || info.Mode()&fs.ModeSymlink == 0 {
		t.Errorf("Lstat(noble/latest) = %v, %v; want a symlink", info, err)
	}
	if _, err := fs.Stat(v, "noble/latest/ubuntu"); err != nil {
		t.Errorf("Stat through latest symlink: %v", err)
	}
	if got, err := fs.ReadLink(v, "resolute/latest"); err != nil || got != "26.04.1" {
		t.Errorf("ReadLink(resolute/latest) = %q, %v; want 26.04.1", got, err)
	}
	entries, err := fs.ReadDir(v, "noble")
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	found := false
	for _, e := range entries {
		if e.Name() != "latest" {
			continue
		}
		found = true
		if e.Type()&fs.ModeSymlink == 0 || e.IsDir() {
			t.Errorf("latest entry = %v; want a symlink", e)
		}
	}
	if !found {
		t.Errorf("latest missing from noble listing: %v", entries)
	}

	// Only the canonical layout has symlinks.
	releases := cat.View(context.Background(), st, LayoutReleases)
	entries, err = fs.ReadDir(releases, "24.04")
	if err != nil {
		t.Fatalf("ReadDir releases: %v", err)
	}
	for _, e := range entries {
		if e.Name() == "latest" {
			t.Errorf("releases layout exposed latest: %v", entries)
		}
	}
}

func TestViewRootListing(t *testing.T) {
	cases := []struct {
		layout Layout
		want   []string
	}{
		{LayoutImages, []string{"noble", "resolute"}},
		{LayoutReleases, []string{"24.04", "26.04", "noble", "resolute"}},
		{LayoutCDImage, []string{"kubuntu", "netboot", "ubuntu", "ubuntu-base", "ubuntu-core", "ubuntu-server", "ubuntu-wsl"}},
	}
	for _, tc := range cases {
		v := newLayoutView(t, tc.layout)
		entries, err := fs.ReadDir(v, ".")
		if err != nil {
			t.Fatalf("%s ReadDir root: %v", tc.layout, err)
		}
		got := make([]string, 0, len(entries))
		for _, e := range entries {
			got = append(got, e.Name())
		}
		if strings.Join(got, ",") != strings.Join(tc.want, ",") {
			t.Errorf("%s root entries = %v, want %v", tc.layout, got, tc.want)
		}
	}
}

// TestViewAggregatesContainers checks that the canonical tree is built from
// object names across all containers (one per series, as in the object store)
// and that each object keeps the container it came from. Legacy layout
// containers are ignored.
func TestViewAggregatesContainers(t *testing.T) {
	st := fakeStorage{
		objects: map[string][]storage.Object{
			"focal":    {{Name: "20.04.6/ubuntu/ubuntu_desktop_20.04.6_amd64_20200418.iso", Size: 5}},
			"noble":    {{Name: "24.04/ubuntu/ubuntu_desktop_24.04_amd64_20240418.iso", Size: 5}},
			"releases": {{Name: "HEADER.html", Size: 9}},
		},
		content: map[string]string{
			"focal/20.04.6/ubuntu/ubuntu_desktop_20.04.6_amd64_20200418.iso": "focal",
			"noble/24.04/ubuntu/ubuntu_desktop_24.04_amd64_20240418.iso":     "noble",
		},
	}
	idx := index.New()
	if err := idx.Refresh(context.Background(), st); err != nil {
		t.Fatal(err)
	}
	cat := NewCatalog(idx)
	v := cat.View(context.Background(), st, LayoutReleases)

	entries, err := fs.ReadDir(v, ".")
	if err != nil {
		t.Fatalf("ReadDir root: %v", err)
	}
	var got []string
	for _, e := range entries {
		got = append(got, e.Name())
	}
	if want := "20.04,24.04,focal,noble"; strings.Join(got, ",") != want {
		t.Fatalf("root entries = %v, want %v", got, want)
	}

	// Content must be streamed from the object's own container.
	if c := readFile(t, v, "24.04/ubuntu-24.04-desktop-amd64.iso"); c != "noble" {
		t.Errorf("noble content = %q", c)
	}
	if c := readFile(t, v, "20.04/ubuntu-20.04.6-desktop-amd64.iso"); c != "focal" {
		t.Errorf("focal content = %q", c)
	}

	// The legacy "releases" container must not leak into the canonical tree.
	if _, err := v.Open("HEADER.html"); err == nil {
		t.Errorf("legacy releases object unexpectedly visible")
	}

	// The images layout keeps the container as the top-level path segment.
	vi := cat.View(context.Background(), st, LayoutImages)
	entries, err = fs.ReadDir(vi, ".")
	if err != nil {
		t.Fatalf("images ReadDir root: %v", err)
	}
	got = got[:0]
	for _, e := range entries {
		got = append(got, e.Name())
	}
	if want := "focal,noble"; strings.Join(got, ",") != want {
		t.Fatalf("images root entries = %v, want %v", got, want)
	}
	if c := readFile(t, vi, "noble/24.04/ubuntu/ubuntu_desktop_24.04_amd64_20240418.iso"); c != "noble" {
		t.Errorf("images noble content = %q", c)
	}
	if c := readFile(t, vi, "focal/20.04.6/ubuntu/ubuntu_desktop_20.04.6_amd64_20200418.iso"); c != "focal" {
		t.Errorf("images focal content = %q", c)
	}
}

// TestViewSerialSelection checks that several builds of the same point release
// are add-only objects in the canonical tree, while each legacy path serves the
// newest serial. The latest overlay lists only that newest build.
func TestViewSerialSelection(t *testing.T) {
	const (
		old = "24.04.5/ubuntu/ubuntu_desktop_24.04.5_amd64_20240418.iso"
		mid = "24.04.5/ubuntu/ubuntu_desktop_24.04.5_amd64_20240425-1.iso"
		new = "24.04.5/ubuntu/ubuntu_desktop_24.04.5_amd64_20240425-2.iso"
	)
	st := fakeStorage{
		objects: map[string][]storage.Object{
			"noble": {
				{Name: old},
				{Name: old + ".sha256"},
				{Name: old + ".sha256.gpg"},
				{Name: mid},
				{Name: mid + ".sha256"},
				{Name: mid + ".sha256.gpg"},
				{Name: new},
				{Name: new + ".sha256"},
				{Name: new + ".sha256.gpg"},
			},
		},
		content: map[string]string{
			"noble/" + old:                 "old",
			"noble/" + old + ".sha256":     "old sums",
			"noble/" + old + ".sha256.gpg": "old signed",
			"noble/" + mid:                 "mid",
			"noble/" + mid + ".sha256":     "mid sums",
			"noble/" + mid + ".sha256.gpg": "mid signed",
			"noble/" + new:                 "new",
			"noble/" + new + ".sha256":     "new sums",
			"noble/" + new + ".sha256.gpg": "new signed",
		},
	}
	idx := index.New()
	if err := idx.Refresh(context.Background(), st); err != nil {
		t.Fatal(err)
	}
	cat := NewCatalog(idx)

	cdimage := cat.View(context.Background(), st, LayoutCDImage)
	cases := []struct {
		path   string
		object string
		body   string
	}{
		{"ubuntu/releases/24.04/release/ubuntu-24.04.5-desktop-amd64.iso", new, "new"},
		{"ubuntu/releases/24.04/release/SHA256SUMS", new + ".sha256", "new sums"},
		{"ubuntu/releases/24.04/release/SHA256SUMS.gpg", new + ".sha256.gpg", "new signed"},
	}
	for _, tc := range cases {
		container, object, ok := cdimage.Resolve(tc.path)
		if !ok || container != "noble" || object != tc.object {
			t.Errorf("Resolve(%q) = %q, %q, %v; want noble, %q, true", tc.path, container, object, ok, tc.object)
			continue
		}
		if got := readFile(t, cdimage, tc.path); got != tc.body {
			t.Errorf("content(%q) = %q; want %q", tc.path, got, tc.body)
		}
	}

	// The canonical latest overlay exposes only the newest serial, and its
	// stable codename alias points there.
	images := cat.View(context.Background(), st, LayoutImages)
	entries, err := fs.ReadDir(images, "noble/latest/ubuntu")
	if err != nil {
		t.Fatalf("ReadDir latest: %v", err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	want := []string{"ubuntu_desktop_24.04.5_amd64_20240425-2.iso", "ubuntu_desktop_24.04.5_amd64_20240425-2.iso.sha256", "ubuntu_desktop_24.04.5_amd64_20240425-2.iso.sha256.gpg", "ubuntu_desktop_noble_amd64.iso", "ubuntu_desktop_noble_amd64.iso.sha256", "ubuntu_desktop_noble_amd64.iso.sha256.gpg"}
	if strings.Join(names, ",") != strings.Join(want, ",") {
		t.Errorf("latest entries = %v; want %v", names, want)
	}
	if got, err := fs.ReadLink(images, "noble/latest/ubuntu/ubuntu_desktop_noble_amd64.iso"); err != nil || got != "ubuntu_desktop_24.04.5_amd64_20240425-2.iso" {
		t.Errorf("latest stable alias = %q, %v; want newest serial", got, err)
	}
}

func readFile(t *testing.T, fsys fs.FS, name string) string {
	t.Helper()
	f, err := fsys.Open(name)
	if err != nil {
		t.Fatalf("Open %q: %v", name, err)
	}
	defer f.Close()
	b, err := io.ReadAll(f)
	if err != nil {
		t.Fatalf("ReadAll %q: %v", name, err)
	}
	return string(b)
}
