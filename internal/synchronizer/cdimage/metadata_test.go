package cdimage

import (
	"strings"
	"testing"
)

func TestParseDiskInfo(t *testing.T) {
	cases := []struct {
		name string
		line string
		want DiskInfo
		ok   bool
	}{
		{
			"quoted codename",
			`Ubuntu 26.04 "Resolute Raccoon" Release arm64 (20260423.1)`,
			DiskInfo{Version: "26.04", Codename: "Resolute Raccoon", CodenameSlug: "resolute", Architecture: "arm64", Serial: serial(t, "20260423.1")},
			true,
		},
		{
			"LTS",
			`Ubuntu-Server 24.04.3 LTS "Noble Numbat" Release amd64 (20250819)`,
			DiskInfo{Version: "24.04.3", Codename: "Noble Numbat", CodenameSlug: "noble", Architecture: "amd64", Serial: serial(t, "20250819")},
			true,
		},
		{
			"no codename",
			`Ubuntu 24.04 Release arm64 (20240418)`,
			DiskInfo{Version: "24.04", Architecture: "arm64", Serial: serial(t, "20240418")},
			true,
		},
		{"garbage", "hello world", DiskInfo{}, false},
	}
	for _, tc := range cases {
		got, err := ParseDiskInfo([]byte(tc.line + "\n"))
		if (err == nil) != tc.ok {
			t.Errorf("%s: ParseDiskInfo error = %v; want ok=%v", tc.name, err, tc.ok)
			continue
		}
		if tc.ok && got != tc.want {
			t.Errorf("%s: ParseDiskInfo = %+v; want %+v", tc.name, got, tc.want)
		}
	}
}

func TestDiskInfoValidate(t *testing.T) {
	cat := testCatalog(t)
	good := DiskInfo{Version: "26.04", CodenameSlug: "resolute", Architecture: "amd64", Serial: serial(t, "20260418")}
	if err := good.Validate("ubuntu/releases/26.04/release/ubuntu-26.04-live-server-amd64.iso", cat); err != nil {
		t.Errorf("Validate good: %v", err)
	}
	cases := map[string]DiskInfo{
		"wrong series":   {Version: "24.04", CodenameSlug: "resolute", Architecture: "amd64"},
		"wrong arch":     {Version: "26.04", CodenameSlug: "resolute", Architecture: "arm64"},
		"wrong codename": {Version: "26.04", CodenameSlug: "noble", Architecture: "amd64"},
	}
	for name, info := range cases {
		if err := info.Validate("ubuntu/releases/26.04/release/ubuntu-26.04-live-server-amd64.iso", cat); err == nil {
			t.Errorf("%s: Validate succeeded, want error", name)
		}
	}

	variant := DiskInfo{Version: "26.04", CodenameSlug: "resolute", Architecture: "arm64"}
	if err := variant.Validate("ubuntu/releases/26.04/release/ubuntu-26.04-netboot-arm64+largemem.tar.gz", cat); err != nil {
		t.Errorf("Validate arch variant: %v", err)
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
