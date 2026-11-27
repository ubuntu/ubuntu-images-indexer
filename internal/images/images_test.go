package images

import (
	"testing"
	"time"
)

func TestParseVersion(t *testing.T) {
	good := []string{
		"24.04",
		"24.04.3",
		"24.04.5.1",
		"26.10",
		"24",
		"9.04",
	}
	for _, in := range good {
		got, ok := ParseVersion(in)
		if !ok {
			t.Errorf("ParseVersion(%q) = false; want true", in)
			continue
		}
		if out := got.String(); out != in {
			t.Errorf("ParseVersion(%q).String() = %q; want %q", in, out, in)
		}
	}

	bad := []string{"", "24.", ".04", "24..4", "beta", "24.04a", "-1", "24.4.5.x"}
	for _, in := range bad {
		if got, ok := ParseVersion(in); ok {
			t.Errorf("ParseVersion(%q) = %v, true; want false", in, got)
		}
	}
}

func TestVersionCompare(t *testing.T) {
	cases := []struct {
		a, b Version
		want int
	}{
		{Version{24, 4}, Version{24, 4}, 0},
		{Version{24, 4}, Version{24, 4, 0}, 0}, // missing component is zero
		{Version{24, 4}, Version{24, 4, 3}, -1},
		{Version{24, 4, 3}, Version{24, 4, 5}, -1},
		{Version{24, 4, 5}, Version{24, 4, 5, 1}, -1},
		{Version{26, 4}, Version{24, 4}, 1},
		{Version{26, 10}, Version{26, 4}, 1},
	}
	for _, tc := range cases {
		if got := tc.a.Compare(tc.b); got != tc.want {
			t.Errorf("%v.Compare(%v) = %d; want %d", tc.a, tc.b, got, tc.want)
		}
		if got := tc.b.Compare(tc.a); got != -tc.want {
			t.Errorf("%v.Compare(%v) = %d; want %d (inverse)", tc.b, tc.a, got, -tc.want)
		}
	}
}

func TestVersionSeries(t *testing.T) {
	cases := []struct {
		in   Version
		want Series
		ok   bool
	}{
		{Version{24, 4, 3}, Series{24, 4}, true},
		{Version{26, 10}, Series{26, 10}, true},
		{Version{24}, Series{}, false},
		{Version{}, Series{}, false},
	}
	for _, tc := range cases {
		got, ok := tc.in.Series()
		if ok != tc.ok || got != tc.want {
			t.Errorf("%v.Series() = %v, %v; want %v, %v", tc.in, got, ok, tc.want, tc.ok)
		}
	}
	if got := (Series{24, 4}).String(); got != "24.04" {
		t.Errorf("Series{24,4}.String() = %q; want %q", got, "24.04")
	}
	if got := (Series{26, 10}).String(); got != "26.10" {
		t.Errorf("Series{26,10}.String() = %q; want %q", got, "26.10")
	}
}

func TestParseRelease(t *testing.T) {
	cases := []struct {
		in        string
		version   Version
		milestone string
		ok        bool
	}{
		{"24.04", Version{24, 4}, "", true},
		{"24.04.3", Version{24, 4, 3}, "", true},
		{"beta", nil, "beta", true},
		{"", nil, "", false},
		{"a/b", nil, "", false},
	}
	for _, tc := range cases {
		got, ok := ParseRelease(tc.in)
		if ok != tc.ok {
			t.Errorf("ParseRelease(%q) ok = %v; want %v", tc.in, ok, tc.ok)
			continue
		}
		if !tc.ok {
			continue
		}
		if got.Milestone != tc.milestone || got.Version.Compare(tc.version) != 0 {
			t.Errorf("ParseRelease(%q) = %+v; want version %v milestone %q", tc.in, got, tc.version, tc.milestone)
		}
	}
}

func TestParseArtifact(t *testing.T) {
	cases := []struct {
		path string
		want Artifact
		ok   bool
	}{
		{
			"ubuntu_desktop_24.04.3_amd64_20240418.iso",
			Artifact{"ubuntu", "desktop", "24.04.3", "amd64", "20240418", ".iso"},
			true,
		},
		{
			"kubuntu_desktop_24.04.5_amd64_20240418.iso.zsync",
			Artifact{"kubuntu", "desktop", "24.04.5", "amd64", "20240418", ".iso.zsync"},
			true,
		},
		{
			"ubuntu-server_live_24.04.3_arm64_20240418.iso",
			Artifact{"ubuntu-server", "live", "24.04.3", "arm64", "20240418", ".iso"},
			true,
		},
		{
			"ubuntu-base_26.04_amd64_20260418.tar.gz",
			Artifact{"ubuntu-base", "", "26.04", "amd64", "20260418", ".tar.gz"},
			true,
		},
		{
			"ubuntu-core_24_amd64_20240419.img.xz",
			Artifact{"ubuntu-core", "", "24", "amd64", "20240419", ".img.xz"},
			true,
		},
		{
			"xubuntu_minimal_24.04.3_amd64_20240418.iso.sha256.gpg",
			Artifact{"xubuntu", "minimal", "24.04.3", "amd64", "20240418", ".iso.sha256.gpg"},
			true,
		},
		{
			"24.04.3/ubuntu/ubuntu_desktop_24.04.3_amd64_20240418.iso",
			Artifact{"ubuntu", "desktop", "24.04.3", "amd64", "20240418", ".iso"},
			true,
		},
		{
			"ubuntu_desktop_24.04.3_amd64_20240418-1.iso",
			Artifact{"ubuntu", "desktop", "24.04.3", "amd64", "20240418-1", ".iso"},
			true,
		},
		{
			"ubuntu_netboot_24.04.5_arm64+largemem_20240418-2.tar.gz",
			Artifact{"ubuntu", "netboot", "24.04.5", "arm64+largemem", "20240418-2", ".tar.gz"},
			true,
		},
		{
			"ubuntu_desktop_24.04.3_amd64_20240418-0.iso",
			Artifact{"ubuntu", "desktop", "24.04.3", "amd64", "20240418", ".iso"},
			true,
		},
		{"", Artifact{}, false},
		{"SHA256SUMS", Artifact{}, false},
		{"HEADER.html", Artifact{}, false},
		{"linux", Artifact{}, false},
		{"amd64/linux", Artifact{}, false},
		{"24.04/ubuntu", Artifact{}, false},
		{"ubuntu_desktop_24.04.3_amd64.iso", Artifact{}, false},            // no build date
		{"ubuntu_desktop_amd64_20240418.iso", Artifact{}, false},           // no version
		{"ubuntu_desktop_24.04.3_20240418.iso", Artifact{}, false},         // no architecture
		{"ubuntu_desktop_24.04.3_amd64_2024041.iso", Artifact{}, false},    // truncated date
		{"ubuntu_desktop_24.04.3_amd64_20240418-x.iso", Artifact{}, false}, // bad build counter
		{"ubuntu_desktop_24.04.3_arm64+_20240418.iso", Artifact{}, false},  // empty arch variant
		{"ubuntu_desktop_24.04.3_AMD64_20240418.iso", Artifact{}, false},
		{"ubuntu_desktop_24.04.3_64_20240418.iso", Artifact{}, false},
		{"ubuntu_desktop_24.04.3_mips64el_20240418.iso", Artifact{}, false},
		{"ubuntu_desktop_24.04.3_notanarch_20240418.iso", Artifact{}, false},
		{"ubuntu_extra_desktop_24.04.3_amd64_20240418.iso", Artifact{}, false},
	}
	for _, tc := range cases {
		got, ok := ParseArtifact(tc.path)
		if ok != tc.ok || got != tc.want {
			t.Errorf("ParseArtifact(%q) = %+v, %v; want %+v, %v", tc.path, got, ok, tc.want, tc.ok)
		}
	}
}

func TestParseSerial(t *testing.T) {
	cases := []struct {
		in    string
		date  string
		build int
		ok    bool
	}{
		{"20240418", "20240418", 0, true},
		{"20240418-1", "20240418-1", 1, true},
		{"20240418.1", "20240418-1", 1, true},
		{"20240418-0", "20240418", 0, true},
		{"20240230", "", 0, false}, // not a calendar date
		{"2024041", "", 0, false},
		{"20240418-", "", 0, false},
		{"20240418-x", "", 0, false},
		{"20240418-1-2", "", 0, false},
		{"", "", 0, false},
	}
	for _, tc := range cases {
		got, ok := ParseSerial(tc.in)
		if ok != tc.ok {
			t.Errorf("ParseSerial(%q) ok = %v; want %v", tc.in, ok, tc.ok)
			continue
		}
		if !ok {
			continue
		}
		if got.String() != tc.date || got.Build != tc.build {
			t.Errorf("ParseSerial(%q) = %v (%q); want date %q build %d", tc.in, got, got.String(), tc.date, tc.build)
		}
	}
}

func TestDateSerial(t *testing.T) {
	got := DateSerial(time.Date(2026, 4, 23, 18, 45, 1, 0, time.FixedZone("x", 3600)))
	if want := "20260423"; got.String() != want {
		t.Errorf("DateSerial(...).String() = %q; want %q", got.String(), want)
	}
}

func TestSerialCompare(t *testing.T) {
	mustSerial := func(s string) Serial {
		t.Helper()
		serial, ok := ParseSerial(s)
		if !ok {
			t.Fatalf("ParseSerial(%q) failed", s)
		}
		return serial
	}
	cases := []struct {
		a, b string
		want int
	}{
		{"20240418", "20240418", 0},
		{"20240418", "20240419", -1},
		{"20240418-1", "20240418", 1},
		{"20240418-1", "20240418-2", -1},
	}
	for _, tc := range cases {
		if got := mustSerial(tc.a).Compare(mustSerial(tc.b)); got != tc.want {
			t.Errorf("%s.Compare(%s) = %d; want %d", tc.a, tc.b, got, tc.want)
		}
	}
}

func TestParseArchitecture(t *testing.T) {
	good := []struct {
		path string
		want string
	}{
		{"ubuntu_desktop_24.04.3_amd64_20240418.iso", "amd64"},
		{"ubuntu_desktop_24.04.3_arm64_20240418.iso.sha256", "arm64"},
		{"ubuntu_desktop_24.04.3_armhf_20240418.iso", "armhf"},
		{"ubuntu_desktop_24.04.3_i386_20240418.iso", "i386"},
		{"ubuntu-base_14.04.5_powerpc_20160421.tar.gz", "powerpc"},
		{"ubuntu_desktop_26.10_amd64v3_20261018.iso", "amd64v3"},
		{"ubuntu_desktop_24.04.3_ppc64el_20240418.iso.sha256.gpg", "ppc64el"},
		{"ubuntu_desktop_24.04.3_riscv64_20240418.iso", "riscv64"},
		{"ubuntu_desktop_24.04.3_s390x_20240418.iso", "s390x"},
		{"ubuntu-base_24.04.3_arm64_20240418.tar.gz", "arm64"},
		{"ubuntu-core_24_amd64_20240419.img.xz", "amd64"},
		{"ubuntu-server_preinstalled_24.04_arm64_20240418.img.xz", "arm64"},
		{"kubuntu_desktop_24.04.5_amd64_20240418.iso.zsync", "amd64"},
		{"24.04.3/ubuntu/ubuntu_desktop_24.04.3_amd64_20240418.iso", "amd64"},
		{"ubuntu_netboot_24.04.5_arm64+largemem_20240418-1.tar.gz", "arm64+largemem"},
		{"ubuntu_desktop_26.04_riscv64+unmatched_20260418.iso", "riscv64+unmatched"},
		{"ubuntu_netbook_10.10_armel+dove_20101010.img", "armel+dove"},
		{"ubuntu_server_6.06.1_sparc_20060810.iso", "sparc"},
		{"ubuntu_mid_9.04_lpia_20090423.img", "lpia"},
		{"ubuntu_alternate_7.10_hppa_20071018.iso", "hppa"},
		{"ubuntu_server_8.04_ia64_20080424.iso", "ia64"},
	}
	for _, tc := range good {
		got, ok := ParseArchitecture(tc.path)
		if !ok || got != tc.want {
			t.Errorf("ParseArchitecture(%q) = %q, %v; want %q, true", tc.path, got, ok, tc.want)
		}
	}

	bad := []string{
		"",
		"SHA256SUMS",
		"HEADER.html",
		"linux",
		"amd64/linux",
		"24.04/ubuntu",
		"ubuntu_desktop_24.04.3_amd64.iso",    // no build date
		"ubuntu_desktop_24.04.3_20240418.iso", // no architecture
		"ubuntu_desktop_24.04.3_amd64_2024041.iso", // truncated date
		"ubuntu_desktop_24.04.3_AMD64_20240418.iso",
		"ubuntu_desktop_24.04.3_64_20240418.iso",
		"ubuntu_desktop_24.04.3_mips64el_20240418.iso",
		"ubuntu_desktop_24.04.3_notanarch_20240418.iso",
	}
	for _, path := range bad {
		if got, ok := ParseArchitecture(path); ok {
			t.Errorf("ParseArchitecture(%q) = %q, true; want false", path, got)
		}
	}
}

func TestCutArchitecture(t *testing.T) {
	cases := []struct {
		in, arch, rest string
		ok             bool
	}{
		{"amd64.iso", "amd64", ".iso", true},
		{"amd64v3.iso", "amd64v3", ".iso", true},
		{"powerpc.manifest", "powerpc", ".manifest", true},
		{"arm64+largemem.tar.gz", "arm64+largemem", ".tar.gz", true},
		{"amd64foo.iso", "amd64", "foo.iso", true},
		{"notanarch.iso", "", "", false},
		{"amd64+.iso", "", "", false},
	}
	for _, tc := range cases {
		arch, rest, ok := CutArchitecture(tc.in)
		if arch != tc.arch || rest != tc.rest || ok != tc.ok {
			t.Errorf("CutArchitecture(%q) = %q, %q, %v; want %q, %q, %v", tc.in, arch, rest, ok, tc.arch, tc.rest, tc.ok)
		}
	}
}

func TestParse(t *testing.T) {
	cases := []struct {
		container  string
		name       string
		release    string
		product    string
		project    string
		subproject string
		version    string
		arch       string
		path       string
		ok         bool
	}{
		{"noble", "24.04.3/ubuntu/ubuntu_desktop_24.04.3_amd64_20240418.iso", "24.04.3", "ubuntu", "ubuntu", "desktop", "24.04.3", "amd64", "ubuntu_desktop_24.04.3_amd64_20240418.iso", true},
		{"noble", "24.04.3/ubuntu/ubuntu_desktop_24.04.3_arm64_20240418.iso.sha256", "24.04.3", "ubuntu", "ubuntu", "desktop", "24.04.3", "arm64", "ubuntu_desktop_24.04.3_arm64_20240418.iso.sha256", true},
		{"noble", "24.04/ubuntu-wsl/ubuntu-wsl_24.04_amd64_20240418.wsl", "24.04", "ubuntu-wsl", "ubuntu-wsl", "", "24.04", "amd64", "ubuntu-wsl_24.04_amd64_20240418.wsl", true},
		{"noble", "24.04/ubuntu-server/ubuntu-server_live_24.04_amd64_20240418.iso", "24.04", "ubuntu-server", "ubuntu-server", "live", "24.04", "amd64", "ubuntu-server_live_24.04_amd64_20240418.iso", true},
		{"noble", "24.04/ubuntu/SHA256SUMS", "24.04", "ubuntu", "", "", "", "", "SHA256SUMS", true},
		{"noble", "24.04-beta/ubuntu/ubuntu_desktop_24.04-beta_amd64_20240322.iso", "24.04-beta", "ubuntu", "ubuntu", "desktop", "24.04-beta", "amd64", "ubuntu_desktop_24.04-beta_amd64_20240322.iso", true},
		{"resolute", "26.04.1/ubuntu/ubuntu_desktop_26.04.1_amd64_20260418.iso", "26.04.1", "ubuntu", "ubuntu", "desktop", "26.04.1", "amd64", "ubuntu_desktop_26.04.1_amd64_20260418.iso", true},
		{"resolute", "26.04/ubuntu-base/ubuntu-base_26.04_arm64_20260418.tar.gz", "26.04", "ubuntu-base", "ubuntu-base", "", "26.04", "arm64", "ubuntu-base_26.04_arm64_20260418.tar.gz", true},
		{"stonking", "26.10/ubuntu/ubuntu_desktop_26.10_amd64_20260418.iso", "26.10", "ubuntu", "ubuntu", "desktop", "26.10", "amd64", "ubuntu_desktop_26.10_amd64_20260418.iso", true},
		{"noble", "HEADER.html", "", "", "", "", "", "", "", false},
		{"noble", "", "", "", "", "", "", "", "", false},
		{"noble", "24.04", "", "", "", "", "", "", "", false},
		{"noble", "/ubuntu/a.iso", "", "", "", "", "", "", "", false},
	}
	for _, tc := range cases {
		got, ok := Parse(tc.container, tc.name)
		if ok != tc.ok {
			t.Errorf("Parse(%q, %q) ok = %v; want %v", tc.container, tc.name, ok, tc.ok)
			continue
		}
		if !tc.ok {
			continue
		}
		if got.Container != tc.container || got.Product != tc.product || got.Project != tc.project || got.Subproject != tc.subproject || got.Version != tc.version || got.Architecture != tc.arch || got.Path != tc.path || got.Release.String() != tc.release {
			t.Errorf("Parse(%q, %q) = %+v; want container %q release %q product %q project %q subproject %q version %q architecture %q path %q", tc.container, tc.name, got, tc.container, tc.release, tc.product, tc.project, tc.subproject, tc.version, tc.arch, tc.path)
		}
	}
}

func TestObjectSeries(t *testing.T) {
	versioned, _ := Parse("noble", "24.04.3/ubuntu/ubuntu_desktop_24.04.3_amd64_20240418.iso")
	if s, ok := versioned.Series(); !ok || s != (Series{24, 4}) {
		t.Errorf("versioned.Series() = %v, %v; want {24 4}, true", s, ok)
	}
	milestone, _ := Parse("noble", "24.04-beta/ubuntu/ubuntu_desktop_24.04-beta_amd64_20240322.iso")
	if s, ok := milestone.Series(); ok {
		t.Errorf("milestone.Series() = %v, true; want false", s)
	}
}
