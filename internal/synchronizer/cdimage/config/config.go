// Package config loads and validates the cdimage-sync configuration file.
//
// cdimage-sync is configured independently from ubimi: it reads its own file,
// with its own [storage] and [s3] credentials and [[sources]] tables, so the
// two binaries never require each other's configuration.
package config

import (
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/BurntSushi/toml"

	"github.com/ubuntu/ubimi/internal/storage"
)

// Config is the top-level cdimage-sync configuration.
type Config struct {
	Storage     StorageConfig  `toml:"storage"`
	S3          S3Config       `toml:"s3"`
	Sources     []SourceConfig `toml:"sources"`
	WorkDir     string         `toml:"work_dir"`
	Concurrency int            `toml:"concurrency"`
	DryRun      bool           `toml:"dry_run"`
	Verify      *bool          `toml:"verify"`
	Bsdtar      string         `toml:"bsdtar"`
	Rclone      string         `toml:"rclone"`
	Rsync       string         `toml:"rsync"`
	Include     []string       `toml:"include"`
	Exclude     []string       `toml:"exclude"`
	RcloneArgs  []string       `toml:"rclone_args"`
}

// SourceConfig is one upstream tree the importer mirrors. Name identifies the
// source in logs, staging paths and the -source flag; Layout selects the source
// path grammar. HTTPURL is the base the source-relative listing paths are
// appended to.
type SourceConfig struct {
	Name     string   `toml:"name"`
	Layout   string   `toml:"layout"`
	RsyncURL string   `toml:"rsync_url"`
	HTTPURL  string   `toml:"http_url"`
	Include  []string `toml:"include"`
	Exclude  []string `toml:"exclude"`
}

// sourceLayouts lists the source grammars cmd/cdimage-sync understands. It is
// deliberately narrower than the vfs layouts: the canonical images layout has
// no upstream tree to mirror.
var sourceLayouts = []string{"cdimage", "releases", "old-releases"}

// sourceNameRE constrains source names so they are safe as a single path
// segment in logs, staging paths and the -source flag.
var sourceNameRE = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

// VerifyEnabled reports whether post-upload verification is on. Verification
// defaults to true and can be disabled explicitly with verify = false.
func (c Config) VerifyEnabled() bool {
	return c.Verify == nil || *c.Verify
}

// StorageConfig describes how the read-only verification index reaches the
// object store. It is independent from ubimi's storage configuration and
// carries no listing concerns such as public_url. Uploads use the separate S3
// API because rclone speaks S3 rather than Swift.
type StorageConfig struct {
	// AuthVersion selects the identity (Keystone) API version: 1, 2 or 3.
	// Zero (the default) lets the client infer it from AuthURL.
	AuthVersion   int    `toml:"auth_version"`
	AuthURL       string `toml:"auth_url"`
	User          string `toml:"user"`
	Password      string `toml:"password"`
	UserDomain    string `toml:"user_domain"`
	Project       string `toml:"project"`
	ProjectDomain string `toml:"project_domain"`
	Region        string `toml:"region"`
}

// Options returns the storage options the verification index is built from.
func (s StorageConfig) Options() storage.Options {
	return storage.Options{
		AuthVersion:   s.AuthVersion,
		AuthURL:       s.AuthURL,
		User:          s.User,
		Password:      s.Password,
		UserDomain:    s.UserDomain,
		Project:       s.Project,
		ProjectDomain: s.ProjectDomain,
		Region:        s.Region,
	}
}

// S3Config carries the credentials and multipart tuning rclone uses to upload
// objects. RadosGW exposes both APIs, so the read-only index stays on Swift
// while uploads go through S3.
type S3Config struct {
	// Provider selects rclone's S3 provider quirks, e.g. "Ceph" for RadosGW or
	// "AWS". It defaults to Ceph.
	Provider string `toml:"provider"`
	// Endpoint is the S3 API endpoint, for example
	// https://radosgw.example.com:443/. A trailing slash is accepted.
	Endpoint string `toml:"endpoint"`
	// AccessKeyID and SecretAccessKey are the S3 credentials, not the
	// Keystone/Swift ones.
	AccessKeyID     string `toml:"access_key_id"`
	SecretAccessKey string `toml:"secret_access_key"`
	// UploadCutoff is the size above which rclone switches to an S3 multipart
	// upload; ChunkSize is the size of each part and UploadConcurrency is how
	// many parts are transferred at once. rclone size suffixes (K, M, G, ...)
	// are accepted. These replace the Swift SLO segment options.
	UploadCutoff      string `toml:"upload_cutoff"`
	ChunkSize         string `toml:"chunk_size"`
	UploadConcurrency int    `toml:"upload_concurrency"`
}

// RcloneEnv returns the RCLONE_S3_* environment variables rclone reads for the
// on-the-fly :s3: backend. Optional values are omitted so rclone can apply its
// own defaults, and the secret never appears on the command line.
func (s S3Config) RcloneEnv() []string {
	var env []string
	add := func(name, value string) {
		if value != "" {
			env = append(env, name+"="+value)
		}
	}
	add("RCLONE_S3_PROVIDER", s.Provider)
	add("RCLONE_S3_ENDPOINT", s.Endpoint)
	add("RCLONE_S3_ACCESS_KEY_ID", s.AccessKeyID)
	add("RCLONE_S3_SECRET_ACCESS_KEY", s.SecretAccessKey)
	add("RCLONE_S3_UPLOAD_CUTOFF", s.UploadCutoff)
	add("RCLONE_S3_CHUNK_SIZE", s.ChunkSize)
	if s.UploadConcurrency > 0 {
		add("RCLONE_S3_UPLOAD_CONCURRENCY", strconv.Itoa(s.UploadConcurrency))
	}
	return env
}

// effectiveAuthVersion returns the identity API version in use: an explicit
// AuthVersion wins, otherwise it is inferred from AuthURL the same way the
// swift client does. Zero means it could not be determined.
func (s StorageConfig) effectiveAuthVersion() int {
	if s.AuthVersion != 0 {
		return s.AuthVersion
	}
	switch {
	case strings.Contains(s.AuthURL, "v3"):
		return 3
	case strings.Contains(s.AuthURL, "v2"):
		return 2
	case strings.Contains(s.AuthURL, "v1"):
		return 1
	default:
		return 0
	}
}

// Load reads, defaults and validates the configuration at path. Unknown keys
// are rejected so that a stale or misspelled key is a load error rather than
// being silently ignored.
func Load(path string) (*Config, error) {
	var c Config
	md, err := toml.DecodeFile(path, &c)
	if err != nil {
		return nil, fmt.Errorf("decode %s: %w", path, err)
	}
	if undecoded := md.Undecoded(); len(undecoded) > 0 {
		keys := make([]string, 0, len(undecoded))
		for _, k := range undecoded {
			keys = append(keys, k.String())
		}
		return nil, fmt.Errorf("invalid config %s: unknown key(s): %s", path, strings.Join(keys, ", "))
	}
	c.applyDefaults()
	if err := c.validate(); err != nil {
		return nil, fmt.Errorf("invalid config %s: %w", path, err)
	}
	return &c, nil
}

func (c *Config) applyDefaults() {
	for i := range c.Sources {
		src := &c.Sources[i]
		src.HTTPURL = strings.TrimRight(src.HTTPURL, "/")
	}
	if c.WorkDir == "" {
		c.WorkDir = "/var/tmp/cdimage-sync"
	}
	if c.Concurrency == 0 {
		c.Concurrency = 4
	}
	if c.Bsdtar == "" {
		c.Bsdtar = "bsdtar"
	}
	if c.Rclone == "" {
		c.Rclone = "rclone"
	}
	if c.Rsync == "" {
		c.Rsync = "rsync"
	}
	if c.S3.Provider == "" {
		c.S3.Provider = "Ceph"
	}
	if c.S3.UploadCutoff == "" {
		c.S3.UploadCutoff = "1G"
	}
	if c.S3.ChunkSize == "" {
		c.S3.ChunkSize = "64M"
	}
	if c.S3.UploadConcurrency == 0 {
		c.S3.UploadConcurrency = 4
	}
}

func (c *Config) validate() error {
	s := c.Storage
	switch {
	case s.AuthURL == "":
		return fmt.Errorf("storage.auth_url is required")
	case s.User == "":
		return fmt.Errorf("storage.user is required")
	case s.Password == "":
		return fmt.Errorf("storage.password is required")
	case s.AuthVersion < 0 || s.AuthVersion > 3:
		return fmt.Errorf("storage.auth_version %d is invalid, want 1, 2 or 3 (or unset to infer it from auth_url)", s.AuthVersion)
	}
	// v2 and v3 authenticate against a project (tenant); v1 does not.
	if v := s.effectiveAuthVersion(); (v == 2 || v == 3) && s.Project == "" {
		return fmt.Errorf("storage.project is required for auth version %d", v)
	}
	s3 := c.S3
	switch {
	case s3.Endpoint == "":
		return fmt.Errorf("s3.endpoint is required")
	case s3.AccessKeyID == "":
		return fmt.Errorf("s3.access_key_id is required")
	case s3.SecretAccessKey == "":
		return fmt.Errorf("s3.secret_access_key is required")
	case s3.UploadConcurrency < 0:
		return fmt.Errorf("s3.upload_concurrency %d is invalid, want at least 1", s3.UploadConcurrency)
	}
	if u, err := url.Parse(s3.Endpoint); err != nil || !u.IsAbs() {
		return fmt.Errorf("s3.endpoint %q must be an absolute URL", s3.Endpoint)
	}
	if len(c.Sources) == 0 {
		return fmt.Errorf("sources is required")
	}
	if c.Concurrency < 1 {
		return fmt.Errorf("concurrency %d is invalid, want at least 1", c.Concurrency)
	}
	if c.WorkDir == "" {
		return fmt.Errorf("work_dir is required")
	}
	names := make(map[string]bool, len(c.Sources))
	for i, src := range c.Sources {
		prefix := fmt.Sprintf("sources[%d]", i)
		switch {
		case src.Name == "":
			return fmt.Errorf("%s.name is required", prefix)
		case src.Name == "." || src.Name == "..":
			return fmt.Errorf("%s.name %q is not a safe directory name", prefix, src.Name)
		case !sourceNameRE.MatchString(src.Name):
			return fmt.Errorf("%s.name %q must match %s", prefix, src.Name, sourceNameRE)
		case names[src.Name]:
			return fmt.Errorf("%s.name %q is not unique", prefix, src.Name)
		}
		names[src.Name] = true
		if !slices.Contains(sourceLayouts, src.Layout) {
			return fmt.Errorf("%s.layout %q is unknown, want one of %s", prefix, src.Layout, strings.Join(sourceLayouts, ", "))
		}
		if src.RsyncURL == "" {
			return fmt.Errorf("%s.rsync_url is required", prefix)
		}
		if u, err := url.Parse(src.HTTPURL); err != nil || !u.IsAbs() {
			return fmt.Errorf("%s.http_url %q must be an absolute URL", prefix, src.HTTPURL)
		}
	}
	return nil
}
