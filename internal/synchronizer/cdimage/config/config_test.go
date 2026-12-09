package config

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func write(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "cdimage-sync.toml")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

const minimalStorage = `
[storage]
auth_url = "https://keystone.example.com/v3"
user = "ubimi"
password = "secret"
project = "images"
`

const minimalSource = `
[[sources]]
name = "cdimage"
layout = "cdimage"
rsync_url = "rsync://example.com/cdimage"
http_url = "https://example.com"
`

const minimal = minimalStorage + minimalSource

func TestLoadDefaults(t *testing.T) {
	cfg, err := Load(write(t, minimal))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Concurrency != 4 || cfg.WorkDir != "/var/tmp/cdimage-sync" {
		t.Errorf("defaults = %+v", cfg)
	}
	if !cfg.VerifyEnabled() {
		t.Error("VerifyEnabled() = false by default")
	}
	if cfg.Bsdtar != "bsdtar" || cfg.Swift != "swift" || cfg.Rsync != "rsync" {
		t.Errorf("command defaults = %+v", cfg)
	}
}

func TestLoad(t *testing.T) {
	cfg, err := Load(write(t, `
work_dir = "/tmp/x"
concurrency = 2
verify = false
swift_args = ["--segment-size", "1073741824"]
`+minimalStorage+`
[[sources]]
name = "cdimage"
layout = "cdimage"
rsync_url = "rsync://example.com/cdimage"
http_url = "https://example.com/"

[[sources]]
name = "releases"
layout = "releases"
rsync_url = "rsync://example.com/releases"
http_url = "https://releases.example.com"
include = ["noble/*"]
exclude = ["*/netboot/*"]
`))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Concurrency != 2 || cfg.VerifyEnabled() {
		t.Errorf("Config = %+v; want concurrency 2 and verification disabled", cfg)
	}
	if len(cfg.SwiftArgs) != 2 {
		t.Errorf("SwiftArgs = %v", cfg.SwiftArgs)
	}
	if len(cfg.Sources) != 2 {
		t.Fatalf("Sources = %+v; want 2", cfg.Sources)
	}
	if src := cfg.Sources[0]; src.Name != "cdimage" || src.Layout != "cdimage" || src.HTTPURL != "https://example.com" {
		t.Errorf("source[0] = %+v; want a cdimage source with the trailing slash trimmed", src)
	}
	if src := cfg.Sources[1]; len(src.Include) != 1 || len(src.Exclude) != 1 {
		t.Errorf("source[1] = %+v; want per-source include/exclude", src)
	}
}

func TestLoadValidation(t *testing.T) {
	cases := map[string]string{
		"missing sources": minimalStorage,
		"missing name": minimalStorage + `
[[sources]]
layout = "cdimage"
rsync_url = "rsync://example.com/cdimage"
http_url = "https://example.com"
`,
		"unsafe name": minimalStorage + `
[[sources]]
name = "a/b"
layout = "cdimage"
rsync_url = "rsync://example.com/cdimage"
http_url = "https://example.com"
`,
		"dotdot name": minimalStorage + `
[[sources]]
name = ".."
layout = "cdimage"
rsync_url = "rsync://example.com/cdimage"
http_url = "https://example.com"
`,
		"duplicate name": minimalStorage + `
[[sources]]
name = "cdimage"
layout = "cdimage"
rsync_url = "rsync://example.com/cdimage"
http_url = "https://example.com"
[[sources]]
name = "cdimage"
layout = "releases"
rsync_url = "rsync://example.com/releases"
http_url = "https://releases.example.com"
`,
		"unknown layout": minimalStorage + `
[[sources]]
name = "x"
layout = "images"
rsync_url = "rsync://example.com/x"
http_url = "https://example.com"
`,
		"missing rsync_url": minimalStorage + `
[[sources]]
name = "x"
layout = "cdimage"
http_url = "https://example.com"
`,
		"relative http_url": minimalStorage + `
[[sources]]
name = "x"
layout = "cdimage"
rsync_url = "rsync://example.com/x"
http_url = "example.com"
`,
		"relative storage_url": `
[storage]
auth_url = "https://keystone.example.com/v3"
user = "ubimi"
password = "secret"
project = "images"
storage_url = "radosgw.example.com/swift/v1/AUTH_account"
[[sources]]
name = "x"
layout = "cdimage"
rsync_url = "rsync://example.com/x"
http_url = "https://example.com"
`,
		"missing auth_url": `
[[sources]]
name = "x"
layout = "cdimage"
rsync_url = "rsync://example.com/x"
http_url = "https://example.com"
`,
		"v3 needs project": `
[storage]
auth_url = "https://identity.example.com/v3"
user = "u"
password = "p"
[[sources]]
name = "x"
layout = "cdimage"
rsync_url = "rsync://example.com/x"
http_url = "https://example.com"
`,
		"legacy section": minimalStorage + `
[cdimage_sync]
work_dir = "/tmp/x"
`,
	}
	for name, body := range cases {
		if _, err := Load(write(t, body)); err == nil {
			t.Errorf("%s: Load succeeded, want error", name)
		}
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

// TestLoadExample keeps the shipped cdimage-sync configuration loadable and
// free of keys that moved to the ubimi configuration.
func TestLoadExample(t *testing.T) {
	if _, err := Load(filepath.Join("..", "..", "..", "..", "config-synchronizer.toml")); err != nil {
		t.Errorf("Load(config-synchronizer.toml): %v", err)
	}
}
