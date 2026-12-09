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

const minimalS3 = `
[s3]
endpoint = "https://radosgw.example.com"
access_key_id = "access"
secret_access_key = "secret"
`

const minimalSource = `
[[sources]]
name = "cdimage"
layout = "cdimage"
rsync_url = "rsync://example.com/cdimage"
http_url = "https://example.com"
`

const minimal = minimalStorage + minimalS3 + minimalSource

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
	if cfg.Bsdtar != "bsdtar" || cfg.Rclone != "rclone" || cfg.Rsync != "rsync" {
		t.Errorf("command defaults = %+v", cfg)
	}
	if cfg.S3.Provider != "Ceph" || cfg.S3.UploadCutoff != "1G" || cfg.S3.ChunkSize != "64M" || cfg.S3.UploadConcurrency != 4 {
		t.Errorf("S3 multipart defaults = %+v", cfg.S3)
	}
}

func TestLoad(t *testing.T) {
	cfg, err := Load(write(t, `
work_dir = "/tmp/x"
concurrency = 2
verify = false
rclone_args = ["--s3-chunk-size", "128M"]
`+minimalStorage+minimalS3+`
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
	if len(cfg.RcloneArgs) != 2 {
		t.Errorf("RcloneArgs = %v", cfg.RcloneArgs)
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
	base := minimalStorage + minimalS3
	source := `
[[sources]]
name = "x"
layout = "cdimage"
rsync_url = "rsync://example.com/x"
http_url = "https://example.com"
`
	cases := map[string]string{
		"missing sources": base,
		"missing name": base + `
[[sources]]
layout = "cdimage"
rsync_url = "rsync://example.com/cdimage"
http_url = "https://example.com"
`,
		"unsafe name": base + `
[[sources]]
name = "a/b"
layout = "cdimage"
rsync_url = "rsync://example.com/cdimage"
http_url = "https://example.com"
`,
		"dotdot name": base + `
[[sources]]
name = ".."
layout = "cdimage"
rsync_url = "rsync://example.com/cdimage"
http_url = "https://example.com"
`,
		"duplicate name": base + `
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
		"unknown layout": base + `
[[sources]]
name = "x"
layout = "images"
rsync_url = "rsync://example.com/x"
http_url = "https://example.com"
`,
		"missing rsync_url": base + `
[[sources]]
name = "x"
layout = "cdimage"
http_url = "https://example.com"
`,
		"relative http_url": base + `
[[sources]]
name = "x"
layout = "cdimage"
rsync_url = "rsync://example.com/x"
http_url = "example.com"
`,
		"missing s3 section": minimalStorage + minimalSource,
		"missing s3 access key": minimalStorage + `
[s3]
endpoint = "https://radosgw.example.com"
secret_access_key = "secret"
` + source,
		"missing s3 secret": minimalStorage + `
[s3]
endpoint = "https://radosgw.example.com"
access_key_id = "access"
` + source,
		"relative s3 endpoint": minimalStorage + `
[s3]
endpoint = "radosgw.example.com"
access_key_id = "access"
secret_access_key = "secret"
` + source,
		"negative upload concurrency": minimalStorage + `
[s3]
endpoint = "https://radosgw.example.com"
access_key_id = "access"
secret_access_key = "secret"
upload_concurrency = -1
` + source,
		"removed storage_url": `
[storage]
auth_url = "https://keystone.example.com/v3"
user = "ubimi"
password = "secret"
project = "images"
storage_url = "radosgw.example.com/swift/v1/AUTH_account"
` + minimalS3 + source,
		"removed swift command": `
swift = "swift"
` + base + source,
		"missing auth_url": minimalS3 + source,
		"v3 needs project": `
[storage]
auth_url = "https://identity.example.com/v3"
user = "u"
password = "p"
` + minimalS3 + source,
		"legacy section": base + `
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

func TestS3RcloneEnv(t *testing.T) {
	cases := []struct {
		name string
		cfg  S3Config
		want []string
	}{
		{
			name: "required options only",
			cfg: S3Config{
				Endpoint:        "https://radosgw.example.com",
				AccessKeyID:     "access",
				SecretAccessKey: "secret",
			},
			want: []string{
				"RCLONE_S3_ENDPOINT=https://radosgw.example.com",
				"RCLONE_S3_ACCESS_KEY_ID=access",
				"RCLONE_S3_SECRET_ACCESS_KEY=secret",
			},
		},
		{
			name: "maps every option",
			cfg: S3Config{
				Provider:          "Ceph",
				Endpoint:          "https://radosgw.example.com",
				AccessKeyID:       "access",
				SecretAccessKey:   "secret",
				UploadCutoff:      "1G",
				ChunkSize:         "64M",
				UploadConcurrency: 4,
			},
			want: []string{
				"RCLONE_S3_PROVIDER=Ceph",
				"RCLONE_S3_ENDPOINT=https://radosgw.example.com",
				"RCLONE_S3_ACCESS_KEY_ID=access",
				"RCLONE_S3_SECRET_ACCESS_KEY=secret",
				"RCLONE_S3_UPLOAD_CUTOFF=1G",
				"RCLONE_S3_CHUNK_SIZE=64M",
				"RCLONE_S3_UPLOAD_CONCURRENCY=4",
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.cfg.RcloneEnv(); !slices.Equal(got, tc.want) {
				t.Errorf("RcloneEnv() = %v; want %v", got, tc.want)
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
