package config

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func write(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

const minimal = `
[storage]
auth_url = "https://keystone.example.com/v3"
user = "ubimi"
password = "secret"
project = "images"
public_url = "https://images.example.com/"
`

func TestLoadDefaults(t *testing.T) {
	cfg, err := Load(write(t, minimal))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Listen != ":8080" {
		t.Errorf("Listen = %q, want :8080", cfg.Listen)
	}
	if got := time.Duration(cfg.Index.RefreshInterval); got != 5*time.Minute {
		t.Errorf("RefreshInterval = %v, want 5m", got)
	}
	if cfg.Storage.PublicURL != "https://images.example.com" {
		t.Errorf("PublicURL = %q, want trailing slash trimmed", cfg.Storage.PublicURL)
	}
	sync := cfg.CDImageSync
	if sync.RsyncURL != "rsync://cdimage.ubuntu.com/cdimage" || sync.HTTPURL != "https://cdimage.ubuntu.com" {
		t.Errorf("CDImageSync URLs = %q, %q", sync.RsyncURL, sync.HTTPURL)
	}
	if sync.Concurrency != 4 || sync.WorkDir != "/var/tmp/cdimage-sync" {
		t.Errorf("CDImageSync defaults = %+v", sync)
	}
	if !sync.VerifyEnabled() {
		t.Error("VerifyEnabled() = false by default")
	}
}

func TestLoadCDImageSync(t *testing.T) {
	cfg, err := Load(write(t, minimal+`
[cdimage_sync]
rsync_url = "rsync://example.com/cdimage"
http_url = "https://example.com"
work_dir = "/tmp/x"
concurrency = 2
verify = false
swift_args = ["--segment-size", "1073741824"]
`))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	got := cfg.CDImageSync
	if got.Concurrency != 2 || got.VerifyEnabled() {
		t.Errorf("CDImageSync = %+v; want concurrency 2 and verification disabled", got)
	}
	if len(got.SwiftArgs) != 2 {
		t.Errorf("SwiftArgs = %v", got.SwiftArgs)
	}
	if got.Bsdtar != "bsdtar" || got.Swift != "swift" || got.Rsync != "rsync" {
		t.Errorf("command defaults = %+v", got)
	}
}

func TestStorageSwiftEnv(t *testing.T) {
	cases := []struct {
		name string
		cfg  StorageConfig
		want []string
	}{
		{
			name: "auth v1 omits empty options",
			cfg: StorageConfig{
				AuthURL:  "http://127.0.0.1:8080/auth/v1.0",
				User:     "test:tester",
				Password: "testing",
			},
			want: []string{
				"OS_AUTH_URL=http://127.0.0.1:8080/auth/v1.0",
				"OS_USERNAME=test:tester",
				"OS_PASSWORD=testing",
			},
		},
		{
			name: "auth v3 maps every option",
			cfg: StorageConfig{
				AuthURL:       "https://keystone.example.com/v3",
				User:          "ubimi",
				Password:      "secret",
				UserDomain:    "Default",
				Project:       "images",
				ProjectDomain: "Default",
				Region:        "RegionOne",
				StorageURL:    "https://radosgw.example.com/swift/v1/AUTH_account",
			},
			want: []string{
				"OS_AUTH_URL=https://keystone.example.com/v3",
				"OS_USERNAME=ubimi",
				"OS_PASSWORD=secret",
				"OS_USER_DOMAIN_NAME=Default",
				"OS_PROJECT_NAME=images",
				"OS_PROJECT_DOMAIN_NAME=Default",
				"OS_REGION_NAME=RegionOne",
				"OS_STORAGE_URL=https://radosgw.example.com/swift/v1/AUTH_account",
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.cfg.SwiftEnv(); !slices.Equal(got, tc.want) {
				t.Errorf("SwiftEnv() = %v; want %v", got, tc.want)
			}
		})
	}
}

func TestLoadLayouts(t *testing.T) {
	cfg, err := Load(write(t, minimal+`
[layouts]
"cdimage.ubuntu.com" = "cdimage"
"releases.ubuntu.com" = "releases"
`))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got := cfg.Layouts["cdimage.ubuntu.com"]; got != "cdimage" {
		t.Errorf("cdimage.ubuntu.com = %q, want cdimage", got)
	}
	if got := cfg.Layouts["releases.ubuntu.com"]; got != "releases" {
		t.Errorf("releases.ubuntu.com = %q, want releases", got)
	}
}

func TestLoadValidation(t *testing.T) {
	cases := map[string]string{
		"missing public_url": `
[storage]
auth_url = "https://k/v3"
user = "u"
password = "p"
project = "pr"
`,
		"relative public_url": `
[storage]
auth_url = "https://k/v3"
user = "u"
password = "p"
project = "pr"
public_url = "images.example.com"
`,
		"relative storage_url": `
[storage]
auth_url = "https://k/v3"
user = "u"
password = "p"
project = "pr"
public_url = "https://images.example.com"
storage_url = "radosgw.example.com/swift/v1/AUTH_account"
`,
		"unknown layout": minimal + `
[layouts]
"example.com" = "nope"
`,
	}
	for name, body := range cases {
		if _, err := Load(write(t, body)); err == nil {
			t.Errorf("%s: Load succeeded, want error", name)
		}
	}
}

func TestLoadAuthVersions(t *testing.T) {
	cases := map[string]struct {
		body  string
		valid bool
	}{
		"v1 needs no project": {`
[storage]
auth_url = "https://identity.example.com/v1.0"
user = "u"
password = "p"
public_url = "https://images.example.com"
`, true},
		"v2 needs project": {`
[storage]
auth_url = "https://identity.example.com/v2.0"
user = "u"
password = "p"
public_url = "https://images.example.com"
`, false},
		"explicit v1 needs no project": {`
[storage]
auth_version = 1
auth_url = "https://identity.example.com/"
user = "u"
password = "p"
public_url = "https://images.example.com"
`, true},
		"explicit v3 needs project": {`
[storage]
auth_version = 3
auth_url = "https://identity.example.com/"
user = "u"
password = "p"
public_url = "https://images.example.com"
`, false},
		"invalid auth_version": {`
[storage]
auth_version = 4
auth_url = "https://identity.example.com/v3"
user = "u"
password = "p"
project = "pr"
public_url = "https://images.example.com"
`, false},
	}
	for name, tc := range cases {
		_, err := Load(write(t, tc.body))
		if tc.valid && err != nil {
			t.Errorf("%s: Load: %v", name, err)
		}
		if !tc.valid && err == nil {
			t.Errorf("%s: Load succeeded, want error", name)
		}
	}
}

// TestLoadRejectsUnknownKeys guards against stale sections lingering silently:
// the redirect farm's [[route]] tables were removed from the code long before
// the config stopped carrying them.
func TestLoadRejectsUnknownKeys(t *testing.T) {
	_, err := Load(write(t, minimal+`
[[route]]
host   = "old-images.example.com"
target = "https://images.example.com/{path}"
`))
	if err == nil {
		t.Fatal("Load accepted an unknown [[route]] table, want error")
	}
	if !strings.Contains(err.Error(), "route") {
		t.Errorf("error = %v, want it to name the unknown key", err)
	}
}

// TestLoadExample keeps the shipped example loadable and free of unknown keys.
func TestLoadExample(t *testing.T) {
	if _, err := Load(filepath.Join("..", "..", "config.example.toml")); err != nil {
		t.Fatalf("Load(config.example.toml): %v", err)
	}
}

func TestRsyncModuleNames(t *testing.T) {
	cases := []struct {
		name string
		cfg  RsyncConfig
		want []string
	}{
		{"default layouts", RsyncConfig{}, []string{"cdimage", "releases", "images"}},
		{"explicit modules", RsyncConfig{Modules: []string{"images", "legacy"}}, []string{"images", "legacy"}},
	}
	for _, tc := range cases {
		if got := tc.cfg.ModuleNames(); strings.Join(got, ",") != strings.Join(tc.want, ",") {
			t.Errorf("%s: ModuleNames() = %v, want %v", tc.name, got, tc.want)
		}
	}
}
