package cdimage

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ubuntu/ubimi/internal/images"
)

func TestParseDiskInfo(t *testing.T) {
	cases := []struct {
		name string
		line string
		want images.Serial
		ok   bool
	}{
		{
			"quoted codename",
			`Ubuntu 26.04 "Resolute Raccoon" Release arm64 (20260423.1)`,
			serial(t, "20260423.1"),
			true,
		},
		{
			"LTS",
			`Ubuntu-Server 24.04.3 LTS "Noble Numbat" Release amd64 (20250819)`,
			serial(t, "20250819"),
			true,
		},
		{
			"no codename",
			`Ubuntu 24.04 Release arm64 (20240418)`,
			serial(t, "20240418"),
			true,
		},
		{
			"mini-iso",
			`ubuntu-mini-iso 24.04 LTS "Noble Numbat" - amd64 (20260908)`,
			serial(t, "20260908"),
			true,
		},
		{"garbage", "hello world", images.Serial{}, false},
	}
	for _, tc := range cases {
		got, err := ParseDiskInfo([]byte(tc.line + "\n"))
		if (err == nil) != tc.ok {
			t.Errorf("%s: ParseDiskInfo error = %v; want ok=%v", tc.name, err, tc.ok)
			continue
		}
		if tc.ok && got != tc.want {
			t.Errorf("%s: ParseDiskInfo = %v; want %v", tc.name, got, tc.want)
		}
	}
}

func TestRenderImageMetadata(t *testing.T) {
	at := time.Date(2026, 4, 23, 10, 30, 45, 123456789, time.UTC)
	now := time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC)
	eol := eolDates{
		images.Series{Major: 10, Minor: 10}: time.Date(2012, 4, 10, 0, 0, 0, 0, time.UTC),
		images.Series{Major: 24, Minor: 4}:  time.Date(2029, 5, 31, 0, 0, 0, 0, time.UTC),
		images.Series{Major: 26, Minor: 4}:  time.Date(2031, 5, 29, 0, 0, 0, 0, time.UTC),
	}
	build := serial(t, "20260423.1")
	cases := []struct {
		name      string
		image     Target
		subproc   string
		hasSub    bool
		project   string
		series    string
		arch      string
		version   string
		tags      []string
		buildID   string
		buildDate string
	}{
		{
			name:      "desktop ISO",
			image:     Target{Container: "noble", Object: "24.04.5/ubuntu/ubuntu_desktop_24.04.5_amd64.iso", Release: "24.04.5", Serial: build},
			subproc:   "desktop",
			hasSub:    true,
			project:   "ubuntu",
			series:    "24.04",
			arch:      "amd64",
			version:   "24.04.5",
			tags:      []string{tagCanonical, tagSupported},
			buildID:   "20260423.1",
			buildDate: "2026-04-23T10:30:45Z",
		},
		{
			name:      "architecture variant without subproject",
			image:     Target{Container: "resolute", Object: "26.04/ubuntu/ubuntu_26.04_riscv64+icicle.iso", Release: "26.04", Serial: build},
			project:   "ubuntu",
			series:    "26.04",
			arch:      "riscv64+icicle",
			version:   "26.04",
			tags:      []string{tagCanonical, tagConcept},
			buildID:   "20260423.1",
			buildDate: "2026-04-23T10:30:45Z",
		},
		{
			name:      "milestone release",
			image:     Target{Container: "maverick", Object: "10.10-beta/kubuntu/kubuntu_desktop_10.10-beta_amd64.iso", Release: "10.10-beta", Serial: build},
			subproc:   "desktop",
			hasSub:    true,
			project:   "kubuntu",
			series:    "10.10",
			arch:      "amd64",
			version:   "10.10-beta",
			tags:      []string{tagCommunity, tagBeta, tagEndOfLife},
			buildID:   "20260423.1",
			buildDate: "2026-04-23T10:30:45Z",
		},
		{
			name:      "ubuntu-core uses its major version",
			image:     Target{Container: "noble", Object: "24.04/ubuntu-core/ubuntu-core_24_amd64.img.xz", Release: "24.04", Serial: build},
			project:   "ubuntu-core",
			series:    "24.04",
			arch:      "amd64",
			version:   "24",
			tags:      []string{tagCanonical, tagSupported},
			buildID:   "20260423.1",
			buildDate: "2026-04-23T10:30:45Z",
		},
	}
	for _, tc := range cases {
		data, err := renderImageMetadata(tc.image, at, now, eol)
		if err != nil {
			t.Errorf("%s: renderImageMetadata: %v", tc.name, err)
			continue
		}
		var got imageMetadata
		if err := json.Unmarshal(data, &got); err != nil {
			t.Errorf("%s: invalid JSON %q: %v", tc.name, data, err)
			continue
		}
		if got.Name != baseName(tc.image.Object) {
			t.Errorf("%s: name = %q; want %q", tc.name, got.Name, baseName(tc.image.Object))
		}
		if got.Project != tc.project || got.Series != tc.series || got.Architecture != tc.arch || got.Version != tc.version || got.BuildID != tc.buildID || got.BuildDate != tc.buildDate {
			t.Errorf("%s: metadata = %+v", tc.name, got)
		}
		if !slices.Equal(got.Tags, tc.tags) {
			t.Errorf("%s: tags = %v; want %v", tc.name, got.Tags, tc.tags)
		}
		if tc.hasSub {
			if got.Subproject == nil || *got.Subproject != tc.subproc {
				t.Errorf("%s: subproject = %v; want %q", tc.name, got.Subproject, tc.subproc)
			}
		} else if got.Subproject != nil {
			t.Errorf("%s: subproject = %q; want null", tc.name, *got.Subproject)
		}
		if !strings.Contains(string(data), `"subproject": null`) && !tc.hasSub {
			t.Errorf("%s: JSON has no null subproject: %s", tc.name, data)
		}
	}
}

func TestMetadataTarget(t *testing.T) {
	image := Target{Container: "noble", Object: "24.04.5/ubuntu/ubuntu_desktop_24.04.5_amd64.iso", Source: "src", SourceName: "cdimage", Release: "24.04.5"}
	target := metadataTarget(image)
	if target.Object != image.Object+metadataSuffix || target.Kind != KindMetadata || target.Source != image.Source || target.SourceName != image.SourceName || target.Release != image.Release {
		t.Errorf("metadataTarget = %+v", target)
	}
	if got, ok := metadataImageObject(target.Object); !ok || got != image.Object {
		t.Errorf("metadataImageObject(%q) = %q, %v", target.Object, got, ok)
	}
	if _, ok := metadataImageObject(image.Object); ok {
		t.Errorf("metadataImageObject(%q) reported a metadata object", image.Object)
	}
}

func TestParseSHA256SUMS(t *testing.T) {
	data := strings.Join([]string{
		strings.Repeat("a", 64) + "  ubuntu-24.04.5-desktop-amd64.iso",
		strings.Repeat("b", 64) + " *ubuntu-24.04.5-desktop-amd64.iso.manifest",
		"",
		strings.Repeat("c", 64) + "  ./companion.list",
	}, "\n")
	sums, err := ParseSHA256SUMS([]byte(data))
	if err != nil {
		t.Fatalf("ParseSHA256SUMS: %v", err)
	}
	if len(sums) != 3 {
		t.Errorf("sums = %v", sums)
	}
	if got := sums["ubuntu-24.04.5-desktop-amd64.iso"]; got != strings.Repeat("a", 64) {
		t.Errorf("iso digest = %q", got)
	}
	if got := sums["ubuntu-24.04.5-desktop-amd64.iso.manifest"]; got != strings.Repeat("b", 64) {
		t.Errorf("manifest digest = %q", got)
	}
	if got := sums["companion.list"]; got != strings.Repeat("c", 64) {
		t.Errorf("companion digest = %q", got)
	}

	for _, bad := range []string{"nonsense", strings.Repeat("z", 64) + "  file"} {
		if _, err := ParseSHA256SUMS([]byte(bad)); err == nil {
			t.Errorf("ParseSHA256SUMS(%q) succeeded, want error", bad)
		}
	}
}
