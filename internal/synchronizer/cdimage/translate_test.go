package cdimage

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ubuntu/ubimi/internal/images"
	"github.com/ubuntu/ubimi/internal/vfs"
)

func testCatalog(t *testing.T) *images.Catalog {
	t.Helper()
	objects := []string{
		"noble 24.04.5/ubuntu/ubuntu_desktop_24.04.5_amd64_20240423-1.iso",
		"noble 24.04.5/kubuntu/kubuntu_desktop_24.04.5_amd64_20240423-1.iso",
		"noble 24.04.5/ubuntu-base/ubuntu-base_24.04.5_amd64_20240423-1.tar.gz",
		"noble 24.04.5/ubuntu-mini-iso/ubuntu-mini-iso_24.04.5_amd64_20240423-1.iso",
		"noble 24.04/ubuntu-core/ubuntu-core_24_amd64_20261015-1.img.xz",
		"noble 24.04/ubuntu-server/ubuntu-server_live_24.04_amd64_20240423.iso",
		"resolute 26.04/ubuntu-server/ubuntu-server_live_26.04_amd64_20260418.iso",
		"resolute 26.04/ubuntu-wsl/ubuntu-wsl_26.04_amd64_20260418.wsl",
	}
	var parsed []images.Object
	for _, entry := range objects {
		container, name, _ := strings.Cut(entry, " ")
		o, ok := images.Parse(container, name)
		if !ok {
			t.Fatalf("Parse(%q, %q) failed", container, name)
		}
		parsed = append(parsed, o)
	}
	return images.NewCatalog(parsed)
}

func serial(t *testing.T, s string) images.Serial {
	t.Helper()
	serial, ok := images.ParseSerial(s)
	if !ok {
		t.Fatalf("ParseSerial(%q) failed", s)
	}
	return serial
}

func source(path string, mtime time.Time) SourceFile {
	return SourceFile{Path: path, Size: 1, MTime: mtime}
}

func TestTranslate(t *testing.T) {
	tr := NewTranslator(testCatalog(t))
	at := time.Date(2026, 4, 23, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		path string
		meta SourceMeta
		want Target
	}{
		{
			"ubuntu/releases/24.04/release/ubuntu-24.04.5-desktop-amd64.iso",
			SourceMeta{Serial: serial(t, "20260423.1")},
			Target{Container: "noble", Object: "24.04.5/ubuntu/ubuntu_desktop_24.04.5_amd64_20260423-1.iso", Kind: KindArtifact, Serial: serial(t, "20260423.1"), Product: "ubuntu", Release: "24.04.5"},
		},
		{
			"ubuntu/releases/noble/release/ubuntu-24.04.5-desktop-amd64.iso",
			SourceMeta{Serial: serial(t, "20260423.1")},
			Target{Container: "noble", Object: "24.04.5/ubuntu/ubuntu_desktop_24.04.5_amd64_20260423-1.iso", Kind: KindArtifact, Serial: serial(t, "20260423.1"), Product: "ubuntu", Release: "24.04.5"},
		},
		{
			"kubuntu/releases/24.04/release/kubuntu-24.04.5-desktop-amd64.iso",
			SourceMeta{Serial: serial(t, "20260423.1")},
			Target{Container: "noble", Object: "24.04.5/kubuntu/kubuntu_desktop_24.04.5_amd64_20260423-1.iso", Kind: KindArtifact, Serial: serial(t, "20260423.1"), Product: "kubuntu", Release: "24.04.5"},
		},
		{
			"ubuntu-base/releases/24.04/release/ubuntu-base-24.04.5-base-amd64.tar.gz",
			SourceMeta{Serial: serial(t, "20260423.1")},
			Target{Container: "noble", Object: "24.04.5/ubuntu-base/ubuntu-base_24.04.5_amd64_20260423-1.tar.gz", Kind: KindArtifact, Serial: serial(t, "20260423.1"), Product: "ubuntu-base", Release: "24.04.5"},
		},
		{
			"ubuntu-mini-iso/releases/24.04/release/ubuntu-mini-iso-24.04.5-mini-iso-amd64.iso",
			SourceMeta{Serial: serial(t, "20260423.1")},
			Target{Container: "noble", Object: "24.04.5/ubuntu-mini-iso/ubuntu-mini-iso_24.04.5_amd64_20260423-1.iso", Kind: KindArtifact, Serial: serial(t, "20260423.1"), Product: "ubuntu-mini-iso", Release: "24.04.5"},
		},
		{
			"xubuntu/releases/24.04/release/xubuntu-24.04.5-minimal-amd64.iso",
			SourceMeta{Serial: serial(t, "20260423.1")},
			Target{Container: "noble", Object: "24.04.5/xubuntu/xubuntu_minimal_24.04.5_amd64_20260423-1.iso", Kind: KindArtifact, Serial: serial(t, "20260423.1"), Product: "xubuntu", Release: "24.04.5"},
		},
		{
			"ubuntu/releases/24.04/release/ubuntu-24.04.5-netboot-arm64+largemem.tar.gz",
			SourceMeta{Serial: serial(t, "20260423.1")},
			Target{Container: "noble", Object: "24.04.5/ubuntu/ubuntu_netboot_24.04.5_arm64+largemem_20260423-1.tar.gz", Kind: KindArtifact, Serial: serial(t, "20260423.1"), Product: "ubuntu", Release: "24.04.5"},
		},
		{
			"ubuntu/releases/26.04/release/ubuntu-26.04-live-server-amd64.iso",
			SourceMeta{Serial: serial(t, "20260418")},
			Target{Container: "resolute", Object: "26.04/ubuntu-server/ubuntu-server_live_26.04_amd64_20260418.iso", Kind: KindArtifact, Serial: serial(t, "20260418"), Product: "ubuntu-server", Release: "26.04"},
		},
		{
			"ubuntu/releases/26.04/release/ubuntu-26.04-preinstalled-server-arm64.img.xz",
			SourceMeta{Serial: serial(t, "20260418")},
			Target{Container: "resolute", Object: "26.04/ubuntu-server/ubuntu-server_preinstalled_26.04_arm64_20260418.img.xz", Kind: KindArtifact, Serial: serial(t, "20260418"), Product: "ubuntu-server", Release: "26.04"},
		},
		{
			"ubuntu/releases/26.04/release/ubuntu-26.04-desktop-amd64v3.iso",
			SourceMeta{Serial: serial(t, "20260418")},
			Target{Container: "resolute", Object: "26.04/ubuntu/ubuntu_desktop_26.04_amd64v3_20260418.iso", Kind: KindArtifact, Serial: serial(t, "20260418"), Product: "ubuntu", Release: "26.04"},
		},
		{
			"ubuntu/releases/24.04/release/ubuntu-24.04.5-server-powerpc.iso",
			SourceMeta{Serial: serial(t, "20260423.1")},
			Target{Container: "noble", Object: "24.04.5/ubuntu-server/ubuntu-server_24.04.5_powerpc_20260423-1.iso", Kind: KindArtifact, Serial: serial(t, "20260423.1"), Product: "ubuntu-server", Release: "24.04.5"},
		},
		{
			"ubuntu/releases/26.04/release/ubuntu-26.04-wsl-amd64.wsl",
			SourceMeta{Serial: serial(t, "20260418")},
			Target{Container: "resolute", Object: "26.04/ubuntu-wsl/ubuntu-wsl_26.04_amd64_20260418.wsl", Kind: KindArtifact, Serial: serial(t, "20260418"), Product: "ubuntu-wsl", Release: "26.04"},
		},
		{
			"ubuntu/releases/noble/release/ubuntu-24.04-beta-desktop-amd64.iso",
			SourceMeta{Serial: serial(t, "20240322")},
			Target{Container: "noble", Object: "24.04-beta/ubuntu/ubuntu_desktop_24.04-beta_amd64_20240322.iso", Kind: KindArtifact, Serial: serial(t, "20240322"), Product: "ubuntu", Release: "24.04-beta"},
		},
		{
			"ubuntu-core/24/stable/20261015.1/ubuntu-core-24-amd64.img.xz",
			SourceMeta{Serial: serial(t, "20261015.1")},
			Target{Container: "noble", Object: "24.04/ubuntu-core/ubuntu-core_24_amd64_20261015-1.img.xz", Kind: KindArtifact, Serial: serial(t, "20261015.1"), Product: "ubuntu-core", Release: "24.04"},
		},
		{
			"ubuntu/releases/24.04/release/ubuntu-24.04.5-desktop-amd64.iso.manifest",
			SourceMeta{Serial: serial(t, "20260423.1")},
			Target{Container: "noble", Object: "24.04.5/ubuntu/ubuntu_desktop_24.04.5_amd64_20260423-1.iso.manifest", Kind: KindCompanion, Serial: serial(t, "20260423.1"), Product: "ubuntu", Release: "24.04.5"},
		},
	}
	for _, tc := range cases {
		file := source(tc.path, at)
		got, err := tr.Translate(file, tc.meta)
		if err != nil {
			t.Errorf("Translate(%q): %v", tc.path, err)
			continue
		}
		tc.want.Source = tc.path
		if got != tc.want {
			t.Errorf("Translate(%q) = %+v; want %+v", tc.path, got, tc.want)
		}
	}
}

// TestLearnFromSource checks that a first sync against an empty store can
// resolve version-keyed directories and ubuntu-core from codename directories
// present in the source listing.
func TestLearnFromSource(t *testing.T) {
	at := time.Date(2026, 4, 23, 12, 0, 0, 0, time.UTC)
	files := []SourceFile{
		source("ubuntu/releases/noble/release/ubuntu-24.04.5-desktop-amd64.iso", at),
		source("ubuntu/releases/24.04/release/ubuntu-24.04.5-desktop-amd64.iso", at),
		source("ubuntu-core/24/stable/20261015.1/ubuntu-core-24-amd64.img.xz", at),
	}
	tr := NewTranslator(nil)
	tr.Learn(files)
	ser := serial(t, "20260423.1")
	targets := make(map[string]string)
	for _, path := range []string{
		"ubuntu/releases/noble/release/ubuntu-24.04.5-desktop-amd64.iso",
		"ubuntu/releases/24.04/release/ubuntu-24.04.5-desktop-amd64.iso",
		"ubuntu-core/24/stable/20261015.1/ubuntu-core-24-amd64.img.xz",
	} {
		target, err := tr.Translate(source(path, at), SourceMeta{Serial: ser})
		if err != nil {
			t.Errorf("Translate(%q): %v", path, err)
			continue
		}
		targets[path] = target.Object
	}
	if got, want := targets["ubuntu/releases/24.04/release/ubuntu-24.04.5-desktop-amd64.iso"], "24.04.5/ubuntu/ubuntu_desktop_24.04.5_amd64_20260423-1.iso"; got != want {
		t.Errorf("version directory target = %q; want %q", got, want)
	}
	if targets["ubuntu/releases/noble/release/ubuntu-24.04.5-desktop-amd64.iso"] != targets["ubuntu/releases/24.04/release/ubuntu-24.04.5-desktop-amd64.iso"] {
		t.Errorf("codename and version directories translated differently: %v", targets)
	}
	if got, want := targets["ubuntu-core/24/stable/20261015.1/ubuntu-core-24-amd64.img.xz"], "24.04/ubuntu-core/ubuntu-core_24_amd64_20260423-1.img.xz"; got != want {
		t.Errorf("core target = %q; want %q", got, want)
	}
}

func TestPlanChecksums(t *testing.T) {
	tr := NewTranslator(testCatalog(t))
	at := time.Date(2026, 4, 23, 12, 0, 0, 0, time.UTC)
	files := []SourceFile{
		source("ubuntu/releases/24.04/release/ubuntu-24.04.5-desktop-amd64.iso", at),
		source("ubuntu/releases/24.04/release/ubuntu-24.04.5-desktop-amd64.iso.manifest", at),
		source("ubuntu/releases/24.04/release/SHA256SUMS", at),
		source("ubuntu/releases/24.04/release/SHA256SUMS.gpg", at),
	}
	ser := serial(t, "20260423.1")
	serials := map[string]images.Serial{
		"ubuntu/releases/24.04/release/ubuntu-24.04.5-desktop-amd64.iso": ser,
	}
	targets, issues := tr.Plan(files, serials)
	if len(issues) > 0 {
		t.Fatalf("Plan: %v", issues)
	}
	want := []Target{
		{Container: "noble", Object: "24.04.5/ubuntu/ubuntu_desktop_24.04.5_amd64_20260423-1.iso", Source: "ubuntu/releases/24.04/release/ubuntu-24.04.5-desktop-amd64.iso", Kind: KindArtifact, Serial: ser, Product: "ubuntu", Release: "24.04.5"},
		{Container: "noble", Object: "24.04.5/ubuntu/ubuntu_desktop_24.04.5_amd64_20260423-1.iso.manifest", Source: "ubuntu/releases/24.04/release/ubuntu-24.04.5-desktop-amd64.iso.manifest", Kind: KindCompanion, Serial: ser, Product: "ubuntu", Release: "24.04.5"},
		{Container: "noble", Object: "24.04.5/ubuntu/ubuntu_desktop_24.04.5_amd64_20260423-1.iso.sha256", Source: "ubuntu/releases/24.04/release/SHA256SUMS", Kind: KindChecksum, Serial: ser, Product: "ubuntu", Release: "24.04.5"},
		{Container: "noble", Object: "24.04.5/ubuntu/ubuntu_desktop_24.04.5_amd64_20260423-1.iso.sha256.gpg", Source: "ubuntu/releases/24.04/release/SHA256SUMS.gpg", Kind: KindChecksum, Serial: ser, Product: "ubuntu", Release: "24.04.5"},
	}
	if len(targets) != len(want) {
		t.Fatalf("Plan targets = %+v; want %d entries", targets, len(want))
	}
	for i := range want {
		if targets[i] != want[i] {
			t.Errorf("target[%d] = %+v; want %+v", i, targets[i], want[i])
		}
	}
}

func TestPlanReplacementCompanions(t *testing.T) {
	tr := NewTranslator(testCatalog(t))
	at := time.Date(2026, 4, 23, 12, 0, 0, 0, time.UTC)
	iso := "ubuntu/releases/24.04/release/ubuntu-24.04.5-desktop-amd64.iso"
	manifest := "ubuntu/releases/24.04/release/ubuntu-24.04.5-desktop-amd64.manifest"
	list := "ubuntu/releases/24.04/release/ubuntu-24.04.5-desktop-amd64.list"
	img := "ubuntu/releases/24.04/release/ubuntu-24.04.5-preinstalled-desktop-arm64+raspi.img.xz"
	imgManifest := "ubuntu/releases/24.04/release/ubuntu-24.04.5-preinstalled-desktop-arm64+raspi.manifest"
	core := "ubuntu-core/24/stable/20261015.1/ubuntu-core-24-amd64.img.xz"
	coreManifest := "ubuntu-core/24/stable/20261015.1/ubuntu-core-24-amd64.manifest"
	files := []SourceFile{
		source(iso, at),
		source(manifest, at),
		// The list is published after the image and would get its own mtime
		// serial if it were not recognised as a companion.
		source(list, at.Add(24*time.Hour)),
		source(img, at),
		source(imgManifest, at),
		source(core, at),
		source(coreManifest, at),
	}
	isoSerial := serial(t, "20260423.1")
	imgSerial := serial(t, "20260423")
	coreSerial := serial(t, "20261015.1")
	targets, issues := tr.Plan(files, map[string]images.Serial{
		iso:  isoSerial,
		img:  imgSerial,
		core: coreSerial,
	})
	if len(issues) > 0 {
		t.Fatalf("Plan: %v", issues)
	}
	bySource := make(map[string]Target)
	for _, target := range targets {
		bySource[target.Source] = target
	}
	cases := []struct {
		source string
		object string
		serial images.Serial
	}{
		{manifest, "24.04.5/ubuntu/ubuntu_desktop_24.04.5_amd64_20260423-1.manifest", isoSerial},
		{list, "24.04.5/ubuntu/ubuntu_desktop_24.04.5_amd64_20260423-1.list", isoSerial},
		{imgManifest, "24.04.5/ubuntu/ubuntu_preinstalled-desktop_24.04.5_arm64+raspi_20260423.manifest", imgSerial},
		{coreManifest, "24.04/ubuntu-core/ubuntu-core_24_amd64_20261015-1.manifest", coreSerial},
	}
	for _, tc := range cases {
		target, ok := bySource[tc.source]
		if !ok {
			t.Errorf("%s: not planned", tc.source)
			continue
		}
		if target.Kind != KindCompanion {
			t.Errorf("%s: kind = %v; want companion", tc.source, target.Kind)
		}
		if target.Object != tc.object {
			t.Errorf("%s: object = %q; want %q", tc.source, target.Object, tc.object)
		}
		if target.Serial != tc.serial {
			t.Errorf("%s: serial = %v; want %v", tc.source, target.Serial, tc.serial)
		}
	}
}

func TestPlanNetbootChecksums(t *testing.T) {
	tr := NewTranslator(testCatalog(t))
	at := time.Date(2026, 4, 23, 12, 0, 0, 0, time.UTC)
	files := []SourceFile{
		source("ubuntu/releases/24.04/release/ubuntu-24.04.5-netboot-arm64+largemem.tar.gz", at),
		source("ubuntu/releases/24.04/release/SHA256SUMS", at),
	}
	ser := serial(t, "20260423.1")
	targets, issues := tr.Plan(files, map[string]images.Serial{
		"ubuntu/releases/24.04/release/ubuntu-24.04.5-netboot-arm64+largemem.tar.gz": ser,
	})
	if len(issues) > 0 {
		t.Fatalf("Plan: %v", issues)
	}
	if len(targets) != 2 {
		t.Fatalf("targets = %+v; want artifact and checksum", targets)
	}
	if targets[0].Object != "24.04.5/ubuntu/ubuntu_netboot_24.04.5_arm64+largemem_20260423-1.tar.gz" {
		t.Errorf("artifact object = %q", targets[0].Object)
	}
	if targets[1].Object != targets[0].Object+".sha256" || targets[1].Kind != KindChecksum {
		t.Errorf("checksum target = %+v", targets[1])
	}
}

func TestMTimeSerials(t *testing.T) {
	tr := NewTranslator(testCatalog(t))
	early := time.Date(2026, 10, 15, 10, 0, 0, 0, time.UTC)
	late := time.Date(2026, 10, 15, 11, 0, 0, 0, time.UTC)
	files := []SourceFile{
		source("ubuntu-core/24/stable/20261015.1/ubuntu-core-24-amd64.img.xz.manifest", late),
		source("ubuntu-core/24/stable/20261015.1/ubuntu-core-24-amd64.manifest", late),
		source("ubuntu-core/24/stable/20261015.2/ubuntu-core-24-amd64.img.xz", late),
		source("ubuntu-core/24/stable/20261015.1/ubuntu-core-24-amd64.img.xz", early),
	}
	serials, issues := tr.MTimeSerials(files)
	if len(issues) > 0 {
		t.Fatalf("MTimeSerials: %v", issues)
	}
	if got := serials["ubuntu-core/24/stable/20261015.1/ubuntu-core-24-amd64.img.xz"].String(); got != "20261015" {
		t.Errorf("early serial = %q; want 20261015", got)
	}
	if got := serials["ubuntu-core/24/stable/20261015.2/ubuntu-core-24-amd64.img.xz"].String(); got != "20261015-1" {
		t.Errorf("late serial = %q; want 20261015-1", got)
	}
	if _, ok := serials["ubuntu-core/24/stable/20261015.1/ubuntu-core-24-amd64.img.xz.manifest"]; ok {
		t.Error("companion was assigned its own mtime serial")
	}
	if _, ok := serials["ubuntu-core/24/stable/20261015.1/ubuntu-core-24-amd64.manifest"]; ok {
		t.Error("replacement companion was assigned its own mtime serial")
	}
}

// TestTranslateRoundTrip checks every target against the forward cdimage
// projection. It is the guard that the reverse translator and the vfs agree.
func TestTranslateRoundTrip(t *testing.T) {
	tr := NewTranslator(testCatalog(t))
	at := time.Date(2026, 4, 23, 12, 0, 0, 0, time.UTC)
	ser := serial(t, "20260423.1")
	cases := []string{
		"ubuntu/releases/24.04/release/ubuntu-24.04.5-desktop-amd64.iso",
		"kubuntu/releases/noble/release/kubuntu-24.04.5-desktop-amd64.iso",
		"ubuntu-base/releases/24.04/release/ubuntu-base-24.04.5-base-amd64.tar.gz",
		"ubuntu-mini-iso/releases/24.04/release/ubuntu-mini-iso-24.04.5-mini-iso-amd64.iso",
		"ubuntu/releases/24.04/release/ubuntu-24.04.5-netboot-arm64+largemem.tar.gz",
		"ubuntu/releases/26.04/release/ubuntu-26.04-live-server-amd64.iso",
		"ubuntu/releases/26.04/release/ubuntu-26.04-preinstalled-server-arm64.img.xz",
		"ubuntu/releases/26.04/release/ubuntu-26.04-wsl-amd64.wsl",
		"ubuntu/releases/noble/release/ubuntu-24.04-beta-desktop-amd64.iso",
		"ubuntu-core/24/stable/20261015.1/ubuntu-core-24-amd64.img.xz",
	}
	for _, path := range cases {
		target, err := tr.Translate(source(path, at), SourceMeta{Serial: ser})
		if err != nil {
			t.Errorf("Translate(%q): %v", path, err)
			continue
		}
		paths := vfs.LayoutCDImage.Virtual(target.Container, target.Object)
		if !slices.Contains(paths, path) && !slices.Contains(paths, coreCurrent(path)) {
			t.Errorf("%s: virtual paths = %v; want source %q (or its current alias)", target.Object, paths, path)
		}
	}
}

// coreCurrent rewrites a dated ubuntu-core source path to the current alias
// the cdimage projection materialises.
func coreCurrent(path string) string {
	parts := strings.Split(path, "/")
	if len(parts) == 5 && parts[0] == "ubuntu-core" && parts[2] == "stable" {
		parts[3] = "current"
		return strings.Join(parts, "/")
	}
	return path
}
