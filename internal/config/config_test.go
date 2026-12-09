package config

import (
	"os"
	"path/filepath"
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
endpoint = "https://radosgw.example.com:443/"
access_key_id = "access"
secret_access_key = "secret"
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
	if cfg.Storage.Provider != "Ceph" {
		t.Errorf("Provider = %q, want Ceph", cfg.Storage.Provider)
	}
	if cfg.Storage.PublicURL != "https://images.example.com" {
		t.Errorf("PublicURL = %q, want trailing slash trimmed", cfg.Storage.PublicURL)
	}
}

func TestLoadCDImageSyncRejected(t *testing.T) {
	// cdimage-sync has its own configuration file: a leftover section in the
	// ubimi configuration is an unknown key, not a silently ignored one.
	_, err := Load(write(t, minimal+`
[cdimage_sync]
work_dir = "/tmp/x"
`))
	if err == nil {
		t.Fatal("Load accepted a [cdimage_sync] section, want error")
	}
	if !strings.Contains(err.Error(), "cdimage_sync") {
		t.Errorf("error = %v, want it to name the unknown section", err)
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
		"missing endpoint": `
[storage]
access_key_id = "access"
secret_access_key = "secret"
public_url = "https://images.example.com"
`,
		"relative endpoint": `
[storage]
endpoint = "radosgw.example.com"
access_key_id = "access"
secret_access_key = "secret"
public_url = "https://images.example.com"
`,
		"missing access key": `
[storage]
endpoint = "https://radosgw.example.com"
secret_access_key = "secret"
public_url = "https://images.example.com"
`,
		"missing secret": `
[storage]
endpoint = "https://radosgw.example.com"
access_key_id = "access"
public_url = "https://images.example.com"
`,
		"missing public_url": `
[storage]
endpoint = "https://radosgw.example.com"
access_key_id = "access"
secret_access_key = "secret"
`,
		"relative public_url": `
[storage]
endpoint = "https://radosgw.example.com"
access_key_id = "access"
secret_access_key = "secret"
public_url = "images.example.com"
`,
		"removed keystone key": `
[storage]
auth_url = "https://keystone.example.com/v3"
endpoint = "https://radosgw.example.com"
access_key_id = "access"
secret_access_key = "secret"
public_url = "https://images.example.com"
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

// TestLoadExample keeps the shipped ubimi example loadable and free of unknown
// keys.
func TestLoadExample(t *testing.T) {
	if _, err := Load(filepath.Join("..", "..", "config.example.toml")); err != nil {
		t.Errorf("Load(config.example.toml): %v", err)
	}
}

func TestRsyncModuleNames(t *testing.T) {
	cases := []struct {
		name string
		cfg  RsyncConfig
		want []string
	}{
		{"default layouts", RsyncConfig{}, []string{"cdimage", "releases", "old-releases", "images"}},
		{"explicit modules", RsyncConfig{Modules: []string{"images", "legacy"}}, []string{"images", "legacy"}},
	}
	for _, tc := range cases {
		if got := tc.cfg.ModuleNames(); strings.Join(got, ",") != strings.Join(tc.want, ",") {
			t.Errorf("%s: ModuleNames() = %v, want %v", tc.name, got, tc.want)
		}
	}
}
