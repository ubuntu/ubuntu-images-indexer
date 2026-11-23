package cdimage

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/ubuntu/ubimi/internal/images"
	"github.com/ubuntu/ubimi/internal/index"
	"github.com/ubuntu/ubimi/internal/storage"
	"github.com/ubuntu/ubimi/internal/vfs"
)

// Config controls one cdimage sync run.
type Config struct {
	RsyncURL    string
	HTTPURL     string
	WorkDir     string
	Concurrency int
	DryRun      bool
	Verify      bool
	Bsdtar      string
	Swift       string
	Rsync       string
	Include     []string
	Exclude     []string
	SwiftArgs   []string
	// Limit and Filter are debugging aids: Limit caps the number of selected
	// source files, Filter keeps only paths containing the substring.
	Limit  int
	Filter string
}

func (c *Config) normalize() {
	if c.RsyncURL == "" {
		c.RsyncURL = "rsync://cdimage.ubuntu.com/cdimage"
	}
	if c.HTTPURL == "" {
		c.HTTPURL = "https://cdimage.ubuntu.com"
	}
	if c.WorkDir == "" {
		c.WorkDir = "/var/tmp/cdimage-sync"
	}
	if c.Concurrency <= 0 {
		c.Concurrency = 4
	}
	if c.Bsdtar == "" {
		c.Bsdtar = "bsdtar"
	}
	if c.Swift == "" {
		c.Swift = "swift"
	}
	if c.Rsync == "" {
		c.Rsync = "rsync"
	}
}

// Runner executes external commands. It is an interface so the pipeline can be
// tested without real rsync, bsdtar or swift binaries.
type Runner interface {
	// Output returns the command's standard output and includes stderr in the
	// error when the command fails.
	Output(ctx context.Context, name string, args ...string) ([]byte, error)
	// Run executes the command and returns an error including its output.
	Run(ctx context.Context, name string, args ...string) error
}

// ExecRunner runs commands from PATH.
type ExecRunner struct{}

// Output implements Runner.
func (ExecRunner) Output(ctx context.Context, name string, args ...string) ([]byte, error) {
	var stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return out, fmt.Errorf("%s %s: %w: %s", name, strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return out, nil
}

// Run implements Runner.
func (ExecRunner) Run(ctx context.Context, name string, args ...string) error {
	cmd := exec.CommandContext(ctx, name, args...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("%s %s: %w: %s", name, strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return nil
}

// Result is the outcome of one planned target.
type Result struct {
	Container string `json:"container"`
	Object    string `json:"object"`
	Source    string `json:"source"`
	Kind      string `json:"kind"`
	Status    string `json:"status"` // planned, existing, uploaded, failed
	Error     string `json:"error,omitempty"`
}

// Summary reports what one sync run did.
type Summary struct {
	Listed   int      `json:"listed"`
	Selected int      `json:"selected"`
	Targets  int      `json:"targets"`
	Planned  int      `json:"planned"`
	Existing int      `json:"existing"`
	Uploaded int      `json:"uploaded"`
	Failed   int      `json:"failed"`
	DryRun   bool     `json:"dry_run"`
	Error    string   `json:"error,omitempty"`
	Issues   []string `json:"issues,omitempty"`
	Results  []Result `json:"results,omitempty"`
}

// Syncer runs the add-only cdimage mirror.
type Syncer struct {
	Config  Config
	Storage storage.Storage
	Index   *index.Index
	Runner  Runner
	Client  *http.Client
	Logger  *slog.Logger

	downloadsMu sync.Mutex
	downloads   map[string]string
}

// New returns a Syncer with defaults applied.
func New(cfg Config, st storage.Storage, idx *index.Index) *Syncer {
	cfg.normalize()
	return &Syncer{
		Config:  cfg,
		Storage: st,
		Index:   idx,
		Runner:  ExecRunner{},
		Client:  &http.Client{},
		Logger:  slog.Default(),
	}
}

type prepared struct {
	targets    []Target
	sizeByPath map[string]int64
	sumsSource map[string]string // source directory -> SHA256SUMS path
}

// Run performs one complete sync pass.
func (s *Syncer) Run(ctx context.Context) (Summary, error) {
	s.Config.normalize()
	s.downloadsMu.Lock()
	s.downloads = make(map[string]string)
	s.downloadsMu.Unlock()
	summary := Summary{DryRun: s.Config.DryRun}
	var issues []error

	s.logger().Info("starting cdimage sync",
		"rsync_url", s.Config.RsyncURL,
		"http_url", s.Config.HTTPURL,
		"work_dir", s.Config.WorkDir,
		"concurrency", s.Config.Concurrency,
		"dry_run", s.Config.DryRun,
	)

	files, inventoryIssues, err := s.inventory(ctx)
	if err != nil {
		return summary, err
	}
	issues = append(issues, inventoryIssues...)
	summary.Listed = len(files)
	selected := s.filter(Select(files))
	summary.Selected = len(selected)
	s.logger().Info("inventoried cdimage source", "listed", summary.Listed, "selected", summary.Selected)
	summary.Issues = issueMessages(issues)

	catalog, err := s.loadCatalog(ctx)
	if err != nil {
		return summary, err
	}
	// This phase may download every ISO to read its .disk/info, so announce it
	// rather than waiting for the target count to appear.
	s.logger().Info("resolving serials and planning targets", "files", len(selected))
	prep, prepareIssues := s.prepare(ctx, selected, catalog)
	issues = append(issues, prepareIssues...)
	summary.Issues = issueMessages(issues)
	summary.Targets = len(prep.targets)
	s.logger().Info("translated cdimage targets", "targets", summary.Targets, "issues", len(issues), "dry_run", s.Config.DryRun)

	if s.Config.DryRun {
		summary.Planned = len(prep.targets)
		for _, target := range prep.targets {
			summary.Results = append(summary.Results, resultFor(target, "planned", nil))
		}
		return summary, issuesError(issues)
	}

	if err := os.MkdirAll(s.Config.WorkDir, 0o755); err != nil {
		return summary, fmt.Errorf("create work dir: %w", err)
	}
	s.logger().Info("starting upload pass", "targets", len(prep.targets))
	results := s.execute(ctx, prep)
	summary.Results = results
	for _, result := range results {
		switch result.Status {
		case "existing":
			summary.Existing++
		case "uploaded":
			summary.Uploaded++
		case "failed":
			summary.Failed++
		}
	}
	s.logger().Info("cdimage upload pass complete", "existing", summary.Existing, "uploaded", summary.Uploaded, "failed", summary.Failed)
	if summary.Failed > 0 {
		return summary, fmt.Errorf("%d target(s) failed", summary.Failed)
	}

	if s.Config.Verify {
		if err := s.verify(ctx, prep, results); err != nil {
			return summary, err
		}
	}
	// The staging copies are only needed until the pass is verified. Keeping
	// them after a failed pass is useful for debugging; on success they are
	// removed so the work directory does not grow without bound.
	s.logger().Info("removing staged downloads")
	if err := os.RemoveAll(filepath.Join(s.Config.WorkDir, "downloads")); err != nil {
		return summary, fmt.Errorf("clean work dir: %w", err)
	}
	if len(issues) > 0 {
		return summary, issuesError(issues)
	}
	return summary, nil
}

// inventory runs the rsync listing of the source tree. Malformed listing lines
// are returned as issues so the caller can report them all while still using
// the lines that parsed.
func (s *Syncer) inventory(ctx context.Context) ([]SourceFile, []error, error) {
	s.logger().Info("running rsync inventory", "url", s.Config.RsyncURL)
	out, err := s.Runner.Output(ctx, s.Config.Rsync, "-r", "--list-only", "--no-motd", s.Config.RsyncURL)
	if err != nil {
		return nil, nil, fmt.Errorf("rsync inventory: %w", err)
	}
	files, issues := ParseListing(bytes.NewReader(out))
	for i, issue := range issues {
		issues[i] = fmt.Errorf("parse rsync inventory: %w", issue)
	}
	return files, issues, nil
}

// filter applies the optional include/exclude globs and debugging limits on
// top of the built-in released-only selection.
func (s *Syncer) filter(files []SourceFile) []SourceFile {
	out := make([]SourceFile, 0, len(files))
	for _, file := range files {
		if s.Config.Filter != "" && !strings.Contains(file.Path, s.Config.Filter) {
			continue
		}
		if len(s.Config.Include) > 0 && !matchAny(s.Config.Include, file.Path) {
			continue
		}
		if matchAny(s.Config.Exclude, file.Path) {
			continue
		}
		out = append(out, file)
		if s.Config.Limit > 0 && len(out) >= s.Config.Limit {
			break
		}
	}
	return out
}

func matchAny(patterns []string, name string) bool {
	for _, pattern := range patterns {
		if ok, _ := path.Match(pattern, name); ok {
			return true
		}
		// Like rsync, patterns without a slash match the base name at any
		// depth rather than the whole path.
		if !strings.Contains(pattern, "/") {
			if ok, _ := path.Match(pattern, baseName(name)); ok {
				return true
			}
		}
	}
	return false
}

func (s *Syncer) loadCatalog(ctx context.Context) (*images.Catalog, error) {
	if s.Index == nil {
		return s.catalogFromTargets(ctx)
	}
	s.logger().Info("refreshing object index")
	start := time.Now()
	if err := s.Index.Refresh(ctx, s.Storage); err != nil {
		return nil, fmt.Errorf("refresh index: %w", err)
	}
	catalog := vfs.NewCatalog(s.Index).Load()
	s.logger().Info("refreshed object index",
		"containers", len(s.Index.Containers()),
		"duration", time.Since(start),
	)
	return catalog, nil
}

// catalogFromTargets builds a best-effort catalog when no index is supplied
// (mostly useful for focused tests).
func (s *Syncer) catalogFromTargets(context.Context) (*images.Catalog, error) {
	return images.NewCatalog(nil), nil
}

// prepare resolves serials and translates the selected source files. Files
// that cannot be translated are reported as issues and skipped; the remaining
// files are still planned.
func (s *Syncer) prepare(ctx context.Context, files []SourceFile, catalog *images.Catalog) (prepared, []error) {
	translator := NewTranslator(catalog)
	translator.Learn(files)
	p := prepared{
		sizeByPath: make(map[string]int64),
		sumsSource: make(map[string]string),
	}
	var issues []error
	for _, file := range files {
		p.sizeByPath[file.Path] = file.Size
		if baseName(file.Path) == "SHA256SUMS" {
			p.sumsSource[dirName(file.Path)] = file.Path
		}
	}

	serials, errs := translator.MTimeSerials(files)
	issues = append(issues, errs...)
	skip := make(map[string]bool)
	if !s.Config.DryRun {
		// ISOs carry their authoritative serial in .disk/info. Dry-run must
		// not download, so it reports the best-effort mtime plan instead.
		for _, file := range files {
			if IsChecksum(file.Path) {
				continue
			}
			c, err := translator.candidate(file)
			if err != nil {
				// Plan reports the translation issue once for this file.
				continue
			}
			if !c.primary || c.Extension != ".iso" {
				continue
			}
			serial, err := s.isoSerial(ctx, file, catalog)
			if err != nil {
				issues = append(issues, err)
				skip[file.Path] = true
				continue
			}
			serials[file.Path] = serial
		}
	}

	planFiles := files
	if len(skip) > 0 {
		planFiles = make([]SourceFile, 0, len(files))
		for _, file := range files {
			if skip[file.Path] {
				continue
			}
			if base, ok := companionBasePath(file.Path); ok && skip[base] {
				continue
			}
			planFiles = append(planFiles, file)
		}
	}

	targets, errs := translator.Plan(planFiles, serials)
	issues = append(issues, errs...)
	p.targets = targets
	return p, dedupeIssues(issues)
}

// dedupeIssues drops repeated messages while preserving their order. Serial
// assignment and planning share the same candidate validation, so a bad source
// name would otherwise be reported twice.
func dedupeIssues(issues []error) []error {
	seen := make(map[string]bool, len(issues))
	out := make([]error, 0, len(issues))
	for _, issue := range issues {
		msg := issue.Error()
		if seen[msg] {
			continue
		}
		seen[msg] = true
		out = append(out, issue)
	}
	return out
}

func issueMessages(issues []error) []string {
	if len(issues) == 0 {
		return nil
	}
	out := make([]string, len(issues))
	for i, issue := range issues {
		out[i] = issue.Error()
	}
	return out
}

func issuesError(issues []error) error {
	if len(issues) == 0 {
		return nil
	}
	return fmt.Errorf("%d issue(s) encountered", len(issues))
}

// isoSerial downloads an ISO, reads .disk/info with bsdtar and validates it
// against the source path.
func (s *Syncer) isoSerial(ctx context.Context, file SourceFile, catalog *images.Catalog) (images.Serial, error) {
	s.logger().Info("probing ISO serial", "path", file.Path, "size", file.Size)
	local, err := s.download(ctx, file.Path)
	if err != nil {
		return images.Serial{}, fmt.Errorf("%s: %w", file.Path, err)
	}
	info, err := s.Runner.Output(ctx, s.Config.Bsdtar, "-x", "-f", local, "-O", "./.disk/info")
	if err != nil {
		return images.Serial{}, fmt.Errorf("%s: read .disk/info: %w", file.Path, err)
	}
	disk, err := ParseDiskInfo(info)
	if err != nil {
		return images.Serial{}, fmt.Errorf("%s: %w", file.Path, err)
	}
	if err := disk.Validate(file.Path, catalog); err != nil {
		return images.Serial{}, err
	}
	return disk.Serial, nil
}

// execute applies the add-only gate, downloads missing bytes and uploads them.
func (s *Syncer) execute(ctx context.Context, p prepared) []Result {
	results := make([]Result, len(p.targets))
	sem := make(chan struct{}, s.Config.Concurrency)
	var wg sync.WaitGroup
	for i, target := range p.targets {
		i, target := i, target
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			status, err := s.apply(ctx, p, target)
			results[i] = resultFor(target, status, err)
			if err != nil {
				s.logger().Warn("target failed",
					"container", target.Container,
					"object", target.Object,
					"source", target.Source,
					"err", err,
				)
			}
		}()
	}
	wg.Wait()
	return results
}

func (s *Syncer) apply(ctx context.Context, p prepared, target Target) (string, error) {
	if _, ok, err := s.Storage.Stat(ctx, target.Container, target.Object); err != nil {
		return "failed", err
	} else if ok {
		s.logger().Debug("target already present", "container", target.Container, "object", target.Object)
		return "existing", nil
	}

	local, err := s.download(ctx, target.Source)
	if err != nil {
		return "failed", err
	}
	if err := s.validate(ctx, p, target, local); err != nil {
		return "failed", err
	}
	if err := s.upload(ctx, target, local); err != nil {
		return "failed", err
	}
	return "uploaded", nil
}

// validate checks size and, where the source SHA256SUMS lists the file, its
// digest. Files absent from SHA256SUMS (optional companions) are not errors.
func (s *Syncer) validate(ctx context.Context, p prepared, target Target, local string) error {
	if size, ok := p.sizeByPath[target.Source]; ok {
		info, err := os.Stat(local)
		if err != nil {
			return err
		}
		if info.Size() != size {
			return fmt.Errorf("%s: size %d does not match source listing %d", target.Source, info.Size(), size)
		}
	}
	if target.Kind == KindChecksum {
		return nil
	}
	dir := dirName(target.Source)
	sumsPath, ok := p.sumsSource[dir]
	if !ok {
		return nil
	}
	sums, err := s.parseSums(ctx, sumsPath)
	if err != nil {
		return err
	}
	want, ok := sums[baseName(target.Source)]
	if !ok {
		return nil
	}
	got, err := fileSHA256(local)
	if err != nil {
		return err
	}
	if got != want {
		return fmt.Errorf("%s: sha256 %s does not match SHA256SUMS %s", target.Source, got, want)
	}
	return nil
}

func (s *Syncer) parseSums(ctx context.Context, source string) (map[string]string, error) {
	local, err := s.download(ctx, source)
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(local)
	if err != nil {
		return nil, err
	}
	sums, err := ParseSHA256SUMS(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", source, err)
	}
	return sums, nil
}

func (s *Syncer) upload(ctx context.Context, target Target, local string) error {
	args := []string{"upload", target.Container, local, "--object-name", target.Object}
	args = append(args, s.Config.SwiftArgs...)
	s.logger().Info("uploading object", "container", target.Container, "object", target.Object, "source", target.Source)
	start := time.Now()
	if err := s.Runner.Run(ctx, s.Config.Swift, args...); err != nil {
		return fmt.Errorf("upload %s/%s: %w", target.Container, target.Object, err)
	}
	s.logger().Info("uploaded object",
		"container", target.Container,
		"object", target.Object,
		"duration", time.Since(start),
	)
	return nil
}

// download fetches a source path over HTTP into the work directory and
// returns the local path. Downloads are cached for one run only, so a source
// file replaced between runs is fetched again rather than served stale bytes.
func (s *Syncer) download(ctx context.Context, source string) (string, error) {
	if !fs.ValidPath(source) {
		return "", fmt.Errorf("invalid source path %q", source)
	}
	local := filepath.Join(s.Config.WorkDir, "downloads", filepath.FromSlash(source))

	// Hold the lock across the transfer: it keeps duplicate checksum
	// downloads to one request and keeps the per-run cache simple.
	s.downloadsMu.Lock()
	defer s.downloadsMu.Unlock()
	if s.downloads == nil {
		s.downloads = make(map[string]string)
	}
	if cached, ok := s.downloads[source]; ok {
		return cached, nil
	}
	start := time.Now()
	s.logger().Info("downloading source", "source", source)
	if err := os.MkdirAll(filepath.Dir(local), 0o755); err != nil {
		return "", err
	}
	base, err := url.Parse(strings.TrimRight(s.Config.HTTPURL, "/"))
	if err != nil || !base.IsAbs() {
		return "", fmt.Errorf("invalid http_url %q", s.Config.HTTPURL)
	}
	u := *base
	u.Path = strings.TrimRight(u.Path, "/") + "/" + escapePath(source)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return "", err
	}
	resp, err := s.client().Do(req)
	if err != nil {
		return "", fmt.Errorf("download %s: %w", source, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("download %s: HTTP %s", source, resp.Status)
	}
	tmp, err := os.CreateTemp(filepath.Dir(local), ".download-*")
	if err != nil {
		return "", err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	size, err := io.Copy(tmp, resp.Body)
	if err != nil {
		tmp.Close()
		return "", fmt.Errorf("download %s: %w", source, err)
	}
	if err := tmp.Close(); err != nil {
		return "", err
	}
	if err := os.Rename(tmpName, local); err != nil {
		return "", err
	}
	s.downloads[source] = local
	s.logger().Info("downloaded source",
		"source", source,
		"bytes", size,
		"duration", time.Since(start),
	)
	return local, nil
}

func (s *Syncer) client() *http.Client {
	if s.Client != nil {
		return s.Client
	}
	return http.DefaultClient
}

func (s *Syncer) logger() *slog.Logger {
	if s.Logger != nil {
		return s.Logger
	}
	return slog.Default()
}

// verify refreshes the index and checks that every planned source path now
// resolves through the cdimage view to the canonical object we uploaded.
func (s *Syncer) verify(ctx context.Context, p prepared, results []Result) error {
	if s.Index == nil {
		return nil
	}
	s.logger().Info("verifying synced objects", "targets", len(p.targets))
	start := time.Now()
	if err := s.Index.Refresh(ctx, s.Storage); err != nil {
		return fmt.Errorf("refresh index after upload: %w", err)
	}
	view := vfs.NewCatalog(s.Index).View(ctx, s.Storage, vfs.LayoutCDImage)

	var errs []error
	checksums := make(map[string][]Target)
	for i, target := range p.targets {
		if results[i].Status == "failed" {
			continue
		}
		if _, ok := s.Index.Lookup(target.Container, target.Object); !ok {
			errs = append(errs, fmt.Errorf("%s/%s: object missing from index after upload", target.Container, target.Object))
			continue
		}
		if target.Kind == KindChecksum {
			dir := dirName(target.Source)
			checksums[dir] = append(checksums[dir], target)
			continue
		}
		resolution, ok := view.ResolvePath(target.Source)
		if !ok || resolution.IsLink() || len(resolution.Entries) > 0 {
			errs = append(errs, fmt.Errorf("%s: no canonical object after upload", target.Source))
			continue
		}
		if resolution.Container != target.Container || resolution.Object.Name != target.Object {
			errs = append(errs, fmt.Errorf("%s resolves to %s/%s, want %s/%s", target.Source, resolution.Container, resolution.Object.Name, target.Container, target.Object))
		}
	}
	for dir, targets := range checksums {
		for _, name := range []string{"SHA256SUMS", "SHA256SUMS.gpg"} {
			suffix := ".sha256"
			if name == "SHA256SUMS.gpg" {
				suffix = ".sha256.gpg"
			}
			var candidates []Target
			for _, target := range targets {
				if strings.HasSuffix(target.Object, suffix) {
					candidates = append(candidates, target)
				}
			}
			if len(candidates) == 0 {
				continue
			}
			newest := newestTarget(candidates)
			source := folderChecksumPath(dir, name)
			resolution, ok := view.ResolvePath(source)
			if !ok || resolution.IsLink() || len(resolution.Entries) > 0 {
				errs = append(errs, fmt.Errorf("%s: no synthetic checksum alias after upload", source))
				continue
			}
			if resolution.Container != newest.Container || resolution.Object.Name != newest.Object {
				errs = append(errs, fmt.Errorf("%s resolves to %s/%s, want %s/%s", source, resolution.Container, resolution.Object.Name, newest.Container, newest.Object))
			}
		}
	}
	s.logger().Info("verified synced objects", "problems", len(errs), "duration", time.Since(start))
	return errors.Join(errs...)
}

func newestTarget(targets []Target) Target {
	best := targets[0]
	for _, target := range targets[1:] {
		if newerTarget(target, best) {
			best = target
		}
	}
	return best
}

func newerTarget(a, b Target) bool {
	av, _ := images.ParseVersion(a.Release)
	bv, _ := images.ParseVersion(b.Release)
	if c := av.Compare(bv); c != 0 {
		return c > 0
	}
	return a.Serial.Compare(b.Serial) > 0
}

func folderChecksumPath(dir, name string) string {
	parts := strings.Split(dir, "/")
	if len(parts) == 4 && parts[0] == "ubuntu-core" && parts[2] == "stable" {
		parts[3] = "current"
		dir = strings.Join(parts, "/")
	}
	return dir + "/" + name
}

func resultFor(target Target, status string, err error) Result {
	result := Result{
		Container: target.Container,
		Object:    target.Object,
		Source:    target.Source,
		Kind:      target.Kind.String(),
		Status:    status,
	}
	if err != nil {
		result.Error = err.Error()
	}
	return result
}

func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func escapePath(p string) string {
	segments := strings.Split(p, "/")
	for i := range segments {
		segments[i] = url.PathEscape(segments[i])
	}
	return strings.Join(segments, "/")
}
