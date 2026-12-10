package storage

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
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

// External command execution limits, mirroring the cdimage synchronizer. Every
// rclone invocation is bounded by a timeout and retried with exponential
// backoff so a transient network or service failure does not abort a crawl or
// stream.
const (
	commandAttempts    = 10
	commandBackoffBase = time.Second
	commandBackoffMax  = time.Minute

	// lsf enumerates the buckets in the account.
	containersTimeout = 10 * time.Minute
	// lsjson crawls one large bucket.
	listTimeout = 30 * time.Minute
	// lsjson --stat looks up a single object for the add-only gate.
	statTimeout = 2 * time.Minute
	// cat streams one object; a timeout retries from the current offset.
	openTimeout = 30 * time.Minute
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
	slog.Info("running rclone", "command", name+" "+strings.Join(args, " "))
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
	slog.Info("running rclone", "command", name+" "+strings.Join(args, " "))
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

	// Attempts caps how many times a command is tried. Zero uses the default.
	Attempts int
	// BackoffBase is the wait before the first retry; it doubles after each
	// failure. Zero uses the default.
	BackoffBase time.Duration
	// BackoffMax caps the wait between attempts. Zero uses the default.
	BackoffMax time.Duration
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

func (s *Rclone) attempts() int {
	if s.Attempts > 0 {
		return s.Attempts
	}
	return commandAttempts
}

func (s *Rclone) backoffBase() time.Duration {
	if s.BackoffBase > 0 {
		return s.BackoffBase
	}
	return commandBackoffBase
}

func (s *Rclone) backoffMax() time.Duration {
	if s.BackoffMax > 0 {
		return s.BackoffMax
	}
	return commandBackoffMax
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
	out, err := s.output(ctx, containersTimeout, "lsf", s.remote, "--dirs-only", "--format", "p")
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
//
// The S3 backend only carries the object size and server modification time in
// its ListObjects response; the MIME type and any rclone-specific mtime live in
// object metadata and need a HEAD request per object. Asking lsjson for either
// of them therefore turns one listing into one HEAD per object, which is far
// slower than Swift's container listing. The index does not use the MIME type,
// and the previous Swift backend reported the server modification time, so
// skip both extra lookups: --no-mimetype avoids the HEAD and
// --use-server-modtime keeps the listing's LastModified instead of fetching
// metadata.
func (s *Rclone) List(ctx context.Context, container string, fn func(Object) error) error {
	out, err := s.output(ctx, listTimeout, "lsjson", s.remotePath(container), "--recursive", "--files-only", "--no-mimetype", "--use-server-modtime")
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
	out, err := s.output(ctx, statTimeout, "lsjson", s.remotePath(container, object), "--stat")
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
// the listing commands and supports byte offsets. Each attempt is bounded by a
// timeout; a failed stream is retried from the byte offset reached so far.
func (s *Rclone) Open(ctx context.Context, container, object string, offset int64) (io.ReadCloser, error) {
	r := &retryingReader{
		ctx:       ctx,
		s:         s,
		container: container,
		object:    object,
		offset:    offset,
		backoff:   s.backoffBase(),
	}
	if err := r.open(); err != nil {
		return nil, fmt.Errorf("open %s/%s: %w", container, object, err)
	}
	return r, nil
}

func (s *Rclone) output(ctx context.Context, timeout time.Duration, args ...string) ([]byte, error) {
	label := s.bin + " " + strings.Join(args, " ")
	return runWithRetry(ctx, timeout, s.attempts(), s.backoffBase(), s.backoffMax(), label, func(ctx context.Context) ([]byte, error) {
		return s.runner().Output(ctx, s.bin, s.env, args...)
	})
}

// retryingReader streams one rclone cat invocation at a time and resumes from
// the current offset when an attempt fails or times out.
type retryingReader struct {
	ctx       context.Context
	s         *Rclone
	container string
	object    string
	offset    int64

	rc       io.ReadCloser
	cancel   context.CancelFunc
	done     bool
	failures int
	backoff  time.Duration
}

func (r *retryingReader) open() error {
	for {
		attemptCtx, cancel := context.WithTimeout(r.ctx, openTimeout)
		args := r.args()
		rc, err := r.s.runner().Open(attemptCtx, r.s.bin, r.s.env, args...)
		if err == nil {
			r.rc = rc
			r.cancel = cancel
			return nil
		}
		cancel()
		if !r.retry(err, r.s.bin+" "+strings.Join(args, " ")) {
			return err
		}
	}
}

func (r *retryingReader) Read(p []byte) (int, error) {
	for {
		if r.done {
			return 0, io.EOF
		}
		if r.rc == nil {
			if err := r.open(); err != nil {
				return 0, err
			}
		}
		n, err := r.rc.Read(p)
		if n > 0 {
			r.offset += int64(n)
			r.failures = 0
			r.backoff = r.s.backoffBase()
			if err != nil {
				r.closeCurrent()
				if err == io.EOF {
					r.done = true
				}
			}
			return n, nil
		}
		if err == nil {
			return 0, nil
		}
		r.closeCurrent()
		if err == io.EOF {
			return 0, io.EOF
		}
		if !r.retry(err, r.s.bin+" "+strings.Join(r.args(), " ")) {
			return 0, err
		}
	}
}

func (r *retryingReader) Close() error {
	r.done = true
	r.closeCurrent()
	return nil
}

func (r *retryingReader) args() []string {
	args := []string{"cat", r.s.remotePath(r.container, r.object)}
	if r.offset > 0 {
		args = append(args, "--offset", strconv.FormatInt(r.offset, 10))
	}
	return args
}

func (r *retryingReader) closeCurrent() {
	if r.rc != nil {
		_ = r.rc.Close()
		r.rc = nil
	}
	if r.cancel != nil {
		r.cancel()
		r.cancel = nil
	}
}

func (r *retryingReader) retry(err error, label string) bool {
	if isNotFound(err) || r.ctx.Err() != nil {
		return false
	}
	if r.failures >= r.s.attempts() {
		return false
	}
	r.failures++
	backoff := r.backoff
	if backoff <= 0 {
		backoff = r.s.backoffBase()
	}
	slog.Warn("rclone command failed; retrying",
		"command", label,
		"attempt", r.failures,
		"attempts", r.s.attempts(),
		"backoff", backoff,
		"err", err,
	)
	select {
	case <-r.ctx.Done():
		return false
	case <-time.After(backoff):
	}
	r.backoff = min(2*r.backoff, r.s.backoffMax())
	return true
}

// runWithRetry runs fn up to attempts times, bounding each attempt with timeout
// and sleeping with exponential backoff between failures. A cancelled parent
// context stops the retry loop immediately. A missing object is final: it is
// the normal add-only gate result, not a transient failure.
func runWithRetry(ctx context.Context, timeout time.Duration, attempts int, backoffBase, backoffMax time.Duration, label string, fn func(context.Context) ([]byte, error)) ([]byte, error) {
	var (
		out []byte
		err error
	)
	backoff := backoffBase
	for attempt := 1; attempt <= attempts; attempt++ {
		attemptCtx, cancel := context.WithTimeout(ctx, timeout)
		out, err = fn(attemptCtx)
		timedOut := attemptCtx.Err() == context.DeadlineExceeded
		cancel()
		if err == nil {
			return out, nil
		}
		if timedOut {
			err = fmt.Errorf("timed out after %s: %w", timeout, err)
		}
		if ctx.Err() != nil || isNotFound(err) {
			return out, err
		}
		if attempt == attempts {
			break
		}
		slog.Warn("rclone command failed; retrying",
			"command", label,
			"attempt", attempt,
			"attempts", attempts,
			"backoff", backoff,
			"err", err,
		)
		select {
		case <-ctx.Done():
			return out, err
		case <-time.After(backoff):
		}
		backoff = min(2*backoff, backoffMax)
	}
	if ctx.Err() != nil {
		return out, err
	}
	return out, fmt.Errorf("after %d attempts: %w", attempts, err)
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
