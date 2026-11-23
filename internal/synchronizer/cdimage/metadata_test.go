package cdimage

import (
	"strings"
	"testing"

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
