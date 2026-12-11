package cdimage

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ubuntu/ubimi/internal/images"
)

// useTestEOLDatabase points the synchronizer at a small distro-info fixture so
// tests generation does not depend on the host's release database.
func useTestEOLDatabase(t *testing.T) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "ubuntu.csv")
	if err := os.WriteFile(path, []byte(testEOLCSV), 0o644); err != nil {
		t.Fatalf("write eol fixture: %v", err)
	}
	old := ubuntuDistroInfoPath
	ubuntuDistroInfoPath = path
	t.Cleanup(func() { ubuntuDistroInfoPath = old })
}

const testEOLCSV = `version,codename,series,created,release,eol,eol-server,eol-esm,eol-legacy
10.10,Maverick Meerkat,maverick,2010-05-04,2010-10-10,2012-04-10
24.04 LTS,Noble Numbat,noble,2023-10-12,2024-04-25,2029-05-31,2029-05-31,2034-04-25,2039-04-28
26.04 LTS,Resolute Raccoon,resolute,2025-10-09,2026-04-23,2031-05-29,2031-05-29,2036-04-23,2041-04-30
`

func TestParseEOLDates(t *testing.T) {
	dates, err := parseEOLDates(strings.NewReader(testEOLCSV))
	if err != nil {
		t.Fatalf("parseEOLDates: %v", err)
	}
	want := eolDates{
		images.Series{Major: 10, Minor: 10}: time.Date(2012, 4, 10, 0, 0, 0, 0, time.UTC),
		images.Series{Major: 24, Minor: 4}:  time.Date(2029, 5, 31, 0, 0, 0, 0, time.UTC),
		images.Series{Major: 26, Minor: 4}:  time.Date(2031, 5, 29, 0, 0, 0, 0, time.UTC),
	}
	if len(dates) != len(want) {
		t.Fatalf("dates = %v; want %v", dates, want)
	}
	for series, date := range want {
		if got := dates[series]; !got.Equal(date) {
			t.Errorf("dates[%s] = %v; want %v", series, got, date)
		}
	}
}

func TestParseEOLDatesRejectsBadInput(t *testing.T) {
	cases := map[string]string{
		"missing columns": "codename,series\nnoble,noble\n",
		"bad date":        "version,eol\n24.04 LTS,not-a-date\n",
	}
	for name, data := range cases {
		if _, err := parseEOLDates(strings.NewReader(data)); err == nil {
			t.Errorf("%s: parseEOLDates succeeded, want error", name)
		}
	}

	empty := "version,codename,series,eol\n25.10,Questing Quokka,questing,\n"
	dates, err := parseEOLDates(strings.NewReader(empty))
	if err != nil {
		t.Fatalf("parseEOLDates with empty eol: %v", err)
	}
	if len(dates) != 0 {
		t.Errorf("dates = %v; want no entry for an empty eol", dates)
	}
}

func TestReadEOLDatesMissingFile(t *testing.T) {
	if _, err := readEOLDates(filepath.Join(t.TempDir(), "absent.csv")); err == nil {
		t.Error("readEOLDates succeeded for a missing file, want error")
	}
}

func TestImageTags(t *testing.T) {
	now := time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC)
	eol := eolDates{
		images.Series{Major: 10, Minor: 10}: time.Date(2012, 4, 10, 0, 0, 0, 0, time.UTC),
		images.Series{Major: 24, Minor: 4}:  time.Date(2029, 5, 31, 0, 0, 0, 0, time.UTC),
	}
	cases := []struct {
		name     string
		artifact images.Artifact
		series   images.Series
		tags     []string
	}{
		{
			"ubuntu amd64 is a supported canonical image",
			images.Artifact{Project: "ubuntu", Architecture: "amd64"},
			images.Series{Major: 24, Minor: 4},
			[]string{tagCanonical, tagSupported},
		},
		{
			"ubuntu arm64 is a concept",
			images.Artifact{Project: "ubuntu", Architecture: "arm64"},
			images.Series{Major: 24, Minor: 4},
			[]string{tagCanonical, tagConcept},
		},
		{
			"ubuntu amd64v3 is a concept",
			images.Artifact{Project: "ubuntu", Architecture: "amd64v3"},
			images.Series{Major: 24, Minor: 4},
			[]string{tagCanonical, tagConcept},
		},
		{
			"ubuntu riscv64 variant is a concept",
			images.Artifact{Project: "ubuntu", Architecture: "riscv64+icicle"},
			images.Series{Major: 24, Minor: 4},
			[]string{tagCanonical, tagConcept},
		},
		{
			"ubuntu-server arm64 is supported, not a concept",
			images.Artifact{Project: "ubuntu-server", Architecture: "arm64"},
			images.Series{Major: 24, Minor: 4},
			[]string{tagCanonical, tagSupported},
		},
		{
			"ubuntu-core is canonical",
			images.Artifact{Project: "ubuntu-core", Architecture: "amd64"},
			images.Series{Major: 24, Minor: 4},
			[]string{tagCanonical, tagSupported},
		},
		{
			"community flavour is supported",
			images.Artifact{Project: "kubuntu", Architecture: "amd64"},
			images.Series{Major: 24, Minor: 4},
			[]string{tagCommunity, tagSupported},
		},
		{
			"community flavour on a concept architecture stays supported",
			images.Artifact{Project: "kubuntu", Architecture: "arm64"},
			images.Series{Major: 24, Minor: 4},
			[]string{tagCommunity, tagSupported},
		},
		{
			"community flavour past eol keeps supported and adds end-of-life",
			images.Artifact{Project: "kubuntu", Architecture: "amd64"},
			images.Series{Major: 10, Minor: 10},
			[]string{tagCommunity, tagSupported, tagEndOfLife},
		},
		{
			"canonical concept past eol keeps concept and adds end-of-life",
			images.Artifact{Project: "ubuntu", Architecture: "arm64"},
			images.Series{Major: 10, Minor: 10},
			[]string{tagCanonical, tagConcept, tagEndOfLife},
		},
		{
			"canonical supported image past eol keeps supported",
			images.Artifact{Project: "ubuntu", Architecture: "amd64"},
			images.Series{Major: 10, Minor: 10},
			[]string{tagCanonical, tagSupported, tagEndOfLife},
		},
		{
			"beta version is tagged beta instead of supported",
			images.Artifact{Project: "ubuntu", Architecture: "amd64", Version: "24.04-beta"},
			images.Series{Major: 24, Minor: 4},
			[]string{tagCanonical, tagBeta},
		},
		{
			"beta version is tagged beta instead of concept",
			images.Artifact{Project: "ubuntu", Architecture: "arm64", Version: "26.04-beta"},
			images.Series{Major: 26, Minor: 4},
			[]string{tagCanonical, tagBeta},
		},
		{
			"beta version of an end-of-life series stays beta and is end-of-life",
			images.Artifact{Project: "ubuntu", Architecture: "amd64", Version: "10.10-beta"},
			images.Series{Major: 10, Minor: 10},
			[]string{tagCanonical, tagBeta, tagEndOfLife},
		},
		{
			"snapshot version is tagged snapshot instead of supported",
			images.Artifact{Project: "ubuntu", Architecture: "amd64", Version: "26.04-snapshot"},
			images.Series{Major: 26, Minor: 4},
			[]string{tagCanonical, tagSnapshot},
		},
		{
			"snapshot version of an end-of-life series is also end-of-life",
			images.Artifact{Project: "ubuntu", Architecture: "amd64", Version: "10.10-snapshot"},
			images.Series{Major: 10, Minor: 10},
			[]string{tagCanonical, tagSnapshot, tagEndOfLife},
		},
		{
			"community beta is tagged beta instead of supported",
			images.Artifact{Project: "kubuntu", Architecture: "amd64", Version: "24.04-beta"},
			images.Series{Major: 24, Minor: 4},
			[]string{tagCommunity, tagBeta},
		},
		{
			"xubuntu minimal riscv64 is canonical",
			images.Artifact{Project: "xubuntu", Subproject: "minimal", Architecture: "riscv64"},
			images.Series{Major: 24, Minor: 4},
			[]string{tagCanonical, tagSupported},
		},
		{
			"xubuntu minimal riscv64 variant is canonical",
			images.Artifact{Project: "xubuntu", Subproject: "minimal", Architecture: "riscv64+icicle"},
			images.Series{Major: 24, Minor: 4},
			[]string{tagCanonical, tagSupported},
		},
		{
			"xubuntu minimal on another architecture is community",
			images.Artifact{Project: "xubuntu", Subproject: "minimal", Architecture: "amd64"},
			images.Series{Major: 24, Minor: 4},
			[]string{tagCommunity, tagSupported},
		},
		{
			"unknown series is not end-of-life",
			images.Artifact{Project: "ubuntu", Architecture: "amd64"},
			images.Series{Major: 99, Minor: 10},
			[]string{tagCanonical, tagSupported},
		},
	}
	for _, tc := range cases {
		if got := imageTags(tc.artifact, tc.series, eol, now); !slices.Equal(got, tc.tags) {
			t.Errorf("%s: tags = %v; want %v", tc.name, got, tc.tags)
		}
	}
}
