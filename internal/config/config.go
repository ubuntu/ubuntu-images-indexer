// Package config loads and validates the ubimi configuration file.
package config

import (
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/BurntSushi/toml"

	"github.com/ubuntu/ubimi/internal/storage"
	"github.com/ubuntu/ubimi/internal/vfs"
)

// Config is the top-level ubimi configuration. cdimage-sync reads its own
// configuration file (internal/synchronizer/cdimage/config), so this one only
// describes what the indexer and its listeners need.
type Config struct {
	Listen  string        `toml:"listen"`
	Storage StorageConfig `toml:"storage"`
	Index   IndexConfig   `toml:"index"`
	Rsync   RsyncConfig   `toml:"rsync"`
	// Layouts maps a request hostname to the tree layout the HTTP listener
	// exposes for it (cdimage, releases or images). Hosts not listed fall back
	// to the images layout, whose first path segment selects the container.
	Layouts map[string]string `toml:"layouts"`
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

// StorageConfig describes the S3-compatible object store rclone reaches.
type StorageConfig struct {
	// Provider selects rclone's S3 provider quirks, e.g. "Ceph" for RadosGW,
	// "Rclone" for rclone serve s3, or "AWS". It defaults to Ceph.
	Provider string `toml:"provider"`
	// Endpoint is the S3 API endpoint, for example
	// https://radosgw.example.com:443/. A trailing slash is accepted.
	Endpoint string `toml:"endpoint"`
	// AccessKeyID and SecretAccessKey are the S3 credentials.
	AccessKeyID     string `toml:"access_key_id"`
	SecretAccessKey string `toml:"secret_access_key"`
	// PublicURL is the externally reachable base used to build listing links
	// and redirects. It is required and never taken from rclone.
	PublicURL string `toml:"public_url"`
}

// Options returns the storage options the configured backend is built from.
func (s StorageConfig) Options() storage.Options {
	return storage.Options{
		Env: storage.S3Options{
			Provider:        s.Provider,
			Endpoint:        s.Endpoint,
			AccessKeyID:     s.AccessKeyID,
			SecretAccessKey: s.SecretAccessKey,
		}.Env(),
		PublicURL: s.PublicURL,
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
	if err := c.validate(); err != nil {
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
	if c.Storage.Provider == "" {
		c.Storage.Provider = "Ceph"
	}
	c.Storage.PublicURL = strings.TrimRight(c.Storage.PublicURL, "/")
}

func (c *Config) validate() error {
	s := c.Storage
	switch {
	case s.Endpoint == "":
		return fmt.Errorf("storage.endpoint is required")
	case s.AccessKeyID == "":
		return fmt.Errorf("storage.access_key_id is required")
	case s.SecretAccessKey == "":
		return fmt.Errorf("storage.secret_access_key is required")
	case s.PublicURL == "":
		return fmt.Errorf("storage.public_url is required")
	}
	if u, err := url.Parse(s.Endpoint); err != nil || !u.IsAbs() {
		return fmt.Errorf("storage.endpoint %q must be an absolute URL", s.Endpoint)
	}
	if u, err := url.Parse(s.PublicURL); err != nil || !u.IsAbs() {
		return fmt.Errorf("storage.public_url %q must be an absolute URL", s.PublicURL)
	}
	for host, layout := range c.Layouts {
		// The layout names are the vfs layouts, shared with the rsync modules.
		if _, ok := vfs.ParseLayout(layout); !ok {
			return fmt.Errorf("layouts: host %q maps to unknown layout %q", host, layout)
		}
	}
	return nil
}
