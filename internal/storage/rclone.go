package storage

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// CommandRunner executes the rclone commands the storage backend needs. It is
// an interface so the backend can be tested without a real rclone binary or
// object store.
type CommandRunner interface {
	// Output returns the command's standard output and includes stderr in the
	// error when the command fails.
	Output(ctx context.Context, name string, env []string, args ...string) ([]byte, error)
	// Open starts the command and returns its standard output as a stream.
	Open(ctx context.Context, name string, env []string, args ...string) (io.ReadCloser, error)
}

// ExecRunner runs rclone from PATH.
type ExecRunner struct{}

// Output implements CommandRunner.
func (ExecRunner) Output(ctx context.Context, name string, env []string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = append(os.Environ(), env...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err == nil {
		return out, nil
	}
	commandErr := &commandError{
		name:   name,
		args:   args,
		err:    err,
		stderr: strings.TrimSpace(stderr.String()),
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		commandErr.code = exitErr.ExitCode()
	}
	return out, commandErr
}

// Open implements CommandRunner.
func (ExecRunner) Open(ctx context.Context, name string, env []string, args ...string) (io.ReadCloser, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = append(os.Environ(), env...)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("%s %s: %w", name, strings.Join(args, " "), err)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("%s %s: %w", name, strings.Join(args, " "), err)
	}
	return &commandReader{
		stdout: stdout,
		cmd:    cmd,
		stderr: &stderr,
		label:  name + " " + strings.Join(args, " "),
	}, nil
}

// commandError preserves rclone's exit code and stderr so callers can tell a
// missing object from a transport or authentication failure.
type commandError struct {
	name   string
	args   []string
	err    error
	stderr string
	code   int
}

func (e *commandError) Error() string {
	msg := fmt.Sprintf("%s %s: %v", e.name, strings.Join(e.args, " "), e.err)
	if e.stderr != "" {
		msg += ": " + e.stderr
	}
	return msg
}

func (e *commandError) Unwrap() error { return e.err }

// commandReader streams a command's stdout and reports a non-zero exit status
// at EOF.
type commandReader struct {
	stdout  io.ReadCloser
	cmd     *exec.Cmd
	stderr  *bytes.Buffer
	label   string
	once    sync.Once
	waitErr error
}

func (r *commandReader) Read(p []byte) (int, error) {
	n, err := r.stdout.Read(p)
	if err == io.EOF {
		if waitErr := r.wait(); waitErr != nil {
			if n > 0 {
				return n, nil
			}
			return 0, waitErr
		}
	}
	return n, err
}

func (r *commandReader) Close() error {
	_ = r.stdout.Close()
	if r.cmd.Process != nil {
		_ = r.cmd.Process.Kill()
	}
	_ = r.wait()
	return nil
}

func (r *commandReader) wait() error {
	r.once.Do(func() {
		if err := r.cmd.Wait(); err != nil {
			msg := fmt.Sprintf("%s: %v", r.label, err)
			if stderr := strings.TrimSpace(r.stderr.String()); stderr != "" {
				msg += ": " + stderr
			}
			r.waitErr = errors.New(msg)
		}
	})
	return r.waitErr
}

// Rclone is a Storage backed by an S3-compatible object store through rclone.
type Rclone struct {
	bin       string
	env       []string
	remote    string
	publicURL string
	Runner    CommandRunner
}

// New returns an rclone-backed storage for the given options.
func New(opts Options) *Rclone {
	bin := opts.Rclone
	if bin == "" {
		bin = "rclone"
	}
	remote := opts.Remote
	if remote == "" {
		remote = ":s3:"
	}
	return &Rclone{
		bin:       bin,
		env:       append([]string(nil), opts.Env...),
		remote:    remote,
		publicURL: strings.TrimRight(opts.PublicURL, "/"),
		Runner:    ExecRunner{},
	}
}

// lsjsonEntry is the subset of rclone's lsjson output the index uses.
type lsjsonEntry struct {
	Path     string    `json:"Path"`
	Name     string    `json:"Name"`
	Size     int64     `json:"Size"`
	MimeType string    `json:"MimeType"`
	ModTime  time.Time `json:"ModTime"`
	IsDir    bool      `json:"IsDir"`
}

// Containers implements Storage. Buckets are the directories at the remote
// root, so a non-recursive directory listing is enough.
func (s *Rclone) Containers(ctx context.Context) ([]string, error) {
	out, err := s.output(ctx, "lsf", s.remote, "--dirs-only", "--format", "p")
	if err != nil {
		return nil, fmt.Errorf("list containers: %w", err)
	}
	var names []string
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimRight(line, "\r")
		if line == "" {
			continue
		}
		names = append(names, strings.TrimSuffix(line, "/"))
	}
	return names, nil
}

// List implements Storage. It decodes one recursive JSON listing per
// container.
func (s *Rclone) List(ctx context.Context, container string, fn func(Object) error) error {
	out, err := s.output(ctx, "lsjson", s.remotePath(container), "--recursive", "--files-only")
	if err != nil {
		return fmt.Errorf("list %s: %w", container, err)
	}
	out = bytes.TrimSpace(out)
	if len(out) == 0 {
		return nil
	}
	var entries []lsjsonEntry
	if err := json.Unmarshal(out, &entries); err != nil {
		return fmt.Errorf("list %s: decode rclone lsjson: %w", container, err)
	}
	for _, entry := range entries {
		if entry.IsDir {
			continue
		}
		name := entry.Path
		if name == "" {
			name = entry.Name
		}
		if err := fn(toObject(name, entry)); err != nil {
			return err
		}
	}
	return nil
}

// Stat implements Storage. A missing object is reported as (zero, false, nil).
func (s *Rclone) Stat(ctx context.Context, container, object string) (Object, bool, error) {
	out, err := s.output(ctx, "lsjson", s.remotePath(container, object), "--stat")
	if err != nil {
		if isNotFound(err) {
			return Object{}, false, nil
		}
		return Object{}, false, fmt.Errorf("stat %s/%s: %w", container, object, err)
	}
	var entry lsjsonEntry
	if err := json.Unmarshal(bytes.TrimSpace(out), &entry); err != nil {
		return Object{}, false, fmt.Errorf("stat %s/%s: decode rclone lsjson: %w", container, object, err)
	}
	if entry.IsDir {
		return Object{}, false, nil
	}
	return toObject(object, entry), true, nil
}

// URL implements Storage. It builds a public URL, escaping each path segment.
func (s *Rclone) URL(container, object string) string {
	return s.publicURL + "/" + escapePath(strings.Trim(container, "/")+"/"+strings.TrimLeft(object, "/"))
}

// Open implements Storage. rclone cat shares the same remote path grammar as
// the listing commands and supports byte offsets.
func (s *Rclone) Open(ctx context.Context, container, object string, offset int64) (io.ReadCloser, error) {
	args := []string{"cat", s.remotePath(container, object)}
	if offset > 0 {
		args = append(args, "--offset", strconv.FormatInt(offset, 10))
	}
	rc, err := s.runner().Open(ctx, s.bin, s.env, args...)
	if err != nil {
		return nil, fmt.Errorf("open %s/%s: %w", container, object, err)
	}
	return rc, nil
}

func (s *Rclone) output(ctx context.Context, args ...string) ([]byte, error) {
	return s.runner().Output(ctx, s.bin, s.env, args...)
}

func (s *Rclone) runner() CommandRunner {
	if s.Runner != nil {
		return s.Runner
	}
	return ExecRunner{}
}

// remotePath joins a container and optional object onto the configured remote.
// An S3 remote ends in ':' and takes slash-separated paths; a local test remote
// takes filesystem paths.
func (s *Rclone) remotePath(parts ...string) string {
	p := path.Join(parts...)
	if strings.HasSuffix(s.remote, ":") {
		return s.remote + p
	}
	return filepath.Join(s.remote, filepath.FromSlash(p))
}

// isNotFound reports whether rclone failed because the path does not exist.
// rclone uses exit codes 3 (directory) and 4 (file) for this.
func isNotFound(err error) bool {
	var commandErr *commandError
	if !errors.As(err, &commandErr) {
		return false
	}
	return commandErr.code == 3 || commandErr.code == 4 ||
		strings.Contains(strings.ToLower(commandErr.stderr), "not found")
}

func toObject(name string, entry lsjsonEntry) Object {
	return Object{
		Name:         name,
		Size:         entry.Size,
		ContentType:  entry.MimeType,
		LastModified: entry.ModTime,
	}
}

// escapePath escapes each slash-separated segment of p, preserving separators.
func escapePath(p string) string {
	segs := strings.Split(p, "/")
	for i := range segs {
		segs[i] = url.PathEscape(segs[i])
	}
	return strings.Join(segs, "/")
}
