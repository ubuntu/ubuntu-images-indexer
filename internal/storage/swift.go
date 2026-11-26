package storage

import (
	"context"
	"fmt"
	"io"
	"net/url"
	"strings"

	"github.com/ncw/swift/v2"
)

// Swift is a Storage backed by a Swift-compatible object store (RadosGW).
// Authentication (Keystone v1, v2 or v3), token caching, catalog discovery and
// retrying on an expired token are all handled by the ncw/swift client.
type Swift struct {
	conn      *swift.Connection
	publicURL string
}

// New returns a Swift storage for the given options.
func New(opts Options) *Swift {
	return &Swift{
		conn: &swift.Connection{
			UserName:     opts.User,
			ApiKey:       opts.Password,
			AuthUrl:      opts.AuthURL,
			Domain:       opts.UserDomain,
			Tenant:       opts.Project,
			TenantDomain: opts.ProjectDomain,
			Region:       opts.Region,
			AuthVersion:  opts.AuthVersion,
		},
		publicURL: strings.TrimRight(opts.PublicURL, "/"),
	}
}

// Containers implements Storage. It lists every container in the account except
// _segments container.
func (s *Swift) Containers(ctx context.Context) ([]string, error) {
	unfiltered_names, err := s.conn.ContainerNamesAll(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("list containers: %w", err)
	}

	var names []string
	for _, name := range unfiltered_names {
		if !strings.HasSuffix(name, "_segments") {
			names = append(names, name)
		}
	}

	return names, nil
}

// List implements Storage. It pages through the container listing and calls fn
// for every object encountered.
func (s *Swift) List(ctx context.Context, container string, fn func(Object) error) error {
	var callbackErr error
	err := s.conn.ObjectsWalk(ctx, container, nil, func(ctx context.Context, opts *swift.ObjectsOpts) (any, error) {
		objs, err := s.conn.Objects(ctx, container, opts)
		if err != nil {
			return nil, err
		}
		for _, o := range objs {
			if err := fn(toObject(o)); err != nil {
				callbackErr = err
				return nil, err
			}
		}
		return objs, nil
	})
	if callbackErr != nil {
		return callbackErr
	}
	if err != nil {
		return fmt.Errorf("list %s: %w", container, err)
	}
	return nil
}

// Stat implements Storage. It issues a live HEAD request for the object and
// reports false when Swift says the object does not exist.
func (s *Swift) Stat(ctx context.Context, container, object string) (Object, bool, error) {
	o, _, err := s.conn.Object(ctx, container, object)
	if err != nil {
		if err == swift.ObjectNotFound {
			return Object{}, false, nil
		}
		return Object{}, false, fmt.Errorf("stat %s/%s: %w", container, object, err)
	}
	return toObject(o), true, nil
}

// URL implements Storage. It builds a public URL, escaping each path segment.
func (s *Swift) URL(container, object string) string {
	return s.publicURL + "/" + escapePath(strings.Trim(container, "/")+"/"+strings.TrimLeft(object, "/"))
}

// Open implements Storage. It streams an object's contents from offset.
func (s *Swift) Open(ctx context.Context, container, object string, offset int64) (io.ReadCloser, error) {
	var headers swift.Headers
	if offset > 0 {
		headers = swift.Headers{"Range": fmt.Sprintf("bytes=%d-", offset)}
	}
	file, _, err := s.conn.ObjectOpen(ctx, container, object, false, headers)
	if err != nil {
		return nil, fmt.Errorf("open %s/%s: %w", container, object, err)
	}
	return file, nil
}

// escapePath escapes each slash-separated segment of p, preserving separators.
func escapePath(p string) string {
	segs := strings.Split(p, "/")
	for i := range segs {
		segs[i] = url.PathEscape(segs[i])
	}
	return strings.Join(segs, "/")
}

// toObject converts a swift.Object into the storage.Object the index uses.
func toObject(o swift.Object) Object {
	return Object{
		Name:         o.Name,
		Size:         o.Bytes,
		ContentType:  o.ContentType,
		LastModified: o.LastModified,
		ETag:         o.Hash,
	}
}
