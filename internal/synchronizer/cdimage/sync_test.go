package cdimage

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ubuntu/ubimi/internal/index"
	"github.com/ubuntu/ubimi/internal/storage"
	"github.com/ubuntu/ubimi/internal/vfs"
)

// dirStorage is a read-only Storage over a directory tree, standing in for the
// object store. Object names are paths relative to the container directory.
type dirStorage struct {
	root string
}

func (d dirStorage) Containers(context.Context) ([]string, error) {
	entries, err := os.ReadDir(d.root)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var names []string
	for _, entry := range entries {
		if entry.IsDir() {
			names = append(names, entry.Name())
		}
	}
	return names, nil
}

func (d dirStorage) List(_ context.Context, container string, fn func(storage.Object) error) error {
	root := filepath.Join(d.root, container)
	return filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return err
		}
		if entry.IsDir() {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		return fn(storage.Object{Name: filepath.ToSlash(rel), Size: info.Size(), LastModified: info.ModTime()})
	})
}

func (d dirStorage) Stat(_ context.Context, container, object string) (storage.Object, bool, error) {
	path := filepath.Join(d.root, container, filepath.FromSlash(object))
	info, err := os.Stat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return storage.Object{}, false, nil
		}
		return storage.Object{}, false, err
	}
	if info.IsDir() {
		return storage.Object{}, false, nil
	}
	return storage.Object{Name: object, Size: info.Size(), LastModified: info.ModTime()}, true, nil
}

func (d dirStorage) Open(_ context.Context, container, object string, offset int64) (io.ReadCloser, error) {
	f, err := os.Open(filepath.Join(d.root, container, filepath.FromSlash(object)))
	if err != nil {
		return nil, err
	}
	if offset > 0 {
		if _, err := f.Seek(offset, io.SeekStart); err != nil {
			f.Close()
			return nil, err
		}
	}
	return f, nil
}

func (d dirStorage) URL(container, object string) string {
	return "https://store/" + container + "/" + object
}

// cancelingStorage cancels the run when the add-only gate is first reached, so
// tests can observe how an interrupted upload pass is reported.
type cancelingStorage struct {
	dirStorage
	cancel    context.CancelFunc
	remaining atomic.Int64
}

func (s *cancelingStorage) Stat(ctx context.Context, container, object string) (storage.Object, bool, error) {
	if s.remaining.Add(-1) <= 0 {
		s.cancel()
		return storage.Object{}, false, context.Canceled
	}
	return s.dirStorage.Stat(ctx, container, object)
}

type testSource struct {
	content string
	mtime   time.Time
}

type testEnv struct {
	t           *testing.T
	dir         string
	store       dirStorage
	httpBase    string
	requests    *atomic.Int64
	rcloneLog   string
	workDir     string
	listingPath string
	files       map[string]testSource
}

func newTestEnv(t *testing.T) *testEnv {
	t.Helper()
	useTestEOLDatabase(t)
	dir := t.TempDir()
	env := &testEnv{
		t:           t,
		dir:         dir,
		store:       dirStorage{root: filepath.Join(dir, "store")},
		workDir:     filepath.Join(dir, "work"),
		rcloneLog:   filepath.Join(dir, "rclone.log"),
		listingPath: filepath.Join(dir, "listing"),
		files:       make(map[string]testSource),
	}
	env.requests = new(atomic.Int64)
	env.seedCanonical()
	env.writeScript("rsync", fmt.Sprintf("#!/bin/sh\ncat %q\n", env.listingPath))
	env.writeScript("bsdtar", `#!/bin/sh
case "$3" in
  *ubuntu-24.04.5-desktop-amd64.iso)
    echo 'Ubuntu 24.04.5 "Noble Numbat" Release amd64 (20260423.1)'
    ;;
  *ubuntu-26.04-live-server-amd64.iso)
    echo 'Ubuntu-Server 26.04 "Resolute Raccoon" Release amd64 (20260418)'
    ;;
  *)
    echo "unexpected bsdtar input: $3" >&2
    exit 1
    ;;
esac
`)
	env.writeScript("rclone", fmt.Sprintf(`#!/bin/sh
set -e
echo "$@" >> %q
remote="$3"
path="${remote#:s3:}"
container=$(echo "$path" | cut -d/ -f1)
object=${path#"$container"/}
dst=%q/"$container"/"$object"
mkdir -p "$(dirname "$dst")"
cp "$2" "$dst"
`, env.rcloneLog, env.store.root))

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		env.requests.Add(1)
		source, ok := env.files[strings.TrimPrefix(r.URL.Path, "/")]
		if !ok {
			http.NotFound(w, r)
			return
		}
		io.WriteString(w, source.content)
	}))
	t.Cleanup(srv.Close)
	env.httpBase = srv.URL

	oldPath := os.Getenv("PATH")
	if err := os.Setenv("PATH", filepath.Join(dir, "bin")+":"+oldPath); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Setenv("PATH", oldPath) })
	return env
}

func (e *testEnv) writeScript(name, body string) {
	e.t.Helper()
	path := filepath.Join(e.dir, "bin", name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		e.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
		e.t.Fatal(err)
	}
}

func (e *testEnv) add(path, content string, mtime time.Time) {
	e.files[path] = testSource{content: content, mtime: mtime}
}

func (e *testEnv) seedCanonical() {
	// Seed one object per series so the catalog can resolve version-keyed
	// source directories.
	e.seed("noble", "24.04/ubuntu/ubuntu_desktop_24.04_amd64.iso", "catalog noble")
	e.seed("resolute", "26.04/ubuntu/ubuntu_desktop_26.04_amd64.iso", "catalog resolute")
}

func (e *testEnv) seed(container, object, content string) {
	e.t.Helper()
	path := filepath.Join(e.store.root, container, filepath.FromSlash(object))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		e.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		e.t.Fatal(err)
	}
}

func (e *testEnv) listing() string {
	var b strings.Builder
	for path, source := range e.files {
		fmt.Fprintf(&b, "-rw-r--r-- %10d %s %s\n", len(source.content), source.mtime.UTC().Format("2006/01/02 15:04:05"), path)
	}
	return b.String()
}

func (e *testEnv) config(dryRun bool) Config {
	return Config{
		Sources: []Source{{
			Name:     "cdimage",
			Layout:   layoutCDImage,
			RsyncURL: "rsync://example/cdimage",
			HTTPURL:  e.httpBase,
		}},
		WorkDir:     e.workDir,
		Concurrency: 2,
		DryRun:      dryRun,
		Verify:      true,
		Bsdtar:      "bsdtar",
		Rclone:      "rclone",
		Rsync:       "rsync",
	}
}

func (e *testEnv) sync(ctx context.Context, dryRun bool) (Summary, error) {
	if err := os.WriteFile(e.listingPath, []byte(e.listing()), 0o644); err != nil {
		e.t.Fatal(err)
	}
	idx := index.New()
	syncer := fastSyncer(e.config(dryRun), e.store, idx)
	syncer.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	return syncer.Run(ctx)
}

// serveFiles starts an HTTP server for one source's file map and returns its
// base URL.
func (e *testEnv) serveFiles(files map[string]testSource) string {
	e.t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		e.requests.Add(1)
		source, ok := files[strings.TrimPrefix(r.URL.Path, "/")]
		if !ok {
			http.NotFound(w, r)
			return
		}
		io.WriteString(w, source.content)
	}))
	e.t.Cleanup(srv.Close)
	return srv.URL
}

func listingFor(files map[string]testSource) string {
	var b strings.Builder
	names := make([]string, 0, len(files))
	for path := range files {
		names = append(names, path)
	}
	slices.Sort(names)
	for _, path := range names {
		source := files[path]
		fmt.Fprintf(&b, "-rw-r--r-- %10d %s %s\n", len(source.content), source.mtime.UTC().Format("2006/01/02 15:04:05"), path)
	}
	return b.String()
}

// syncMulti runs the syncer against several sources, each with its own rsync
// listing. The fake rsync script dispatches on the source URL.
func (e *testEnv) syncMulti(ctx context.Context, dryRun bool, sources []Source, listings map[string]string) (Summary, error) {
	e.t.Helper()
	var script strings.Builder
	script.WriteString("#!/bin/sh\nfor last; do :; done\ncase \"$last\" in\n")
	for _, src := range sources {
		path := filepath.Join(e.dir, "listing-"+src.Name)
		if err := os.WriteFile(path, []byte(listings[src.Name]), 0o644); err != nil {
			e.t.Fatal(err)
		}
		fmt.Fprintf(&script, "  %q) cat %q ;;\n", src.RsyncURL, path)
	}
	script.WriteString("  *) echo \"unexpected rsync url: $last\" >&2; exit 1 ;;\nesac\n")
	e.writeScript("rsync", script.String())

	cfg := Config{
		Sources:     sources,
		WorkDir:     e.workDir,
		Concurrency: 2,
		DryRun:      dryRun,
		Verify:      true,
		Bsdtar:      "bsdtar",
		Rclone:      "rclone",
		Rsync:       "rsync",
	}
	syncer := fastSyncer(cfg, e.store, index.New())
	syncer.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	return syncer.Run(ctx)
}

func TestSyncEndToEnd(t *testing.T) {
	env := newTestEnv(t)
	at := time.Date(2026, 4, 23, 10, 0, 0, 0, time.UTC)

	desktop := "desktop image bytes"
	server := "server image bytes"
	netboot := "netboot tarball"
	core := "core image"
	manifest := "manifest bytes"
	listing := "listing bytes"
	env.add("ubuntu/releases/24.04/release/ubuntu-24.04.5-desktop-amd64.iso", desktop, at)
	env.add("ubuntu/releases/24.04/release/ubuntu-24.04.5-desktop-amd64.manifest", manifest, at)
	// The list is published a day after the image. It must still inherit the
	// ISO's serial rather than its own mtime date.
	env.add("ubuntu/releases/24.04/release/ubuntu-24.04.5-desktop-amd64.list", listing, at.Add(24*time.Hour))
	env.add("ubuntu/releases/24.04/release/ubuntu-24.04.5-netboot-arm64+largemem.tar.gz", netboot, at)
	env.add("ubuntu/releases/24.04/release/SHA256SUMS", sumsFor(map[string]string{
		"ubuntu-24.04.5-desktop-amd64.iso":             desktop,
		"ubuntu-24.04.5-desktop-amd64.manifest":        manifest,
		"ubuntu-24.04.5-desktop-amd64.list":            listing,
		"ubuntu-24.04.5-netboot-arm64+largemem.tar.gz": netboot,
	}), at)
	env.add("ubuntu/releases/24.04/release/SHA256SUMS.gpg", "signed sums", at)
	env.add("ubuntu/releases/26.04/release/ubuntu-26.04-live-server-amd64.iso", server, at)
	env.add("ubuntu/releases/26.04/release/SHA256SUMS", sumsFor(map[string]string{
		"ubuntu-26.04-live-server-amd64.iso": server,
	}), at)
	coreAt := time.Date(2026, 10, 15, 10, 0, 0, 0, time.UTC)
	env.add("ubuntu-core/24/stable/20261015.1/ubuntu-core-24-amd64.img.xz", core, coreAt)
	env.add("ubuntu-core/24/stable/20261015.1/SHA256SUMS", sumsFor(map[string]string{
		"ubuntu-core-24-amd64.img.xz": core,
	}), coreAt)

	summary, err := env.sync(context.Background(), false)
	if err != nil {
		t.Fatalf("sync: %v\n%+v", err, summary)
	}
	if summary.Failed != 0 || summary.Uploaded == 0 {
		t.Errorf("summary = %+v; want successful uploads", summary)
	}

	// Expected canonical objects exist in the fake store.
	wantObjects := []struct{ container, object, content string }{
		{"noble", "24.04.5/ubuntu/ubuntu_desktop_24.04.5_amd64.iso", desktop},
		{"noble", "24.04.5/ubuntu/ubuntu_desktop_24.04.5_amd64.iso.manifest", manifest},
		{"noble", "24.04.5/ubuntu/ubuntu_desktop_24.04.5_amd64.iso.list", listing},
		{"noble", "24.04.5/ubuntu/ubuntu_desktop_24.04.5_amd64.iso.sha256", sumsFor(map[string]string{
			"ubuntu-24.04.5-desktop-amd64.iso":             desktop,
			"ubuntu-24.04.5-desktop-amd64.manifest":        manifest,
			"ubuntu-24.04.5-desktop-amd64.list":            listing,
			"ubuntu-24.04.5-netboot-arm64+largemem.tar.gz": netboot,
		})},
		{"noble", "24.04.5/ubuntu/ubuntu_netboot_24.04.5_arm64+largemem.tar.gz", netboot},
		{"resolute", "26.04/ubuntu-server/ubuntu-server_live_26.04_amd64.iso", server},
		{"noble", "24.04/ubuntu-core/ubuntu-core_24_amd64.img.xz", core},
	}
	for _, want := range wantObjects {
		path := filepath.Join(env.store.root, want.container, filepath.FromSlash(want.object))
		b, err := os.ReadFile(path)
		if err != nil {
			t.Errorf("missing %s/%s: %v", want.container, want.object, err)
			continue
		}
		if string(b) != want.content {
			t.Errorf("%s/%s = %q; want %q", want.container, want.object, b, want.content)
		}
	}

	// Every image has a generated metadata companion next to it.
	metadataCases := []struct {
		container string
		object    string
		subproc   *string
		series    string
		arch      string
		version   string
		buildID   string
	}{
		{"noble", "24.04.5/ubuntu/ubuntu_desktop_24.04.5_amd64.iso", stringPtr("desktop"), "24.04", "amd64", "24.04.5", "20260423.1"},
		{"resolute", "26.04/ubuntu-server/ubuntu-server_live_26.04_amd64.iso", stringPtr("live"), "26.04", "amd64", "26.04", "20260418"},
		{"noble", "24.04/ubuntu-core/ubuntu-core_24_amd64.img.xz", nil, "24.04", "amd64", "24", "20261015"},
	}
	for _, tc := range metadataCases {
		path := filepath.Join(env.store.root, tc.container, filepath.FromSlash(tc.object+".metadata.json"))
		data, err := os.ReadFile(path)
		if err != nil {
			t.Errorf("missing metadata for %s: %v", tc.object, err)
			continue
		}
		var got struct {
			Name         string  `json:"name"`
			Project      string  `json:"project"`
			Subproject   *string `json:"subproject"`
			BuildID      string  `json:"build_id"`
			BuildDate    string  `json:"build_date"`
			Series       string  `json:"series"`
			Architecture string  `json:"architecture"`
			Version      string  `json:"version"`
		}
		if err := json.Unmarshal(data, &got); err != nil {
			t.Errorf("%s metadata is not valid JSON: %v", tc.object, err)
			continue
		}
		if got.Name != baseName(tc.object) || got.Series != tc.series || got.Architecture != tc.arch || got.Version != tc.version || got.BuildID != tc.buildID {
			t.Errorf("%s metadata = %+v", tc.object, got)
		}
		if tc.subproc == nil {
			if got.Subproject != nil {
				t.Errorf("%s subproject = %q; want null", tc.object, *got.Subproject)
			}
		} else if got.Subproject == nil || *got.Subproject != *tc.subproc {
			t.Errorf("%s subproject = %v; want %q", tc.object, got.Subproject, *tc.subproc)
		}
		if got.BuildDate != at.Format(time.RFC3339) && got.BuildDate != coreAt.Format(time.RFC3339) {
			t.Errorf("%s build_date = %q; want the image mtime", tc.object, got.BuildDate)
		}
	}

	// The vfs resolves every mirrored source path, including the synthetic
	// folder checksum, core's dated alias and the server released projection.
	idx := index.New()
	if err := idx.Refresh(context.Background(), env.store); err != nil {
		t.Fatal(err)
	}
	view := vfs.NewCatalog(idx).View(context.Background(), env.store, vfs.LayoutCDImage)
	checks := []struct{ source, container, object string }{
		{"ubuntu/releases/24.04/release/ubuntu-24.04.5-desktop-amd64.iso", "noble", "24.04.5/ubuntu/ubuntu_desktop_24.04.5_amd64.iso"},
		{"ubuntu/releases/24.04/release/ubuntu-24.04.5-desktop-amd64.manifest", "noble", "24.04.5/ubuntu/ubuntu_desktop_24.04.5_amd64.iso.manifest"},
		{"ubuntu/releases/24.04/release/ubuntu-24.04.5-desktop-amd64.list", "noble", "24.04.5/ubuntu/ubuntu_desktop_24.04.5_amd64.iso.list"},
		{"ubuntu/releases/24.04/release/ubuntu-24.04.5-netboot-arm64+largemem.tar.gz", "noble", "24.04.5/ubuntu/ubuntu_netboot_24.04.5_arm64+largemem.tar.gz"},
		{"ubuntu/releases/26.04/release/ubuntu-26.04-live-server-amd64.iso", "resolute", "26.04/ubuntu-server/ubuntu-server_live_26.04_amd64.iso"},
		{"ubuntu-core/24/stable/20261015.1/ubuntu-core-24-amd64.img.xz", "noble", "24.04/ubuntu-core/ubuntu-core_24_amd64.img.xz"},
	}
	for _, check := range checks {
		container, object, ok := view.Resolve(check.source)
		if !ok || container != check.container || object != check.object {
			t.Errorf("Resolve(%q) = %q, %q, %v; want %q, %q", check.source, container, object, ok, check.container, check.object)
		}
	}
	if container, object, ok := view.Resolve("ubuntu/releases/24.04/release/SHA256SUMS"); !ok || container != "noble" || !strings.HasSuffix(object, ".iso.sha256") {
		t.Errorf("SHA256SUMS alias = %q, %q, %v", container, object, ok)
	}
	if container, object, ok := view.Resolve("ubuntu-core/24/stable/current/SHA256SUMS"); !ok || container != "noble" || !strings.HasSuffix(object, ".img.xz.sha256") {
		t.Errorf("core SHA256SUMS alias = %q, %q, %v", container, object, ok)
	}

	// A second run is add-only: everything is already present. ISOs are still
	// downloaded to read .disk/info, but nothing is uploaded.
	rcloneBefore, err := os.ReadFile(env.rcloneLog)
	if err != nil {
		t.Fatal(err)
	}
	summary2, err := env.sync(context.Background(), false)
	if err != nil {
		t.Fatalf("second sync: %v", err)
	}
	if summary2.Uploaded != 0 || summary2.Existing != summary2.Targets || summary2.Targets == 0 {
		t.Errorf("second summary = %+v; want all existing", summary2)
	}
	rcloneAfter, err := os.ReadFile(env.rcloneLog)
	if err != nil {
		t.Fatal(err)
	}
	if string(rcloneAfter) != string(rcloneBefore) {
		t.Error("second run uploaded an object")
	}

	// Dry-run plans without touching HTTP or rclone.
	requests := env.requests.Load()
	summary3, err := env.sync(context.Background(), true)
	if err != nil {
		t.Fatalf("dry run: %v", err)
	}
	if !summary3.DryRun || summary3.Planned == 0 || summary3.Uploaded != 0 {
		t.Errorf("dry summary = %+v", summary3)
	}
	if got := env.requests.Load(); got != requests {
		t.Errorf("dry-run made %d HTTP requests", got-requests)
	}
	dryRclone, err := os.ReadFile(env.rcloneLog)
	if err != nil {
		t.Fatal(err)
	}
	if string(dryRclone) != string(rcloneBefore) {
		t.Error("dry-run invoked rclone upload")
	}
}

// TestDownloadStagesPerSource checks that equal relative paths from different
// sources are staged separately and fetched from their own HTTP base.
func TestDownloadStagesPerSource(t *testing.T) {
	env := newTestEnv(t)
	at := time.Date(2026, 4, 23, 10, 0, 0, 0, time.UTC)
	baseA := env.serveFiles(map[string]testSource{"same/path.iso": {"source a", at}})
	baseB := env.serveFiles(map[string]testSource{"same/path.iso": {"source b", at}})
	syncer := New(Config{
		Sources: []Source{
			{Name: "a", Layout: layoutCDImage, HTTPURL: baseA},
			{Name: "b", Layout: layoutOldReleases, HTTPURL: baseB},
		},
		WorkDir: env.workDir,
	}, nil, nil)
	syncer.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	syncer.sources = map[string]Source{
		"a": syncer.Config.Sources[0],
		"b": syncer.Config.Sources[1],
	}

	localA, err := syncer.download(context.Background(), "a", "same/path.iso")
	if err != nil {
		t.Fatalf("download a: %v", err)
	}
	localB, err := syncer.download(context.Background(), "b", "same/path.iso")
	if err != nil {
		t.Fatalf("download b: %v", err)
	}
	if localA == localB {
		t.Fatalf("both sources staged to %q", localA)
	}
	for local, want := range map[string]string{localA: "source a", localB: "source b"} {
		b, err := os.ReadFile(local)
		if err != nil {
			t.Errorf("read %s: %v", local, err)
			continue
		}
		if string(b) != want {
			t.Errorf("%s = %q; want %q", local, b, want)
		}
		if !strings.HasPrefix(local, filepath.Join(env.workDir, "downloads")) {
			t.Errorf("%s is outside the work directory", local)
		}
	}
	syncer.release("a", "same/path.iso")
	syncer.release("b", "same/path.iso")
}

// newDownloadSyncer returns a syncer configured for one download source, with
// fast retry settings so tests never sleep through a backoff.
func newDownloadSyncer(t *testing.T, env *testEnv, name, base string) *Syncer {
	t.Helper()
	src := Source{Name: name, Layout: layoutOldReleases, HTTPURL: base}
	syncer := New(Config{
		Sources: []Source{src},
		WorkDir: env.workDir,
	}, nil, nil)
	syncer.sources = map[string]Source{name: src}
	syncer.DownloadAttempts = 3
	syncer.DownloadBackoffBase = time.Microsecond
	syncer.DownloadBackoffMax = time.Microsecond
	syncer.DownloadIdleTimeout = 5 * time.Second
	syncer.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	return syncer
}

// TestDownloadRetriesTransientFailure checks that a dropped connection, such as
// the EOF failures a flaky mirror produces, is retried instead of failing the
// target on the first attempt.
func TestDownloadRetriesTransientFailure(t *testing.T) {
	env := newTestEnv(t)
	const payload = "image bytes"
	var requests atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if requests.Add(1) == 1 {
			// Close the connection without a response, which the client sees
			// as EOF just like the old-releases failures.
			conn, _, err := w.(http.Hijacker).Hijack()
			if err == nil {
				conn.Close()
			}
			return
		}
		io.WriteString(w, payload)
	}))
	t.Cleanup(srv.Close)

	syncer := newDownloadSyncer(t, env, "old-releases", srv.URL)
	local, err := syncer.download(context.Background(), "old-releases", "plucky/ubuntu.img.xz")
	if err != nil {
		t.Fatalf("download: %v", err)
	}
	defer syncer.release("old-releases", "plucky/ubuntu.img.xz")
	if got := requests.Load(); got != 2 {
		t.Errorf("requests = %d; want 2", got)
	}
	if data, err := os.ReadFile(local); err != nil || string(data) != payload {
		t.Errorf("staged content = %q, %v; want %q", data, err, payload)
	}
}

// TestDownloadDoesNotRetryMissingObject checks that a 404 is final: retrying a
// missing object only wastes the retry budget on every mirror mismatch.
func TestDownloadDoesNotRetryMissingObject(t *testing.T) {
	env := newTestEnv(t)
	var requests atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)

	syncer := newDownloadSyncer(t, env, "old-releases", srv.URL)
	_, err := syncer.download(context.Background(), "old-releases", "plucky/missing.img.xz")
	if err == nil {
		t.Fatal("download succeeded; want the missing object reported")
	}
	if got := requests.Load(); got != 1 {
		t.Errorf("requests = %d; want 1 (no retry for 404)", got)
	}
}

// TestDownloadAbandonsStalledAttempt is the regression test for a synchronizer
// that hung forever when a mirror accepted the connection but never replied.
func TestDownloadAbandonsStalledAttempt(t *testing.T) {
	env := newTestEnv(t)
	var requests atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		<-r.Context().Done()
	}))
	t.Cleanup(srv.Close)

	syncer := newDownloadSyncer(t, env, "old-releases", srv.URL)
	syncer.DownloadAttempts = 2
	syncer.DownloadIdleTimeout = 50 * time.Millisecond

	done := make(chan error, 1)
	go func() {
		_, err := syncer.download(context.Background(), "old-releases", "plucky/stalled.iso")
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("download succeeded; want the stalled attempt reported")
		}
		if !errors.Is(err, errDownloadStalled) {
			t.Errorf("error = %v; want a stalled download", err)
		}
		if aborted(context.Background(), err) {
			t.Error("stall reported as an interrupted run; want a failed target")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("download hung on a server that never replied")
	}
	if got := requests.Load(); got != 2 {
		t.Errorf("requests = %d; want 2 stalled attempts", got)
	}
}

// TestSyncReleasesSource mirrors releases.ubuntu.com, including server and WSL
// products, and verifies them through the releases layout.
func TestSyncReleasesSource(t *testing.T) {
	env := newTestEnv(t)
	at := time.Date(2026, 4, 23, 10, 0, 0, 0, time.UTC)
	desktop := "desktop image bytes"
	server := "server image bytes"
	wsl := "wsl image bytes"
	files := map[string]testSource{
		"noble/ubuntu-24.04.5-desktop-amd64.iso":      {desktop, at},
		"noble/SHA256SUMS":                            {sumsFor(map[string]string{"ubuntu-24.04.5-desktop-amd64.iso": desktop}), at},
		"noble/SHA256SUMS.gpg":                        {"signed sums", at},
		"resolute/ubuntu-26.04-live-server-amd64.iso": {server, at},
		"resolute/ubuntu-26.04-wsl-amd64.wsl":         {wsl, at},
	}
	base := env.serveFiles(files)
	sources := []Source{{
		Name: "releases", Layout: layoutReleases,
		RsyncURL: "rsync://example/releases", HTTPURL: base,
	}}
	summary, err := env.syncMulti(context.Background(), false, sources, map[string]string{"releases": listingFor(files)})
	if err != nil {
		t.Fatalf("sync: %v\n%+v", err, summary)
	}
	if summary.Failed != 0 || summary.Uploaded == 0 {
		t.Errorf("summary = %+v; want successful uploads", summary)
	}

	wantObjects := []struct{ container, object, content string }{
		{"noble", "24.04.5/ubuntu/ubuntu_desktop_24.04.5_amd64.iso", desktop},
		{"resolute", "26.04/ubuntu-server/ubuntu-server_live_26.04_amd64.iso", server},
		{"resolute", "26.04/ubuntu-wsl/ubuntu-wsl_26.04_amd64.wsl", wsl},
	}
	for _, want := range wantObjects {
		path := filepath.Join(env.store.root, want.container, filepath.FromSlash(want.object))
		b, err := os.ReadFile(path)
		if err != nil {
			t.Errorf("missing %s/%s: %v", want.container, want.object, err)
			continue
		}
		if string(b) != want.content {
			t.Errorf("%s/%s = %q; want %q", want.container, want.object, b, want.content)
		}
	}

	idx := index.New()
	if err := idx.Refresh(context.Background(), env.store); err != nil {
		t.Fatal(err)
	}
	view := vfs.NewCatalog(idx).View(context.Background(), env.store, vfs.LayoutReleases)
	for _, source := range []string{
		"noble/ubuntu-24.04.5-desktop-amd64.iso",
		"resolute/ubuntu-26.04-live-server-amd64.iso",
		"resolute/ubuntu-26.04-wsl-amd64.wsl",
	} {
		if _, _, ok := view.Resolve(source); !ok {
			t.Errorf("releases layout does not serve %s", source)
		}
	}
	if container, object, ok := view.Resolve("noble/SHA256SUMS"); !ok || container != "noble" || !strings.HasSuffix(object, ".iso.sha256") {
		t.Errorf("releases SHA256SUMS alias = %q, %q, %v", container, object, ok)
	}

	// A second run is add-only.
	before, err := os.ReadFile(env.rcloneLog)
	if err != nil {
		t.Fatal(err)
	}
	summary2, err := env.syncMulti(context.Background(), false, sources, map[string]string{"releases": listingFor(files)})
	if err != nil {
		t.Fatalf("second sync: %v", err)
	}
	if summary2.Uploaded != 0 || summary2.Existing != summary2.Targets {
		t.Errorf("second summary = %+v; want all existing", summary2)
	}
	after, err := os.ReadFile(env.rcloneLog)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(before) {
		t.Error("second run uploaded an object")
	}
}

// TestSyncMultiSourceDeduplicates checks that the same canonical object from
// two sources is downloaded and uploaded once, choosing the earlier source and
// dropping the other source's companions.
func TestSyncMultiSourceDeduplicates(t *testing.T) {
	env := newTestEnv(t)
	at := time.Date(2026, 4, 23, 10, 0, 0, 0, time.UTC)
	iso := "same image bytes"
	manifest := "same manifest bytes"
	cdimageFiles := map[string]testSource{
		"ubuntu/releases/trusty/release/ubuntu-14.04.6-desktop-amd64.iso":          {iso, at},
		"ubuntu/releases/trusty/release/ubuntu-14.04.6-desktop-amd64.iso.manifest": {manifest, at},
	}
	oldFiles := map[string]testSource{
		"trusty/ubuntu-14.04.6-desktop-amd64.iso":          {iso, at},
		"trusty/ubuntu-14.04.6-desktop-amd64.iso.manifest": {manifest, at},
	}
	cdimageBase := env.serveFiles(cdimageFiles)
	oldBase := env.serveFiles(oldFiles)
	sources := []Source{
		{Name: "cdimage", Layout: layoutCDImage, RsyncURL: "rsync://example/cdimage", HTTPURL: cdimageBase},
		{Name: "old-releases", Layout: layoutOldReleases, RsyncURL: "rsync://example/old-releases", HTTPURL: oldBase},
	}
	listings := map[string]string{
		"cdimage":      listingFor(cdimageFiles),
		"old-releases": listingFor(oldFiles),
	}
	summary, err := env.syncMulti(context.Background(), false, sources, listings)
	if err != nil {
		t.Fatalf("sync: %v\n%+v", err, summary)
	}
	if summary.Uploaded != 3 || summary.Failed != 0 {
		t.Errorf("summary = %+v; want the ISO, its metadata and its manifest uploaded once", summary)
	}
	// One ISO and one manifest were fetched, both from the first source. The
	// metadata companion is generated locally.
	if got := env.requests.Load(); got != 2 {
		t.Errorf("HTTP requests = %d; want 2 (one ISO and one manifest)", got)
	}
	if len(summary.Sources) != 2 {
		t.Fatalf("summary.Sources = %+v", summary.Sources)
	}
	if summary.Sources[0].Uploaded != 3 || summary.Sources[1].Uploaded != 0 {
		t.Errorf("per-source uploads = %+v; want the first source to win", summary.Sources)
	}
	if summary.Sources[1].Targets != 0 {
		t.Errorf("second source targets = %d; want 0 after de-duplication", summary.Sources[1].Targets)
	}

	objects := []string{
		"14.04.6/ubuntu/ubuntu_desktop_14.04.6_amd64.iso",
		"14.04.6/ubuntu/ubuntu_desktop_14.04.6_amd64.iso.metadata.json",
		"14.04.6/ubuntu/ubuntu_desktop_14.04.6_amd64.iso.manifest",
	}
	for _, object := range objects {
		path := filepath.Join(env.store.root, "trusty", filepath.FromSlash(object))
		if _, err := os.Stat(path); err != nil {
			t.Errorf("missing %s: %v", object, err)
		}
	}
}

// TestSyncOldReleasesSource mirrors the historical flat, nested, ports and
// flavour shapes and verifies them through the old-releases layout.
func TestSyncOldReleasesSource(t *testing.T) {
	env := newTestEnv(t)
	at := time.Date(2026, 4, 23, 10, 0, 0, 0, time.UTC)
	files := map[string]testSource{
		"jaunty/ubuntu-9.04-desktop-amd64.iso":                                  {"desktop", at},
		"jaunty/SHA256SUMS":                                                     {sumsFor(map[string]string{"ubuntu-9.04-desktop-amd64.iso": "desktop"}), at},
		"releases/jaunty/release/ubuntu-9.04-dvd-amd64.iso":                     {"dvd", at},
		"ports/releases/gutsy/release/ubuntu-7.10-alternate-hppa.iso":           {"hppa", at},
		"kubuntu/ports/releases/jaunty/release/kubuntu-9.04-alternate-hppa.iso": {"kubuntu", at},
	}
	base := env.serveFiles(files)
	sources := []Source{{
		Name: "old-releases", Layout: layoutOldReleases,
		RsyncURL: "rsync://example/old-releases", HTTPURL: base,
	}}
	summary, err := env.syncMulti(context.Background(), false, sources, map[string]string{"old-releases": listingFor(files)})
	if err != nil {
		t.Fatalf("sync: %v\n%+v", err, summary)
	}
	if summary.Uploaded == 0 || summary.Failed != 0 {
		t.Errorf("summary = %+v", summary)
	}

	idx := index.New()
	if err := idx.Refresh(context.Background(), env.store); err != nil {
		t.Fatal(err)
	}
	view := vfs.NewCatalog(idx).View(context.Background(), env.store, vfs.LayoutOldReleases)
	for _, source := range []string{
		"jaunty/ubuntu-9.04-desktop-amd64.iso",
		"releases/jaunty/release/ubuntu-9.04-dvd-amd64.iso",
		"ports/releases/gutsy/release/ubuntu-7.10-alternate-hppa.iso",
		"kubuntu/ports/releases/jaunty/release/kubuntu-9.04-alternate-hppa.iso",
	} {
		if _, _, ok := view.Resolve(source); !ok {
			t.Errorf("old-releases layout does not serve %s", source)
		}
	}
	if container, object, ok := view.Resolve("jaunty/SHA256SUMS"); !ok || container != "jaunty" || !strings.HasSuffix(object, ".iso.sha256") {
		t.Errorf("old-releases SHA256SUMS alias = %q, %q, %v", container, object, ok)
	}
}

// TestSyncISOWithoutDiskInfoUsesMTimeSerial checks the fallback for historical
// ISOs that do not carry a usable .disk/info.
func TestSyncISOWithoutDiskInfoUsesMTimeSerial(t *testing.T) {
	env := newTestEnv(t)
	at := time.Date(2026, 4, 23, 10, 0, 0, 0, time.UTC)
	env.add("ubuntu/releases/24.04/release/ubuntu-24.04.5-server-amd64.iso", "server image bytes", at)

	summary, err := env.sync(context.Background(), false)
	if err != nil {
		t.Fatalf("sync: %v\n%+v", err, summary)
	}
	if summary.Uploaded == 0 {
		t.Fatalf("summary = %+v; want an upload", summary)
	}
	path := filepath.Join(env.store.root, "noble", "24.04.5", "ubuntu-server", "ubuntu-server_24.04.5_amd64.iso")
	if b, err := os.ReadFile(path); err != nil || string(b) != "server image bytes" {
		t.Errorf("fallback ISO object = %q, %v", b, err)
	}
}

// TestSyncSkipsCompanionsWhenISOFails checks that a failed ISO upload does not
// leave its companions behind.
func TestSyncSkipsCompanionsWhenISOFails(t *testing.T) {
	env := newTestEnv(t)
	at := time.Date(2026, 4, 23, 10, 0, 0, 0, time.UTC)
	desktop := "desktop image bytes"
	manifest := "manifest bytes"
	list := "list bytes"
	env.add("ubuntu/releases/24.04/release/ubuntu-24.04.5-desktop-amd64.iso", desktop, at)
	env.add("ubuntu/releases/24.04/release/ubuntu-24.04.5-desktop-amd64.manifest", manifest, at)
	env.add("ubuntu/releases/24.04/release/ubuntu-24.04.5-desktop-amd64.list", list, at)
	env.add("ubuntu/releases/24.04/release/SHA256SUMS", sumsFor(map[string]string{
		"ubuntu-24.04.5-desktop-amd64.iso":      desktop,
		"ubuntu-24.04.5-desktop-amd64.manifest": manifest,
		"ubuntu-24.04.5-desktop-amd64.list":     list,
	}), at)
	env.add("ubuntu/releases/24.04/release/SHA256SUMS.gpg", "signed sums", at)
	env.writeScript("rclone", fmt.Sprintf(`#!/bin/sh
set -e
remote="$3"
path="${remote#:s3:}"
container=$(echo "$path" | cut -d/ -f1)
object=${path#"$container"/}
case "$object" in
  *.iso) echo "refusing $object" >&2; exit 1 ;;
esac
dst=%q/"$container"/"$object"
mkdir -p "$(dirname "$dst")"
cp "$2" "$dst"
`, env.store.root))

	var logs bytes.Buffer
	if err := os.WriteFile(env.listingPath, []byte(env.listing()), 0o644); err != nil {
		t.Fatal(err)
	}
	syncer := fastSyncer(env.config(false), env.store, index.New())
	syncer.Logger = slog.New(slog.NewTextHandler(&logs, nil))
	summary, err := syncer.Run(context.Background())
	if err == nil {
		t.Fatal("sync succeeded; want the ISO upload failure reported")
	}
	if summary.Failed == 0 || summary.Skipped != 5 {
		t.Errorf("summary = %+v; want the ISO failed and its metadata, companions and checksums skipped", summary)
	}
	for _, object := range []string{
		"24.04.5/ubuntu/ubuntu_desktop_24.04.5_amd64.iso.metadata.json",
		"24.04.5/ubuntu/ubuntu_desktop_24.04.5_amd64.iso.manifest",
		"24.04.5/ubuntu/ubuntu_desktop_24.04.5_amd64.iso.list",
		"24.04.5/ubuntu/ubuntu_desktop_24.04.5_amd64.iso.sha256",
		"24.04.5/ubuntu/ubuntu_desktop_24.04.5_amd64.iso.sha256.gpg",
	} {
		path := filepath.Join(env.store.root, "noble", filepath.FromSlash(object))
		if _, err := os.Stat(path); err == nil {
			t.Errorf("%s was uploaded without its image", object)
		} else if !os.IsNotExist(err) {
			t.Errorf("stat %s: %v", object, err)
		}
	}
	if !strings.Contains(logs.String(), "skipping checksum of unavailable image") {
		t.Errorf("logs = %q; want the skipped checksums logged", logs.String())
	}
	if !strings.Contains(logs.String(), "skipping companion of unavailable image") {
		t.Errorf("logs = %q; want the skipped companions logged", logs.String())
	}
	if !strings.Contains(logs.String(), "ubuntu-24.04.5-desktop-amd64.manifest") {
		t.Errorf("logs = %q; want the skipped companion source", logs.String())
	}
}

// TestSyncSkipsCompanionsWhenImageFails checks the same rule for a companion
// that replaces the extension of a non-ISO image.
func TestSyncSkipsCompanionsWhenImageFails(t *testing.T) {
	env := newTestEnv(t)
	at := time.Date(2026, 10, 15, 10, 0, 0, 0, time.UTC)
	core := "core image bytes"
	manifest := "core manifest bytes"
	env.add("ubuntu-core/24/stable/20261015.1/ubuntu-core-24-amd64.img.xz", core, at)
	env.add("ubuntu-core/24/stable/20261015.1/ubuntu-core-24-amd64.manifest", manifest, at)
	env.add("ubuntu-core/24/stable/20261015.1/SHA256SUMS", sumsFor(map[string]string{
		"ubuntu-core-24-amd64.img.xz":   core,
		"ubuntu-core-24-amd64.manifest": manifest,
	}), at)
	env.writeScript("rclone", fmt.Sprintf(`#!/bin/sh
set -e
remote="$3"
path="${remote#:s3:}"
container=$(echo "$path" | cut -d/ -f1)
object=${path#"$container"/}
case "$object" in
  *.img.xz) echo "refusing $object" >&2; exit 1 ;;
esac
dst=%q/"$container"/"$object"
mkdir -p "$(dirname "$dst")"
cp "$2" "$dst"
`, env.store.root))

	var logs bytes.Buffer
	if err := os.WriteFile(env.listingPath, []byte(env.listing()), 0o644); err != nil {
		t.Fatal(err)
	}
	syncer := fastSyncer(env.config(false), env.store, index.New())
	syncer.Logger = slog.New(slog.NewTextHandler(&logs, nil))
	summary, err := syncer.Run(context.Background())
	if err == nil {
		t.Fatal("sync succeeded; want the image upload failure reported")
	}
	if summary.Failed == 0 || summary.Skipped != 3 {
		t.Errorf("summary = %+v; want the image failed and its metadata, companion and checksum skipped", summary)
	}
	for _, object := range []string{
		"24.04/ubuntu-core/ubuntu-core_24_amd64.img.xz.metadata.json",
		"24.04/ubuntu-core/ubuntu-core_24_amd64.img.xz.manifest",
		"24.04/ubuntu-core/ubuntu-core_24_amd64.img.xz.sha256",
	} {
		path := filepath.Join(env.store.root, "noble", filepath.FromSlash(object))
		if _, err := os.Stat(path); err == nil {
			t.Errorf("%s was uploaded without its image", object)
		} else if !os.IsNotExist(err) {
			t.Errorf("stat %s: %v", object, err)
		}
	}
	if !strings.Contains(logs.String(), "skipping companion of unavailable image") {
		t.Errorf("logs = %q; want the skipped companion logged", logs.String())
	}
	if !strings.Contains(logs.String(), "skipping checksum of unavailable image") {
		t.Errorf("logs = %q; want the skipped checksum logged", logs.String())
	}
}

// TestSyncCancellationReportsAborted checks that an interrupted upload pass
// reports unprocessed targets as aborted rather than failed.
func TestSyncCancellationReportsAborted(t *testing.T) {
	env := newTestEnv(t)
	at := time.Date(2026, 4, 23, 10, 0, 0, 0, time.UTC)
	netboot := "netboot tarball"
	env.add("ubuntu/releases/24.04/release/ubuntu-24.04.5-netboot-arm64+largemem.tar.gz", netboot, at)
	env.add("ubuntu/releases/24.04/release/SHA256SUMS", sumsFor(map[string]string{
		"ubuntu-24.04.5-netboot-arm64+largemem.tar.gz": netboot,
	}), at)
	env.add("ubuntu/releases/24.04/release/SHA256SUMS.gpg", "signed sums", at)
	if err := os.WriteFile(env.listingPath, []byte(env.listing()), 0o644); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	st := &cancelingStorage{dirStorage: env.store, cancel: cancel}
	st.remaining.Store(1)
	syncer := fastSyncer(env.config(false), st, index.New())
	syncer.Config.Concurrency = 1
	syncer.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))

	summary, err := syncer.Run(ctx)
	if err == nil {
		t.Fatal("sync succeeded after cancellation")
	}
	if summary.Failed != 0 {
		t.Errorf("failed = %d; want 0 on cancellation: %+v", summary.Failed, summary.Results)
	}
	if summary.Aborted == 0 || summary.Aborted != summary.Targets {
		t.Errorf("aborted = %d, targets = %d; want every target aborted", summary.Aborted, summary.Targets)
	}
	for _, result := range summary.Results {
		if result.Status != statusAborted {
			t.Errorf("%s: status = %q; want %q", result.Source, result.Status, statusAborted)
		}
	}
}

// TestSyncEmptyStore checks a first sync against an empty store: a
// codename-keyed source directory teaches the translator its series, and
// ubuntu-core resolves through the same series.
func TestSyncEmptyStore(t *testing.T) {
	env := newTestEnv(t)
	if err := os.RemoveAll(env.store.root); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 4, 23, 10, 0, 0, 0, time.UTC)
	desktop := "desktop bytes"
	sums := sumsFor(map[string]string{"ubuntu-24.04.5-desktop-amd64.iso": desktop})
	core := "core bytes"
	coreSums := sumsFor(map[string]string{"ubuntu-core-24-amd64.img.xz": core})
	env.add("ubuntu/releases/noble/release/ubuntu-24.04.5-desktop-amd64.iso", desktop, at)
	env.add("ubuntu/releases/noble/release/SHA256SUMS", sums, at)
	env.add("ubuntu-core/24/stable/20261015.1/ubuntu-core-24-amd64.img.xz", core, at)
	env.add("ubuntu-core/24/stable/20261015.1/SHA256SUMS", coreSums, at)

	summary, err := env.sync(context.Background(), false)
	if err != nil {
		t.Fatalf("sync: %v\n%+v", err, summary)
	}
	if summary.Uploaded == 0 || summary.Failed != 0 {
		t.Errorf("summary = %+v", summary)
	}
	desktopPath := filepath.Join(env.store.root, "noble", "24.04.5", "ubuntu", "ubuntu_desktop_24.04.5_amd64.iso")
	if b, err := os.ReadFile(desktopPath); err != nil || string(b) != desktop {
		t.Errorf("desktop object = %q, %v", b, err)
	}
	corePath := filepath.Join(env.store.root, "noble", "24.04", "ubuntu-core", "ubuntu-core_24_amd64.img.xz")
	if b, err := os.ReadFile(corePath); err != nil || string(b) != core {
		t.Errorf("core object = %q, %v", b, err)
	}
}

func TestSyncDryRunReportsAllIssues(t *testing.T) {
	env := newTestEnv(t)
	at := time.Date(2026, 4, 23, 10, 0, 0, 0, time.UTC)
	desktop := "desktop bytes"
	env.add("ubuntu/releases/24.04/release/ubuntu-24.04.5-desktop-amd64.iso", desktop, at)
	env.add("ubuntu/releases/24.04/release/ubuntu-24.04.5-desktop-mips64el.iso", desktop, at)
	env.add("ubuntu-core/24/stable/20261015.1/.publish_info", "metadata", at)

	summary, err := env.sync(context.Background(), true)
	if err == nil {
		t.Fatal("dry run succeeded; want the translation issues reported")
	}
	if summary.Planned == 0 {
		t.Errorf("summary = %+v; want the valid file still planned", summary)
	}
	for _, want := range []string{
		"ubuntu/releases/24.04/release/ubuntu-24.04.5-desktop-mips64el.iso",
		"ubuntu-core/24/stable/20261015.1/.publish_info",
	} {
		if !slices.ContainsFunc(summary.Issues, func(issue string) bool { return strings.Contains(issue, want) }) {
			t.Errorf("issues = %v; want one for %s", summary.Issues, want)
		}
	}
}

// fastSyncer builds a Syncer that fails external commands after a single
// attempt. Tests deliberately break commands (an unexpected bsdtar input, a
// refusing rclone upload) and must not sleep through the production retry
// backoff; retry behaviour itself is covered separately.
func fastSyncer(cfg Config, st storage.Storage, idx *index.Index) *Syncer {
	s := New(cfg, st, idx)
	s.Runner = ExecRunner{Attempts: 1}
	s.DownloadAttempts = 1
	return s
}

func TestRunWithRetrySucceedsAfterFailures(t *testing.T) {
	var calls int
	out, err := runWithRetry(context.Background(), time.Second, 3, time.Microsecond, time.Microsecond, "test", func(context.Context) ([]byte, error) {
		calls++
		if calls < 3 {
			return []byte("partial"), errors.New("transient")
		}
		return []byte("ok"), nil
	})
	if err != nil {
		t.Fatalf("retry: %v", err)
	}
	if calls != 3 {
		t.Errorf("calls = %d; want 3", calls)
	}
	if string(out) != "ok" {
		t.Errorf("output = %q; want %q", out, "ok")
	}
}

func TestRunWithRetryExhaustsAttempts(t *testing.T) {
	var calls int
	_, err := runWithRetry(context.Background(), time.Second, 3, time.Microsecond, time.Microsecond, "test", func(context.Context) ([]byte, error) {
		calls++
		return nil, errors.New("boom")
	})
	if err == nil {
		t.Fatal("retry succeeded; want an error")
	}
	if calls != 3 {
		t.Errorf("calls = %d; want 3", calls)
	}
	if !strings.Contains(err.Error(), "after 3 attempts") {
		t.Errorf("error = %q; want the attempt count", err)
	}
}

func TestRunWithRetryStopsOnCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	calls := 0
	_, err := runWithRetry(ctx, time.Second, 5, time.Hour, time.Hour, "test", func(context.Context) ([]byte, error) {
		calls++
		cancel()
		return nil, context.Canceled
	})
	if err == nil {
		t.Fatal("retry succeeded; want the cancellation")
	}
	if calls != 1 {
		t.Errorf("calls = %d; want 1", calls)
	}
}

type recordRunner struct {
	name   string
	env    []string
	args   []string
	output []byte
	err    error
}

func (r *recordRunner) Output(context.Context, time.Duration, string, ...string) ([]byte, error) {
	return nil, nil
}

func (r *recordRunner) Run(_ context.Context, _ time.Duration, name string, env []string, args ...string) ([]byte, error) {
	r.name = name
	r.env = append([]string(nil), env...)
	r.args = append([]string(nil), args...)
	return r.output, r.err
}

func TestUploadCommand(t *testing.T) {
	runner := &recordRunner{output: []byte("rclone copyto output")}
	var logs bytes.Buffer
	rcloneEnv := []string{
		"RCLONE_S3_PROVIDER=Ceph",
		"RCLONE_S3_ACCESS_KEY_ID=access",
		"RCLONE_S3_ENDPOINT=https://radosgw.example.com:443/",
		"RCLONE_S3_SECRET_ACCESS_KEY=secret",
	}
	s := New(Config{
		RcloneArgs: []string{"--s3-upload-cutoff", "1G"},
		RcloneEnv:  rcloneEnv,
	}, nil, nil)
	s.Runner = runner
	s.Logger = slog.New(slog.NewTextHandler(&logs, nil))
	target := Target{Container: "noble", Object: "24.04.5/ubuntu/ubuntu_desktop_24.04.5_amd64.iso"}
	if err := s.upload(context.Background(), target, "/tmp/image.iso"); err != nil {
		t.Fatalf("upload: %v", err)
	}
	want := []string{"copyto", "/tmp/image.iso", ":s3:noble/" + target.Object, "--s3-upload-cutoff", "1G"}
	if runner.name != "rclone" || !slices.Equal(runner.args, want) {
		t.Errorf("upload command = %s %v; want rclone %v", runner.name, runner.args, want)
	}
	if !slices.Equal(runner.env, rcloneEnv) {
		t.Errorf("upload environment = %v; want %v", runner.env, rcloneEnv)
	}
	if !strings.Contains(logs.String(), "rclone copyto output") {
		t.Errorf("logs = %q; want the rclone output", logs.String())
	}
}

func TestUploadLogsOutputOnFailure(t *testing.T) {
	runner := &recordRunner{
		output: []byte("failed to upload object"),
		err:    errors.New("exit status 1"),
	}
	var logs bytes.Buffer
	s := New(Config{}, nil, nil)
	s.Runner = runner
	s.Logger = slog.New(slog.NewTextHandler(&logs, nil))
	target := Target{Container: "noble", Object: "24.04.5/ubuntu/ubuntu_desktop_24.04.5_amd64.iso"}
	if err := s.upload(context.Background(), target, "/tmp/image.iso"); err == nil {
		t.Fatal("upload succeeded, want error")
	}
	if !strings.Contains(logs.String(), "failed to upload object") {
		t.Errorf("logs = %q; want the rclone output", logs.String())
	}
}

func TestFilterIncludeExclude(t *testing.T) {
	s := &Syncer{Config: Config{
		Include: []string{"*/releases/*/release/*"},
		Exclude: []string{"*/releases/*/release/skip*", "*.htaccess", "*.html", "*.ico"},
	}}
	files := []SourceFile{
		{Path: "ubuntu/releases/24.04/release/.htaccess"},
		{Path: "ubuntu/releases/24.04/release/HEADER.html"},
		{Path: "ubuntu/releases/24.04/release/favicon.ico"},
		{Path: "ubuntu/releases/24.04/release/keep.iso"},
		{Path: "ubuntu/releases/24.04/release/skip.iso"},
		{Path: "ubuntu-core/24/stable/current/keep.img.xz"},
	}
	got := s.filter(files)
	if len(got) != 1 || got[0].Path != "ubuntu/releases/24.04/release/keep.iso" {
		t.Errorf("filter = %+v", got)
	}
}

// TestSyncStagesISOsWhileUploading checks that ISOs are not all downloaded
// before the first upload. With one worker, only the ISO currently being
// uploaded may be staged.
func TestSyncStagesISOsWhileUploading(t *testing.T) {
	env := newTestEnv(t)
	at := time.Date(2026, 4, 23, 10, 0, 0, 0, time.UTC)
	env.add("ubuntu/releases/24.04/release/ubuntu-24.04.5-desktop-amd64.iso", "desktop image bytes", at)
	env.add("ubuntu/releases/26.04/release/ubuntu-26.04-live-server-amd64.iso", "server image bytes", at)

	countLog := filepath.Join(env.dir, "staged.log")
	env.writeScript("rclone", fmt.Sprintf(`#!/bin/sh
set -e
remote="$3"
path="${remote#:s3:}"
container=$(echo "$path" | cut -d/ -f1)
object=${path#"$container"/}
case "$object" in
  *.iso) find %q -type f | wc -l >> %q ;;
esac
dst=%q/"$container"/"$object"
mkdir -p "$(dirname "$dst")"
cp "$2" "$dst"
`, filepath.Join(env.workDir, "downloads"), countLog, env.store.root))

	if err := os.WriteFile(env.listingPath, []byte(env.listing()), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := env.config(false)
	cfg.Concurrency = 1
	syncer := fastSyncer(cfg, env.store, index.New())
	syncer.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	summary, err := syncer.Run(context.Background())
	if err != nil {
		t.Fatalf("sync: %v\n%+v", err, summary)
	}
	if summary.Uploaded != 4 || summary.Failed != 0 {
		t.Fatalf("summary = %+v; want two images and two metadata uploads", summary)
	}

	data, err := os.ReadFile(countLog)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Fields(string(data))
	if len(lines) != 2 {
		t.Fatalf("recorded %d uploads; want 2 (%q)", len(lines), data)
	}
	for _, line := range lines {
		if line != "1" {
			t.Errorf("staged file count at upload = %s; want 1", line)
		}
	}
}

func stringPtr(s string) *string { return &s }

func sumsFor(files map[string]string) string {
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	slices.Sort(names)
	var b strings.Builder
	for _, name := range names {
		sum := sha256.Sum256([]byte(files[name]))
		fmt.Fprintf(&b, "%s  %s\n", hex.EncodeToString(sum[:]), name)
	}
	return b.String()
}
