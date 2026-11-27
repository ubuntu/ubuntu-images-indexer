// Package config loads and validates the ubimi configuration file.
package config

import (
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/BurntSushi/toml"

	"github.com/ubuntu/ubimi/internal/storage"
	"github.com/ubuntu/ubimi/internal/vfs"
)

// Config is the top-level ubimi configuration.
type Config struct {
	Listen      string            `toml:"listen"`
	Storage     StorageConfig     `toml:"storage"`
	Index       IndexConfig       `toml:"index"`
	Rsync       RsyncConfig       `toml:"rsync"`
	CDImageSync CDImageSyncConfig `toml:"cdimage_sync"`
	// Layouts maps a request hostname to the tree layout the HTTP listener
	// exposes for it (cdimage, releases or images). Hosts not listed fall back
	// to the images layout, whose first path segment selects the container.
	Layouts map[string]string `toml:"layouts"`
}

// CDImageSyncConfig controls the one-shot cmd/cdimage-sync importer. It reuses
// the [storage] credentials and mirrors every configured source into the same
// canonical tree.
type CDImageSyncConfig struct {
	Sources     []SourceConfig `toml:"sources"`
	WorkDir     string         `toml:"work_dir"`
	Concurrency int            `toml:"concurrency"`
	DryRun      bool           `toml:"dry_run"`
	Verify      *bool          `toml:"verify"`
	Bsdtar      string         `toml:"bsdtar"`
	Swift       string         `toml:"swift"`
	Rsync       string         `toml:"rsync"`
	Include     []string       `toml:"include"`
	Exclude     []string       `toml:"exclude"`
	SwiftArgs   []string       `toml:"swift_args"`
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
func (c CDImageSyncConfig) VerifyEnabled() bool {
	return c.Verify == nil || *c.Verify
}

// RsyncConfig enables an additional rsync daemon listener. Modules named after
// a known layout (see vfs.Layouts) expose the canonical images tree through
// that layout. Other module names expose the containers directly.
type RsyncConfig struct {
	Listen  string   `toml:"listen"`  // empty disables the listener
	Modules []string `toml:"modules"` // defaults to the known layouts
}

// ModuleNames returns the configured modules in order, or the known layouts
// when none are configured.
func (c RsyncConfig) ModuleNames() []string {
	names := slices.Clone(c.Modules)
	if len(names) == 0 {
		for _, l := range vfs.Layouts() {
			names = append(names, string(l))
		}
	}
	return names
}

// StorageConfig describes how to reach the Swift/RadosGW object store.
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
	// StorageURL optionally pins the object-store endpoint used by the swift
	// CLI. When empty the swift client discovers it from the service catalog.
	StorageURL string `toml:"storage_url"`
	// PublicURL is the externally reachable base used to build listing links
	// and redirects. It is required and never taken from the Keystone catalog.
	PublicURL string `toml:"public_url"`
}

// Options returns the storage options the configured backend is built from.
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
		PublicURL:     s.PublicURL,
	}
}

// SwiftEnv returns the OS_* environment variables the swift CLI reads for
// authentication. Optional values are omitted so the client can apply its own
// defaults; in particular, OS_STORAGE_URL is only set when the endpoint is
// pinned in the configuration.
func (s StorageConfig) SwiftEnv() []string {
	env := []string{
		"OS_AUTH_URL=" + s.AuthURL,
		"OS_USERNAME=" + s.User,
		"OS_PASSWORD=" + s.Password,
	}
	for _, opt := range []struct{ name, value string }{
		{"OS_USER_DOMAIN_NAME", s.UserDomain},
		{"OS_PROJECT_NAME", s.Project},
		{"OS_PROJECT_DOMAIN_NAME", s.ProjectDomain},
		{"OS_REGION_NAME", s.Region},
		{"OS_STORAGE_URL", s.StorageURL},
	} {
		if opt.value != "" {
			env = append(env, opt.name+"="+opt.value)
		}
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

// IndexConfig controls the background crawl of the object store.
type IndexConfig struct {
	RefreshInterval Duration `toml:"refresh_interval"`
}

// Duration is a time.Duration that unmarshals from a TOML string such as "5m".
type Duration time.Duration

// UnmarshalText implements encoding.TextUnmarshaler.
func (d *Duration) UnmarshalText(text []byte) error {
	v, err := time.ParseDuration(string(text))
	if err != nil {
		return err
	}
	*d = Duration(v)
	return nil
}

// Load reads, defaults and validates the configuration at path. Unknown keys
// are rejected so that a stale or misspelled section (a leftover [[route]]
// table, say) is a load error rather than being silently ignored.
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
	if err := c.validate(md.IsDefined("cdimage_sync")); err != nil {
		return nil, fmt.Errorf("invalid config %s: %w", path, err)
	}
	return &c, nil
}

func (c *Config) applyDefaults() {
	if c.Listen == "" {
		c.Listen = ":8080"
	}
	if c.Index.RefreshInterval == 0 {
		c.Index.RefreshInterval = Duration(5 * time.Minute)
	}
	c.Storage.PublicURL = strings.TrimRight(c.Storage.PublicURL, "/")

	for i := range c.CDImageSync.Sources {
		src := &c.CDImageSync.Sources[i]
		src.HTTPURL = strings.TrimRight(src.HTTPURL, "/")
	}
	if c.CDImageSync.WorkDir == "" {
		c.CDImageSync.WorkDir = "/var/tmp/cdimage-sync"
	}
	if c.CDImageSync.Concurrency == 0 {
		c.CDImageSync.Concurrency = 4
	}
	if c.CDImageSync.Bsdtar == "" {
		c.CDImageSync.Bsdtar = "bsdtar"
	}
	if c.CDImageSync.Swift == "" {
		c.CDImageSync.Swift = "swift"
	}
	if c.CDImageSync.Rsync == "" {
		c.CDImageSync.Rsync = "rsync"
	}
}

func (c *Config) validate(syncConfigured bool) error {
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
	case s.PublicURL == "":
		return fmt.Errorf("storage.public_url is required")
	}
	// v2 and v3 authenticate against a project (tenant); v1 does not.
	if v := s.effectiveAuthVersion(); (v == 2 || v == 3) && s.Project == "" {
		return fmt.Errorf("storage.project is required for auth version %d", v)
	}
	if u, err := url.Parse(s.PublicURL); err != nil || !u.IsAbs() {
		return fmt.Errorf("storage.public_url %q must be an absolute URL", s.PublicURL)
	}
	if s.StorageURL != "" {
		if u, err := url.Parse(s.StorageURL); err != nil || !u.IsAbs() {
			return fmt.Errorf("storage.storage_url %q must be an absolute URL", s.StorageURL)
		}
	}
	for host, layout := range c.Layouts {
		// The layout names are the vfs layouts, shared with the rsync modules.
		if _, ok := vfs.ParseLayout(layout); !ok {
			return fmt.Errorf("layouts: host %q maps to unknown layout %q", host, layout)
		}
	}
	sync := c.CDImageSync
	if syncConfigured && len(sync.Sources) == 0 {
		return fmt.Errorf("cdimage_sync.sources is required")
	}
	if !syncConfigured {
		return nil
	}
	if sync.Concurrency < 1 {
		return fmt.Errorf("cdimage_sync.concurrency %d is invalid, want at least 1", sync.Concurrency)
	}
	if sync.WorkDir == "" {
		return fmt.Errorf("cdimage_sync.work_dir is required")
	}
	names := make(map[string]bool, len(sync.Sources))
	for i, src := range sync.Sources {
		prefix := fmt.Sprintf("cdimage_sync.sources[%d]", i)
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
