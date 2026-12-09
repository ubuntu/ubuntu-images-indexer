// Package storage abstracts the S3-compatible object store behind a small
// interface. The backend is implemented with rclone so ubimi and cdimage-sync
// share one tool for every storage operation.
package storage

import (
	"context"
	"io"
	"time"
)

// Object is a single stored object as reported by the backend listing.
type Object struct {
	Name         string
	Size         int64
	ContentType  string
	LastModified time.Time
}

// Options describes how to reach the object store through rclone. The
// configuration layer maps its storage section onto it.
type Options struct {
	// Rclone is the rclone binary. Empty means "rclone" from PATH.
	Rclone string
	// Env is appended to rclone's environment, typically the RCLONE_S3_*
	// variables built from the S3 configuration.
	Env []string
	// PublicURL is the externally reachable base used to build listing links
	// and redirects. It is required by ubimi and never taken from rclone.
	PublicURL string
	// Remote is the rclone remote root. Empty means ":s3:". Tests use it to
	// point the backend at a local directory.
	Remote string
}

// S3Options carries the rclone S3 backend configuration shared by ubimi and
// cdimage-sync.
type S3Options struct {
	Provider        string
	Endpoint        string
	AccessKeyID     string
	SecretAccessKey string
}

// Env returns the RCLONE_S3_* environment rclone reads for its S3 backend.
// Optional values are omitted so rclone can apply its own defaults, and the
// secret never appears on the command line.
func (s S3Options) Env() []string {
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
	return env
}

// Storage is the read-only view of an object store that ubimi needs.
type Storage interface {
	// Containers returns the names of every container in the account.
	Containers(ctx context.Context) ([]string, error)
	// List calls fn for every object in container, in lexicographic order.
	List(ctx context.Context, container string, fn func(Object) error) error
	// Stat reports whether container/object exists and, when it does, returns
	// its metadata. It is a live lookup rather than an index read, so the
	// add-only sync can trust it across stale snapshots.
	Stat(ctx context.Context, container, object string) (Object, bool, error)
	// Open streams an object's contents starting at offset.
	Open(ctx context.Context, container, object string, offset int64) (io.ReadCloser, error)
	// URL returns the public URL a client should be sent to for an object.
	URL(container, object string) string
}
