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
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/ubuntu/ubimi/internal/images"
	"github.com/ubuntu/ubimi/internal/index"
	"github.com/ubuntu/ubimi/internal/storage"
	"github.com/ubuntu/ubimi/internal/vfs"
)

// Source is one upstream tree the sync mirrors. Name identifies it in logs,
// staging paths and results; Layout selects the path grammar; HTTPURL is the
// base the source-relative paths are appended to.
type Source struct {
	Name     string
	Layout   string
	RsyncURL string
	HTTPURL  string
	Include  []string
	Exclude  []string
}

// Config controls one cdimage sync run.
type Config struct {
	Sources     []Source
	WorkDir     string
	Concurrency int
	DryRun      bool
	Verify      bool
	Bsdtar      string
	Rclone      string
	Rsync       string
	Include     []string
	Exclude     []string
	RcloneArgs  []string
	// RcloneEnv is passed to rclone, typically the RCLONE_S3_* authentication
	// and multipart variables built from the S3 configuration.
	RcloneEnv []string
	// Limit and Filter are debugging aids: Limit caps the number of selected
	// source files, Filter keeps only paths containing the substring. They
	// apply globally, after per-source selection.
	Limit  int
	Filter string
}

func (c *Config) normalize() {
	if c.WorkDir == "" {
		c.WorkDir = "/var/tmp/cdimage-sync"
	}
	if c.Concurrency <= 0 {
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
}

// External command execution limits. Every invocation is bounded by a timeout
// and retried with exponential backoff so a transient network or service
// failure does not abort an otherwise healthy sync run.
const (
	commandAttempts    = 10
	commandBackoffBase = time.Second
	commandBackoffMax  = time.Minute

	// rsync inventory walks large remote release trees.
	rsyncListTimeout = 10 * time.Minute
	// bsdtar reads one small member from a staged ISO.
	bsdtarTimeout = time.Minute
	// rclone uploads whole images and splits large files into multipart parts.
	rcloneUploadTimeout = 20 * time.Minute

	// HTTP downloads are retried like external commands. Each attempt is
	// abandoned when the server stops sending bytes for downloadIdleTimeout,
	// so a stalled connection cannot wedge the whole pass. There is no overall
	// deadline instead, because a large image may legitimately take a long time
	// to transfer as long as data keeps arriving.
	downloadAttempts    = 3
	downloadBackoffBase = 2 * time.Second
	downloadBackoffMax  = time.Minute
	downloadIdleTimeout = 2 * time.Minute
)

// Runner executes external commands. It is an interface so the pipeline can be
// tested without real rsync, bsdtar or rclone binaries.
type Runner interface {
	// Output returns the command's standard output and includes stderr in the
	// error when the command fails. Each attempt is limited to timeout.
	Output(ctx context.Context, timeout time.Duration, name string, args ...string) ([]byte, error)
	// Run executes the command with env appended to the inherited environment
	// and returns its combined standard output and standard error. A failure
	// also includes that output in the error. Each attempt is limited to
	// timeout.
	Run(ctx context.Context, timeout time.Duration, name string, env []string, args ...string) ([]byte, error)
}

// ExecRunner runs commands from PATH. The zero value retries each command up
// to commandAttempts times with exponential backoff.
type ExecRunner struct {
	// Attempts caps how many times a command is tried. Zero uses the default.
	Attempts int
	// BackoffBase is the wait before the first retry; it doubles after each
	// failure. Zero uses the default.
	BackoffBase time.Duration
	// BackoffMax caps the wait between attempts. Zero uses the default.
	BackoffMax time.Duration
}

func (r ExecRunner) attempts() int {
	if r.Attempts > 0 {
		return r.Attempts
	}
	return commandAttempts
}

func (r ExecRunner) backoffBase() time.Duration {
	if r.BackoffBase > 0 {
		return r.BackoffBase
	}
	return commandBackoffBase
}

func (r ExecRunner) backoffMax() time.Duration {
	if r.BackoffMax > 0 {
		return r.BackoffMax
	}
	return commandBackoffMax
}

// Output implements Runner.
func (r ExecRunner) Output(ctx context.Context, timeout time.Duration, name string, args ...string) ([]byte, error) {
	return runWithRetry(ctx, timeout, r.attempts(), r.backoffBase(), r.backoffMax(), name+" "+strings.Join(args, " "), func(ctx context.Context) ([]byte, error) {
		var stderr bytes.Buffer
		cmd := exec.CommandContext(ctx, name, args...)
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if err != nil {
			return out, fmt.Errorf("%s %s: %w: %s", name, strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
		}
		return out, nil
	})
}

// Run implements Runner.
func (r ExecRunner) Run(ctx context.Context, timeout time.Duration, name string, env []string, args ...string) ([]byte, error) {
	return runWithRetry(ctx, timeout, r.attempts(), r.backoffBase(), r.backoffMax(), name+" "+strings.Join(args, " "), func(ctx context.Context) ([]byte, error) {
		cmd := exec.CommandContext(ctx, name, args...)
		if len(env) > 0 {
			cmd.Env = append(os.Environ(), env...)
		}
		out, err := cmd.CombinedOutput()
		if err != nil {
			return out, fmt.Errorf("%s %s: %w: %s", name, strings.Join(args, " "), err, strings.TrimSpace(string(out)))
		}
		return out, nil
	})
}

// runWithRetry runs fn up to attempts times, bounding each attempt with
// timeout and sleeping with exponential backoff between failures. A cancelled
// parent context stops the retry loop immediately.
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
		if ctx.Err() != nil || attempt == attempts {
			break
		}
		slog.Warn("external command failed; retrying",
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

// Result is the outcome of one planned target. Source is the source-relative
// path and SourceName the configured source it came from.
type Result struct {
	Container  string `json:"container"`
	Object     string `json:"object"`
	Source     string `json:"source"`
	SourceName string `json:"source_name,omitempty"`
	Kind       string `json:"kind"`
	Status     string `json:"status"` // planned, existing, uploaded, skipped, failed, aborted
	Error      string `json:"error,omitempty"`
}

// SourceSummary reports the per-source counts of one run.
type SourceSummary struct {
	Name     string `json:"name"`
	Layout   string `json:"layout"`
	Listed   int    `json:"listed"`
	Selected int    `json:"selected"`
	Targets  int    `json:"targets"`
	Planned  int    `json:"planned"`
	Existing int    `json:"existing"`
	Uploaded int    `json:"uploaded"`
	Skipped  int    `json:"skipped"`
	Failed   int    `json:"failed"`
	Aborted  int    `json:"aborted"`
}

// Result statuses.
const (
	statusExisting = "existing"
	statusUploaded = "uploaded"
	statusSkipped  = "skipped"
	statusFailed   = "failed"
	statusAborted  = "aborted"
)

// Summary reports what one sync run did.
type Summary struct {
	Listed   int             `json:"listed"`
	Selected int             `json:"selected"`
	Targets  int             `json:"targets"`
	Planned  int             `json:"planned"`
	Existing int             `json:"existing"`
	Uploaded int             `json:"uploaded"`
	Skipped  int             `json:"skipped"`
	Failed   int             `json:"failed"`
	Aborted  int             `json:"aborted"`
	DryRun   bool            `json:"dry_run"`
	Error    string          `json:"error,omitempty"`
	Issues   []string        `json:"issues,omitempty"`
	Sources  []SourceSummary `json:"sources,omitempty"`
	Results  []Result        `json:"results,omitempty"`
}

// Syncer runs the add-only cdimage mirror.
type Syncer struct {
	Config  Config
	Storage storage.Storage
	Index   *index.Index
	Runner  Runner
	Client  *http.Client
	Logger  *slog.Logger

	// DownloadAttempts caps how many times one source download is tried. Zero
	// uses the default.
	DownloadAttempts int
	// DownloadBackoffBase is the wait before the first download retry; it
	// doubles after each failure. Zero uses the default.
	DownloadBackoffBase time.Duration
	// DownloadBackoffMax caps the wait between download attempts. Zero uses
	// the default.
	DownloadBackoffMax time.Duration
	// DownloadIdleTimeout aborts a download attempt that receives no data for
	// this long. It bounds stalled connections without imposing an overall
	// deadline on large transfers. Zero uses the default.
	DownloadIdleTimeout time.Duration

	downloadsMu sync.Mutex
	downloads   map[string]*download
	sources     map[string]Source
}

// download is one source file staged in the work directory. refs counts the
// callers currently using the file; the staging copy is removed when the last
// reference is released, so the disk only holds what is in flight.
type download struct {
	mu   sync.Mutex
	path string
	err  error
	refs int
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
	isoUnits   []isoUnit
	sizeByKey  map[string]int64
	serials    map[string]images.Serial
	sumsSource map[string]SourceFile // source-qualified directory -> SHA256SUMS
	gpgSource  map[string]SourceFile // source-qualified directory -> SHA256SUMS.gpg
	files      map[string]SourceFile // source key -> selected file
	translator *Translator
}

// isoUnit is an ISO plus the companion files that inherit its serial. The ISO
// bytes are downloaded when the unit runs, not while the plan is built, so the
// work directory only stages the ISOs currently being uploaded.
type isoUnit struct {
	primary    SourceFile
	companions []SourceFile
}

// Run performs one complete sync pass.
func (s *Syncer) Run(ctx context.Context) (Summary, error) {
	s.Config.normalize()
	if len(s.Config.Sources) == 0 {
		return Summary{DryRun: s.Config.DryRun}, fmt.Errorf("no sources configured")
	}
	s.sources = make(map[string]Source, len(s.Config.Sources))
	for _, src := range s.Config.Sources {
		s.sources[src.Name] = src
	}
	s.downloadsMu.Lock()
	s.downloads = make(map[string]*download)
	s.downloadsMu.Unlock()
	summary := Summary{DryRun: s.Config.DryRun}
	var issues []error

	s.logger().Info("starting cdimage sync",
		"sources", len(s.Config.Sources),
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
	s.logger().Info("inventoried cdimage sources", "listed", summary.Listed, "selected", len(selected))
	summary.Issues = issueMessages(issues)

	catalog, err := s.loadCatalog(ctx)
	if err != nil {
		return summary, err
	}
	// Planning de-duplicates primary artifacts across sources and shapes before
	// serial assignment, then resolves non-ISO serials from the listing. ISO
	// serials are read during the upload pass, where each ISO is uploaded before
	// the next batch is staged.
	s.logger().Info("resolving serials and planning targets", "files", len(selected))
	prep, prepareIssues := s.prepare(selected, catalog)
	issues = append(issues, prepareIssues...)
	summary.Issues = issueMessages(issues)
	summary.Selected = len(prep.files)
	summary.Targets = len(prep.targets)
	summary.Sources = s.sourceSummaries(files, prep)
	s.logger().Info("translated cdimage targets",
		"sources", len(s.Config.Sources),
		"selected", summary.Selected,
		"targets", summary.Targets,
		"iso_units", len(prep.isoUnits),
		"issues", len(issues),
		"dry_run", s.Config.DryRun,
	)

	if s.Config.DryRun {
		for _, target := range prep.targets {
			summary.Results = append(summary.Results, resultFor(target, "planned", nil))
		}
		s.countResults(&summary)
		return summary, issuesError(issues)
	}

	if err := os.MkdirAll(s.Config.WorkDir, 0o755); err != nil {
		return summary, fmt.Errorf("create work dir: %w", err)
	}
	s.logger().Info("starting upload pass", "targets", len(prep.targets), "iso_units", len(prep.isoUnits))
	results := s.execute(ctx, prep)
	// ISO units are resolved and uploaded one batch at a time: each source is
	// staged only until its objects are uploaded, then removed from the cache.
	isoResults, isoTargets, isoIssues := s.executeISOs(ctx, prep)
	results = append(results, isoResults...)
	prep.targets = append(prep.targets, isoTargets...)
	issues = append(issues, isoIssues...)
	summary.Targets = len(prep.targets)
	summary.Issues = issueMessages(issues)
	summary.Results = results
	s.countResults(&summary)
	s.logger().Info("cdimage upload pass complete",
		"existing", summary.Existing,
		"uploaded", summary.Uploaded,
		"skipped", summary.Skipped,
		"failed", summary.Failed,
		"aborted", summary.Aborted,
	)
	if summary.Failed > 0 || summary.Aborted > 0 {
		return summary, fmt.Errorf("%d target(s) failed, %d aborted", summary.Failed, summary.Aborted)
	}

	if s.Config.Verify {
		if err := s.verify(ctx, prep, results); err != nil {
			return summary, err
		}
	}
	// Every staged source is normally released as soon as its objects are
	// uploaded. This is a final safety net for anything left behind.
	s.logger().Info("removing staged downloads")
	if err := os.RemoveAll(filepath.Join(s.Config.WorkDir, "downloads")); err != nil {
		return summary, fmt.Errorf("clean work dir: %w", err)
	}
	if len(issues) > 0 {
		return summary, issuesError(issues)
	}
	return summary, nil
}

// inventory runs the rsync listing of every source tree, resolves file
// symlinks, and stamps each entry with its source identity. Malformed listing
// lines and dangling symlinks are returned as issues so the caller can report
// them all while still using the entries that parsed.
func (s *Syncer) inventory(ctx context.Context) ([]SourceFile, []error, error) {
	var all []SourceFile
	var issues []error
	for order, src := range s.Config.Sources {
		s.logger().Info("running rsync inventory", "source", src.Name, "layout", src.Layout, "url", src.RsyncURL)
		out, err := s.Runner.Output(ctx, rsyncListTimeout, s.Config.Rsync, "-rl", "--list-only", "--no-motd", src.RsyncURL)
		if err != nil {
			return nil, nil, fmt.Errorf("%s: rsync inventory: %w", src.Name, err)
		}
		files, parseIssues := ParseListing(bytes.NewReader(out))
		for i, issue := range parseIssues {
			parseIssues[i] = fmt.Errorf("%s: parse rsync inventory: %w", src.Name, issue)
		}
		for i := range files {
			files[i].Source = src.Name
			files[i].Layout = src.Layout
			files[i].SourceOrder = order
		}
		files, linkIssues := ResolveLinks(files)
		for _, issue := range linkIssues {
			issues = append(issues, fmt.Errorf("%s: %w", src.Name, issue))
		}
		issues = append(issues, parseIssues...)
		all = append(all, files...)
		s.logger().Info("inventoried source", "source", src.Name, "listed", len(files), "issues", len(parseIssues)+len(linkIssues))
	}
	return all, issues, nil
}

// filter applies the per-source and global include/exclude globs and debugging
// limits on top of the built-in released-only selection. The limit applies
// globally, after every source has been selected.
func (s *Syncer) filter(files []SourceFile) []SourceFile {
	out := make([]SourceFile, 0, len(files))
	for _, file := range files {
		src := s.sources[file.Source]
		if s.Config.Filter != "" && !strings.Contains(file.Path, s.Config.Filter) {
			continue
		}
		if len(src.Include) > 0 && !matchAny(src.Include, file.Path) {
			continue
		}
		if matchAny(src.Exclude, file.Path) {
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

// prepare resolves serials and translates the selected source files. Primary
// artifacts are de-duplicated across sources and path shapes before serial
// assignment. Files that cannot be translated are reported as issues and
// skipped; the remaining files are still planned.
func (s *Syncer) prepare(files []SourceFile, catalog *images.Catalog) (prepared, []error) {
	translator := NewTranslator(catalog)
	translator.logger = s.logger()
	translator.Learn(files)
	files = translator.Deduplicate(files)
	p := prepared{
		sizeByKey:  make(map[string]int64),
		serials:    make(map[string]images.Serial),
		sumsSource: make(map[string]SourceFile),
		gpgSource:  make(map[string]SourceFile),
		files:      make(map[string]SourceFile),
		translator: translator,
	}
	var issues []error
	for _, file := range files {
		p.sizeByKey[file.key()] = file.Size
		p.files[file.key()] = file
		dir := sourceKey(file.Source, dirName(file.Path))
		switch baseName(file.Path) {
		case "SHA256SUMS":
			p.sumsSource[dir] = file
		case "SHA256SUMS.gpg":
			p.gpgSource[dir] = file
		}
	}

	serials, errs := translator.MTimeSerials(files)
	issues = append(issues, errs...)
	p.serials = serials

	if s.Config.DryRun {
		// Dry-run must not download, so it reports the best-effort mtime plan
		// for ISOs instead of their authoritative .disk/info serials.
		targets, errs := translator.Plan(files, serials)
		issues = append(issues, errs...)
		p.targets = targets
		return p, dedupeIssues(issues)
	}

	// Reserve ISO primaries for the streaming pass. Their targets cannot be
	// built until the ISO has been downloaded and its serial read, so keeping
	// them out of the static plan is what bounds the staging directory.
	units := make(map[string]*isoUnit)
	var isoOrder []string
	for _, file := range files {
		if IsChecksum(file.Path) {
			continue
		}
		c, err := translator.candidate(file)
		if err != nil || !c.primary || c.Extension != ".iso" {
			// Plan reports translation issues for whatever stays in planFiles.
			continue
		}
		units[file.key()] = &isoUnit{primary: file}
		isoOrder = append(isoOrder, file.key())
	}

	planFiles := make([]SourceFile, 0, len(files))
	for _, file := range files {
		if _, ok := units[file.key()]; ok {
			continue
		}
		if base, companion := translator.companionBase(file); companion {
			if u, ok := units[base]; ok {
				u.companions = append(u.companions, file)
				continue
			}
		}
		planFiles = append(planFiles, file)
	}

	// Keep the ISO units deterministic so results and logs are reproducible.
	sort.Strings(isoOrder)
	p.isoUnits = make([]isoUnit, 0, len(isoOrder))
	for _, key := range isoOrder {
		p.isoUnits = append(p.isoUnits, *units[key])
	}

	targets, errs := translator.Plan(planFiles, serials)
	issues = append(issues, errs...)
	p.targets = targets
	return p, dedupeIssues(issues)
}

// countResults fills the aggregate and per-source status counts from the
// results.
func (s *Syncer) countResults(summary *Summary) {
	bySource := make(map[string]*SourceSummary, len(summary.Sources))
	for i := range summary.Sources {
		bySource[summary.Sources[i].Name] = &summary.Sources[i]
	}
	for _, result := range summary.Results {
		switch result.Status {
		case statusExisting:
			summary.Existing++
		case statusUploaded:
			summary.Uploaded++
		case statusSkipped:
			summary.Skipped++
		case statusFailed:
			summary.Failed++
		case statusAborted:
			summary.Aborted++
		case "planned":
			summary.Planned++
		}
		src := bySource[result.SourceName]
		if src == nil {
			continue
		}
		src.Targets++
		switch result.Status {
		case statusExisting:
			src.Existing++
		case statusUploaded:
			src.Uploaded++
		case statusSkipped:
			src.Skipped++
		case statusFailed:
			src.Failed++
		case statusAborted:
			src.Aborted++
		case "planned":
			src.Planned++
		}
	}
}

// sourceSummaries returns the per-source listed/selected/target counts in
// configured order.
func (s *Syncer) sourceSummaries(files []SourceFile, p prepared) []SourceSummary {
	summaries := make([]SourceSummary, len(s.Config.Sources))
	index := make(map[string]*SourceSummary, len(summaries))
	for i, src := range s.Config.Sources {
		summaries[i] = SourceSummary{Name: src.Name, Layout: src.Layout}
		index[src.Name] = &summaries[i]
	}
	for _, file := range files {
		if src := index[file.Source]; src != nil {
			src.Listed++
		}
	}
	for _, file := range p.files {
		if src := index[file.Source]; src != nil {
			src.Selected++
		}
	}
	return summaries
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

// readISOSerial reads an ISO's serial from .disk/info with bsdtar.
func (s *Syncer) readISOSerial(ctx context.Context, file SourceFile, local string) (images.Serial, error) {
	info, err := s.Runner.Output(ctx, bsdtarTimeout, s.Config.Bsdtar, "-x", "-f", local, "-O", "./.disk/info")
	if err != nil {
		return images.Serial{}, fmt.Errorf("%s: read .disk/info: %w", file.Path, err)
	}
	serial, err := ParseDiskInfo(info)
	if err != nil {
		return images.Serial{}, fmt.Errorf("%s: %w", file.Path, err)
	}
	return serial, nil
}

// aborted reports whether err was caused by the run's context being cancelled.
func aborted(ctx context.Context, err error) bool {
	if err == nil {
		return false
	}
	return ctx.Err() != nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}

// resultStatus keeps cancellation errors out of the failed category.
func resultStatus(ctx context.Context, status string, err error) string {
	if aborted(ctx, err) {
		return statusAborted
	}
	return status
}

// abortedISOUnitResults reports a unit that was not processed because the run
// was cancelled. Its build ID is unknown until the ISO serial is read, so the
// results only carry the source paths.
func abortedISOUnitResults(unit isoUnit, err error) []Result {
	reason := ""
	if err != nil {
		reason = err.Error()
	}
	results := []Result{{
		Source:     unit.primary.Path,
		SourceName: unit.primary.Source,
		Kind:       KindArtifact.String(),
		Status:     statusAborted,
		Error:      reason,
	}}
	for _, file := range unit.companions {
		results = append(results, Result{
			Source:     file.Path,
			SourceName: file.Source,
			Kind:       KindCompanion.String(),
			Status:     statusAborted,
			Error:      reason,
		})
	}
	return results
}

// execute applies the add-only gate, downloads missing bytes and uploads them.
// Images are uploaded first; companions and their per-artifact checksums are
// only considered once every image has been settled, so they can never be
// uploaded for an image that failed or is missing.
func (s *Syncer) execute(ctx context.Context, p prepared) []Result {
	results := make([]Result, len(p.targets))
	sem := make(chan struct{}, s.Config.Concurrency)

	artifactBySource := make(map[string]int)
	artifactByObject := make(map[string]int)
	var artifacts, dependents []int
	for i, target := range p.targets {
		switch target.Kind {
		case KindArtifact:
			artifacts = append(artifacts, i)
			artifactBySource[sourceKey(target.SourceName, target.Source)] = i
			artifactByObject[objectKey(target.Container, target.Object)] = i
		case KindCompanion, KindChecksum, KindMetadata:
			dependents = append(dependents, i)
		default:
			artifacts = append(artifacts, i)
		}
	}

	apply := func(indices []int, run func(Target) (string, error)) {
		var wg sync.WaitGroup
		for _, i := range indices {
			i := i
			target := p.targets[i]
			wg.Add(1)
			go func() {
				defer wg.Done()
				select {
				case sem <- struct{}{}:
				case <-ctx.Done():
					results[i] = resultFor(target, statusAborted, ctx.Err())
					return
				}
				defer func() { <-sem }()
				status, err := run(target)
				status = resultStatus(ctx, status, err)
				results[i] = resultFor(target, status, err)
				if status == statusFailed {
					s.logger().Warn("target failed",
						"container", target.Container,
						"object", target.Object,
						"source", target.Source,
						"source_name", target.SourceName,
						"err", err,
					)
				}
			}()
		}
		wg.Wait()
	}

	apply(artifacts, func(target Target) (string, error) {
		return s.apply(ctx, p, target)
	})
	apply(dependents, func(target Target) (string, error) {
		switch target.Kind {
		case KindCompanion:
			return s.applyCompanion(ctx, p, results, artifactBySource, target)
		case KindChecksum:
			return s.applyChecksum(ctx, p, results, artifactByObject, target)
		case KindMetadata:
			return s.applyMetadata(ctx, p, results, artifactByObject, target)
		default:
			return s.apply(ctx, p, target)
		}
	})
	return results
}

// applyCompanion uploads a companion only after confirming that the image it
// accompanies is present. An image that failed to upload, or that was never
// planned, must not leave orphan companions behind.
func (s *Syncer) applyCompanion(ctx context.Context, p prepared, results []Result, artifactBySource map[string]int, target Target) (string, error) {
	file := SourceFile{Source: target.SourceName, Layout: target.Layout, Path: target.Source}
	base, ok := p.translator.companionBase(file)
	if !ok {
		err := fmt.Errorf("%s: no primary image resolved", target.Source)
		s.logSkippedCompanion(target, "", err.Error())
		return statusSkipped, err
	}

	if i, ok := artifactBySource[base]; ok {
		switch results[i].Status {
		case statusExisting, statusUploaded:
		case statusAborted:
			return statusAborted, fmt.Errorf("primary image %s was aborted", base)
		default:
			err := fmt.Errorf("primary image %s was not uploaded", base)
			s.logSkippedCompanion(target, base, err.Error())
			return statusSkipped, err
		}
	}

	// The image may exist even when its source was not part of this plan (for
	// example when another source produced the same canonical object). The
	// store is authoritative.
	baseFile, ok := p.files[base]
	if !ok {
		baseFile = SourceFile{Source: target.SourceName, Layout: target.Layout, Path: basePathFromKey(base)}
	}
	primary, err := p.translator.Translate(baseFile, SourceMeta{Serial: target.Serial})
	if err != nil {
		s.logSkippedCompanion(target, base, err.Error())
		return statusSkipped, err
	}
	exists, err := s.targetExists(ctx, primary)
	if err != nil {
		return statusFailed, err
	}
	if !exists {
		err := fmt.Errorf("primary image %s is missing from storage", base)
		s.logSkippedCompanion(target, base, err.Error())
		return statusSkipped, err
	}
	return s.apply(ctx, p, target)
}

// basePathFromKey recovers the path from a source key when the base file is
// not part of the current plan.
func basePathFromKey(key string) string {
	if i := strings.IndexByte(key, '\x00'); i >= 0 {
		return key[i+1:]
	}
	return key
}

// logSkippedCompanion records why a companion was not uploaded.
func (s *Syncer) logSkippedCompanion(target Target, primary, reason string) {
	s.logger().Warn("skipping companion of unavailable image",
		"container", target.Container,
		"object", target.Object,
		"source", target.Source,
		"source_name", target.SourceName,
		"primary", primary,
		"reason", reason,
	)
}

// applyChecksum uploads a per-artifact checksum only after confirming that the
// image it describes is present.
func (s *Syncer) applyChecksum(ctx context.Context, p prepared, results []Result, artifactByObject map[string]int, target Target) (string, error) {
	imageObject, ok := checksumImageObject(target.Object)
	if !ok {
		err := fmt.Errorf("%s: no image object for checksum", target.Object)
		s.logSkippedChecksum(target, "", err.Error())
		return statusSkipped, err
	}

	if i, ok := artifactByObject[objectKey(target.Container, imageObject)]; ok {
		switch results[i].Status {
		case statusExisting, statusUploaded:
		case statusAborted:
			return statusAborted, fmt.Errorf("image %s was aborted", imageObject)
		default:
			err := fmt.Errorf("image %s was not uploaded", imageObject)
			s.logSkippedChecksum(target, imageObject, err.Error())
			return statusSkipped, err
		}
	}

	// The image may exist even when its source was not part of this plan (for
	// example when another source produced the same canonical object). The
	// store is authoritative.
	image := Target{Container: target.Container, Object: imageObject}
	exists, err := s.targetExists(ctx, image)
	if err != nil {
		return statusFailed, err
	}
	if !exists {
		err := fmt.Errorf("image %s is missing from storage", imageObject)
		s.logSkippedChecksum(target, imageObject, err.Error())
		return statusSkipped, err
	}
	return s.apply(ctx, p, target)
}

// logSkippedChecksum records why a per-artifact checksum was not uploaded.
func (s *Syncer) logSkippedChecksum(target Target, image, reason string) {
	s.logger().Warn("skipping checksum of unavailable image",
		"container", target.Container,
		"object", target.Object,
		"source", target.Source,
		"source_name", target.SourceName,
		"image", image,
		"reason", reason,
	)
}

// applyMetadata generates and uploads an image's metadata companion only once
// the image it describes is present. Like checksums, the metadata is never
// uploaded for an image that failed or is missing.
func (s *Syncer) applyMetadata(ctx context.Context, p prepared, results []Result, artifactByObject map[string]int, target Target) (string, error) {
	imageObject, ok := metadataImageObject(target.Object)
	if !ok {
		err := fmt.Errorf("%s: no image object for metadata", target.Object)
		s.logSkippedMetadata(target, "", err.Error())
		return statusSkipped, err
	}

	if i, ok := artifactByObject[objectKey(target.Container, imageObject)]; ok {
		switch results[i].Status {
		case statusExisting, statusUploaded:
		case statusAborted:
			return statusAborted, fmt.Errorf("image %s was aborted", imageObject)
		default:
			err := fmt.Errorf("image %s was not uploaded", imageObject)
			s.logSkippedMetadata(target, imageObject, err.Error())
			return statusSkipped, err
		}
	}

	// The image may exist even when its source was not part of this plan (for
	// example when another source produced the same canonical object). The
	// store is authoritative.
	image := Target{Container: target.Container, Object: imageObject}
	exists, err := s.targetExists(ctx, image)
	if err != nil {
		return statusFailed, err
	}
	if !exists {
		err := fmt.Errorf("image %s is missing from storage", imageObject)
		s.logSkippedMetadata(target, imageObject, err.Error())
		return statusSkipped, err
	}
	return s.uploadMetadata(ctx, p, target)
}

// logSkippedMetadata records why a metadata companion was not uploaded.
func (s *Syncer) logSkippedMetadata(target Target, image, reason string) {
	s.logger().Warn("skipping metadata of unavailable image",
		"container", target.Container,
		"object", target.Object,
		"source", target.Source,
		"source_name", target.SourceName,
		"image", image,
		"reason", reason,
	)
}

// uploadMetadata renders an image's metadata companion and uploads it.
func (s *Syncer) uploadMetadata(ctx context.Context, p prepared, target Target) (string, error) {
	imageObject, ok := metadataImageObject(target.Object)
	if !ok {
		return statusFailed, fmt.Errorf("%s: no image object for metadata", target.Object)
	}
	file, ok := p.files[sourceKey(target.SourceName, target.Source)]
	if !ok {
		return statusFailed, fmt.Errorf("%s: no source metadata for image", target.Source)
	}
	image := Target{Container: target.Container, Object: imageObject, Release: target.Release, Serial: target.Serial}
	eol, err := readEOLDates(ubuntuDistroInfoPath)
	if err != nil {
		return statusFailed, fmt.Errorf("read distro-info: %w", err)
	}
	data, err := renderImageMetadata(image, file.MTime, time.Now(), eol)
	if err != nil {
		return statusFailed, err
	}
	return s.uploadGenerated(ctx, target, data)
}

// uploadGenerated writes generated bytes to a temporary file and uploads it as
// target. It applies the same add-only gate as source artifacts.
func (s *Syncer) uploadGenerated(ctx context.Context, target Target, data []byte) (string, error) {
	if exists, err := s.targetExists(ctx, target); err != nil {
		return statusFailed, err
	} else if exists {
		s.logger().Debug("target already present", "container", target.Container, "object", target.Object)
		return statusExisting, nil
	}
	if err := os.MkdirAll(s.Config.WorkDir, 0o755); err != nil {
		return statusFailed, err
	}
	f, err := os.CreateTemp(s.Config.WorkDir, ".metadata-*.json")
	if err != nil {
		return statusFailed, err
	}
	local := f.Name()
	defer os.Remove(local)
	if _, err := f.Write(data); err != nil {
		f.Close()
		return statusFailed, err
	}
	if err := f.Close(); err != nil {
		return statusFailed, err
	}
	if err := s.upload(ctx, target, local); err != nil {
		return statusFailed, err
	}
	return statusUploaded, nil
}

func objectKey(container, object string) string {
	return container + "\x00" + object
}

// checksumImageObject returns the canonical image name a per-artifact checksum
// belongs to.
func checksumImageObject(object string) (string, bool) {
	for _, suffix := range []string{".sha256.gpg", ".sha256"} {
		if strings.HasSuffix(object, suffix) {
			return strings.TrimSuffix(object, suffix), true
		}
	}
	return "", false
}

// executeISOs resolves ISO serials and uploads each ISO while it is staged.
// Every unit downloads its primary source, reads the serial, uploads the
// artifact and its companions/checksums, then releases the staging copy. ISO
// bytes therefore never accumulate across the whole run.
func (s *Syncer) executeISOs(ctx context.Context, p prepared) ([]Result, []Target, []error) {
	if len(p.isoUnits) == 0 {
		return nil, nil, nil
	}
	sem := make(chan struct{}, s.Config.Concurrency)
	var wg sync.WaitGroup
	var mu sync.Mutex
	var results []Result
	var targets []Target
	var issues []error
	for _, unit := range p.isoUnits {
		unit := unit
		wg.Add(1)
		go func() {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				mu.Lock()
				results = append(results, abortedISOUnitResults(unit, ctx.Err())...)
				mu.Unlock()
				return
			}
			defer func() { <-sem }()
			unitResults, unitTargets, unitIssues := s.applyISOUnit(ctx, p, unit)
			mu.Lock()
			results = append(results, unitResults...)
			targets = append(targets, unitTargets...)
			issues = append(issues, unitIssues...)
			mu.Unlock()
		}()
	}
	wg.Wait()
	return results, targets, issues
}

func (s *Syncer) applyISOUnit(ctx context.Context, p prepared, unit isoUnit) ([]Result, []Target, []error) {
	if ctx.Err() != nil {
		return abortedISOUnitResults(unit, ctx.Err()), nil, nil
	}
	s.logger().Info("downloading ISO for serial and upload", "source", unit.primary.Source, "path", unit.primary.Path, "size", unit.primary.Size)
	local, err := s.download(ctx, unit.primary.Source, unit.primary.Path)
	if err != nil {
		if aborted(ctx, err) {
			return abortedISOUnitResults(unit, err), nil, nil
		}
		return nil, nil, []error{fmt.Errorf("%s: %w", unit.primary.Path, err)}
	}
	serial, err := s.readISOSerial(ctx, unit.primary, local)
	if err != nil {
		// Many historical images have no usable .disk/info. Fall back to the
		// precomputed mtime serial rather than dropping the artifact.
		fallback, ok := p.serials[unit.primary.key()]
		if !ok || fallback.IsZero() {
			s.release(unit.primary.Source, unit.primary.Path)
			if aborted(ctx, err) {
				return abortedISOUnitResults(unit, err), nil, nil
			}
			return nil, nil, []error{err}
		}
		s.logger().Warn("falling back to mtime serial for ISO",
			"source", unit.primary.Source,
			"path", unit.primary.Path,
			"serial", fallback.String(),
			"err", err,
		)
		serial = fallback
	}
	primary, err := p.translator.Translate(unit.primary, SourceMeta{Serial: serial})
	if err != nil {
		s.release(unit.primary.Source, unit.primary.Path)
		return nil, nil, []error{err}
	}

	var results []Result
	var targets []Target
	var issues []error
	record := func(target Target, status string, err error) {
		status = resultStatus(ctx, status, err)
		targets = append(targets, target)
		results = append(results, resultFor(target, status, err))
		if status == statusFailed {
			s.logger().Warn("target failed",
				"container", target.Container,
				"object", target.Object,
				"source", target.Source,
				"source_name", target.SourceName,
				"err", err,
			)
		}
	}

	// Upload the ISO first and release its staging copy immediately. The
	// companion, metadata and checksum targets below only need the resolved
	// serial.
	status, err := s.applyLocal(ctx, p, primary, local)
	s.release(unit.primary.Source, unit.primary.Path)
	record(primary, status, err)

	// Companions and metadata are only meaningful next to a present image. If
	// the ISO did not make it into the store, skip them instead of leaving
	// orphans behind.
	primaryAvailable := status == statusExisting || status == statusUploaded

	metadata := metadataTarget(primary)
	if primaryAvailable {
		metadataStatus, metadataErr := s.uploadMetadata(ctx, p, metadata)
		record(metadata, metadataStatus, metadataErr)
	} else {
		metadataStatus := statusSkipped
		if status == statusAborted {
			metadataStatus = statusAborted
		}
		err := fmt.Errorf("primary image %s was not uploaded", unit.primary.Path)
		s.logSkippedMetadata(metadata, primary.Object, err.Error())
		record(metadata, metadataStatus, err)
	}
	for _, file := range unit.companions {
		companion, err := p.translator.Translate(file, SourceMeta{Serial: serial})
		if err != nil {
			issues = append(issues, err)
			continue
		}
		if !primaryAvailable {
			companionStatus := statusSkipped
			if status == statusAborted {
				companionStatus = statusAborted
			}
			err := fmt.Errorf("primary image %s was not uploaded", unit.primary.Path)
			s.logSkippedCompanion(companion, unit.primary.Path, err.Error())
			record(companion, companionStatus, err)
			continue
		}
		status, err := s.apply(ctx, p, companion)
		record(companion, status, err)
	}

	for _, target := range checksumTargetsFor(primary, p) {
		if !primaryAvailable {
			checksumStatus := statusSkipped
			if status == statusAborted {
				checksumStatus = statusAborted
			}
			err := fmt.Errorf("primary image %s was not uploaded", unit.primary.Path)
			s.logSkippedChecksum(target, primary.Object, err.Error())
			record(target, checksumStatus, err)
			continue
		}
		status, err := s.apply(ctx, p, target)
		record(target, status, err)
	}
	return results, targets, issues
}

// checksumTargetsFor expands a directory's SHA256SUMS sources under one
// artifact's canonical name, mirroring Translator.Plan.
func checksumTargetsFor(artifact Target, p prepared) []Target {
	if artifact.Kind != KindArtifact {
		return nil
	}
	dir := sourceKey(artifact.SourceName, dirName(artifact.Source))
	var targets []Target
	if source, ok := p.sumsSource[dir]; ok {
		targets = append(targets, checksumTarget(artifact, source.Path, ".sha256"))
	}
	if source, ok := p.gpgSource[dir]; ok {
		targets = append(targets, checksumTarget(artifact, source.Path, ".sha256.gpg"))
	}
	return targets
}

func (s *Syncer) apply(ctx context.Context, p prepared, target Target) (string, error) {
	if exists, err := s.targetExists(ctx, target); err != nil {
		return "failed", err
	} else if exists {
		s.logger().Debug("target already present", "container", target.Container, "object", target.Object)
		return "existing", nil
	}

	local, err := s.download(ctx, target.SourceName, target.Source)
	if err != nil {
		return "failed", err
	}
	defer s.release(target.SourceName, target.Source)
	return s.applyLocal(ctx, p, target, local)
}

// applyLocal uploads an already staged source.
func (s *Syncer) applyLocal(ctx context.Context, p prepared, target Target, local string) (string, error) {
	if exists, err := s.targetExists(ctx, target); err != nil {
		return "failed", err
	} else if exists {
		s.logger().Debug("target already present", "container", target.Container, "object", target.Object)
		return "existing", nil
	}
	if err := s.validate(ctx, p, target, local); err != nil {
		return "failed", err
	}
	if err := s.upload(ctx, target, local); err != nil {
		return "failed", err
	}
	return "uploaded", nil
}

func (s *Syncer) targetExists(ctx context.Context, target Target) (bool, error) {
	_, ok, err := s.Storage.Stat(ctx, target.Container, target.Object)
	if err != nil {
		return false, err
	}
	return ok, nil
}

// validate checks size and, where the source SHA256SUMS lists the file, its
// digest. Files absent from SHA256SUMS (optional companions) are not errors.
func (s *Syncer) validate(ctx context.Context, p prepared, target Target, local string) error {
	if size, ok := p.sizeByKey[sourceKey(target.SourceName, target.Source)]; ok {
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
	dir := sourceKey(target.SourceName, dirName(target.Source))
	sumsSource, ok := p.sumsSource[dir]
	if !ok {
		return nil
	}
	sums, err := s.parseSums(ctx, sumsSource.Source, sumsSource.Path)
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

func (s *Syncer) parseSums(ctx context.Context, sourceName, source string) (map[string]string, error) {
	local, err := s.download(ctx, sourceName, source)
	if err != nil {
		return nil, err
	}
	defer s.release(sourceName, source)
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
	// The :s3: on-the-fly backend is configured entirely through RcloneEnv.
	// copyto writes to the exact object name rather than a directory, and
	// rclone transparently switches to S3 multipart uploads above the
	// configured cutoff, so large ISOs no longer need separate segment objects.
	remote := ":s3:" + strings.Trim(target.Container+"/"+strings.TrimLeft(target.Object, "/"), "/")
	args := []string{"copyto", local, remote}
	args = append(args, s.Config.RcloneArgs...)
	s.logger().Info("uploading object", "container", target.Container, "object", target.Object, "source", target.Source, "source_name", target.SourceName)
	start := time.Now()
	out, err := s.Runner.Run(ctx, rcloneUploadTimeout, s.Config.Rclone, s.Config.RcloneEnv, args...)
	s.logger().Info("rclone command output",
		"container", target.Container,
		"object", target.Object,
		"output", strings.TrimSpace(string(out)),
	)
	if err != nil {
		return fmt.Errorf("upload %s/%s: %w", target.Container, target.Object, err)
	}
	s.logger().Info("uploaded object",
		"container", target.Container,
		"object", target.Object,
		"duration", time.Since(start),
	)
	return nil
}

// download stages a source path in the work directory and returns the local
// path. Concurrent callers share one transfer; each must release the source
// when done so the staging copy is removed as soon as the last user finishes.
// The download cache is keyed by source identity so equal relative paths from
// different sources cannot collide.
func (s *Syncer) download(ctx context.Context, sourceName, source string) (string, error) {
	if !fs.ValidPath(source) {
		return "", fmt.Errorf("invalid source path %q", source)
	}
	key := sourceKey(sourceName, source)

	s.downloadsMu.Lock()
	if s.downloads == nil {
		s.downloads = make(map[string]*download)
	}
	d := s.downloads[key]
	if d == nil {
		d = &download{}
		s.downloads[key] = d
	}
	d.refs++
	s.downloadsMu.Unlock()

	d.mu.Lock()
	if d.path == "" && d.err == nil {
		d.path, d.err = s.fetch(ctx, sourceName, source)
	}
	local, err := d.path, d.err
	d.mu.Unlock()
	if err != nil {
		s.release(sourceName, source)
		return "", err
	}
	return local, nil
}

// release drops one reference to a staged source. The last reference removes
// the file from the work directory.
func (s *Syncer) release(sourceName, source string) {
	key := sourceKey(sourceName, source)
	s.downloadsMu.Lock()
	defer s.downloadsMu.Unlock()
	d := s.downloads[key]
	if d == nil {
		return
	}
	d.refs--
	if d.refs > 0 {
		return
	}
	delete(s.downloads, key)
	if d.path != "" {
		if err := os.Remove(d.path); err != nil && !os.IsNotExist(err) {
			s.logger().Warn("remove staged source", "source", source, "source_name", sourceName, "err", err)
		}
	}
}

// fetch transfers one source file over HTTP into the work directory. It is
// only called while the download entry is locked, so a source is transferred
// at most once per run even when several targets need it. Transient failures are
// retried with backoff, and an attempt that stops receiving data is abandoned,
// so a stalled server cannot block the pass forever.
func (s *Syncer) fetch(ctx context.Context, sourceName, source string) (string, error) {
	dir := filepath.Join(s.Config.WorkDir, "downloads")
	if sourceName != "" {
		dir = filepath.Join(dir, sourceName)
	}
	local := filepath.Join(dir, filepath.FromSlash(source))
	if err := os.MkdirAll(filepath.Dir(local), 0o755); err != nil {
		return "", err
	}

	src, ok := s.sources[sourceName]
	if !ok {
		return "", fmt.Errorf("unknown source %q", sourceName)
	}
	base, err := url.Parse(strings.TrimRight(src.HTTPURL, "/"))
	if err != nil || !base.IsAbs() {
		return "", fmt.Errorf("invalid http_url %q for source %q", src.HTTPURL, sourceName)
	}
	u := *base
	u.Path = strings.TrimRight(u.Path, "/") + "/" + escapePath(source)

	attempts := s.downloadAttemptLimit()
	backoff := s.downloadBackoffBase()
	var lastErr error
	for attempt := 1; attempt <= attempts; attempt++ {
		lastErr = s.fetchOnce(ctx, sourceName, source, u.String(), local)
		if lastErr == nil {
			return local, nil
		}
		if ctx.Err() != nil || !retryableDownload(lastErr) {
			return "", lastErr
		}
		if attempt == attempts {
			break
		}
		s.logger().Warn("download failed; retrying",
			"source", source,
			"source_name", sourceName,
			"attempt", attempt,
			"attempts", attempts,
			"backoff", backoff,
			"err", lastErr,
		)
		select {
		case <-ctx.Done():
			return "", lastErr
		case <-time.After(backoff):
		}
		backoff = min(2*backoff, s.downloadBackoffMax())
	}
	return "", fmt.Errorf("after %d attempt(s): %w", attempts, lastErr)
}

// fetchOnce makes one download attempt. The attempt is cancelled when no data
// arrives for the idle timeout, which unblocks both the request and its body.
func (s *Syncer) fetchOnce(ctx context.Context, sourceName, source, remote, local string) error {
	start := time.Now()
	s.logger().Info("downloading source", "source", source, "source_name", sourceName)

	attemptCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	idle := time.AfterFunc(s.downloadStallTimeout(), cancel)
	defer idle.Stop()

	req, err := http.NewRequestWithContext(attemptCtx, http.MethodGet, remote, nil)
	if err != nil {
		return err
	}
	resp, err := s.client().Do(req)
	if err != nil {
		return s.downloadError(ctx, attemptCtx, source, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return &downloadStatusError{source: source, status: resp.StatusCode, statusText: resp.Status}
	}

	tmp, err := os.CreateTemp(filepath.Dir(local), ".download-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	size, err := io.Copy(tmp, &idleReader{r: resp.Body, timer: idle, timeout: s.downloadStallTimeout()})
	if err != nil {
		tmp.Close()
		return s.downloadError(ctx, attemptCtx, source, err)
	}
	idle.Stop()
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, local); err != nil {
		return err
	}
	s.logger().Info("downloaded source",
		"source", source,
		"source_name", sourceName,
		"bytes", size,
		"duration", time.Since(start),
	)
	return nil
}

// errDownloadStalled marks an attempt abandoned because the server stopped
// sending data. It deliberately does not wrap context.Canceled so a stall is
// reported as a failed target, not as an interrupted run.
var errDownloadStalled = errors.New("download stalled")

// downloadError describes an attempt failure, distinguishing a stalled attempt
// (which is retryable) from a genuinely cancelled run.
func (s *Syncer) downloadError(ctx, attemptCtx context.Context, source string, err error) error {
	if ctx.Err() == nil && attemptCtx.Err() != nil {
		return fmt.Errorf("download %s: %w after %s without data", source, errDownloadStalled, s.downloadStallTimeout())
	}
	return fmt.Errorf("download %s: %w", source, err)
}

// idleReader resets a stall timer whenever data arrives.
type idleReader struct {
	r       io.Reader
	timer   *time.Timer
	timeout time.Duration
}

func (r *idleReader) Read(p []byte) (int, error) {
	n, err := r.r.Read(p)
	if n > 0 {
		r.timer.Reset(r.timeout)
	}
	return n, err
}

// downloadStatusError reports a non-200 HTTP response. Client errors are
// permanent: retrying a missing object only wastes the retry budget.
type downloadStatusError struct {
	source     string
	status     int
	statusText string
}

func (e *downloadStatusError) Error() string {
	return fmt.Sprintf("download %s: HTTP %s", e.source, e.statusText)
}

// retryableDownload reports whether a failed attempt is worth retrying. Every
// transport error (EOF, reset, stalled connection) is transient; only 4xx
// responses are final, apart from the usual timeout and rate-limit statuses.
func retryableDownload(err error) bool {
	var statusErr *downloadStatusError
	if errors.As(err, &statusErr) {
		switch {
		case statusErr.status == http.StatusRequestTimeout, statusErr.status == http.StatusTooManyRequests:
			return true
		case statusErr.status >= 400 && statusErr.status < 500:
			return false
		default:
			return true
		}
	}
	return true
}

func (s *Syncer) downloadAttemptLimit() int {
	if s.DownloadAttempts > 0 {
		return s.DownloadAttempts
	}
	return downloadAttempts
}

func (s *Syncer) downloadBackoffBase() time.Duration {
	if s.DownloadBackoffBase > 0 {
		return s.DownloadBackoffBase
	}
	return downloadBackoffBase
}

func (s *Syncer) downloadBackoffMax() time.Duration {
	if s.DownloadBackoffMax > 0 {
		return s.DownloadBackoffMax
	}
	return downloadBackoffMax
}

func (s *Syncer) downloadStallTimeout() time.Duration {
	if s.DownloadIdleTimeout > 0 {
		return s.DownloadIdleTimeout
	}
	return downloadIdleTimeout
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
	catalog := vfs.NewCatalog(s.Index)
	views := make(map[string]*vfs.View)
	viewFor := func(layout string) *vfs.View {
		if v, ok := views[layout]; ok {
			return v
		}
		v := catalog.View(ctx, s.Storage, targetLayout(layout))
		views[layout] = v
		return v
	}

	type checksumDir struct {
		layout     string
		sourceName string
		dir        string
	}
	var errs []error
	checksums := make(map[checksumDir][]Target)
	for i, target := range p.targets {
		if results[i].Status != statusExisting && results[i].Status != statusUploaded {
			continue
		}
		if _, ok := s.Index.Lookup(target.Container, target.Object); !ok {
			errs = append(errs, fmt.Errorf("%s/%s: object missing from index after upload", target.Container, target.Object))
			continue
		}
		if target.Kind == KindChecksum {
			key := checksumDir{layout: target.Layout, sourceName: target.SourceName, dir: dirName(target.Source)}
			checksums[key] = append(checksums[key], target)
			continue
		}
		if target.Kind == KindMetadata {
			// The index check above is the verification for generated files;
			// the metadata target shares the image's source path, which does
			// not resolve to the metadata object.
			continue
		}
		view := viewFor(target.Layout)
		resolution, ok := view.ResolvePath(target.Source)
		if !ok || resolution.IsLink() || len(resolution.Entries) > 0 {
			errs = append(errs, fmt.Errorf("%s: no canonical object after upload", target.Source))
			continue
		}
		if resolution.Container != target.Container || resolution.Object.Name != target.Object {
			errs = append(errs, fmt.Errorf("%s resolves to %s/%s, want %s/%s", target.Source, resolution.Container, resolution.Object.Name, target.Container, target.Object))
		}
	}
	for key, targets := range checksums {
		view := viewFor(key.layout)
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
			source := folderChecksumPath(key.layout, key.dir, name)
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

// targetLayout maps a source layout onto the vfs layout that verifies it.
func targetLayout(layout string) vfs.Layout {
	switch layout {
	case layoutReleases:
		return vfs.LayoutReleases
	case layoutOldReleases:
		return vfs.LayoutOldReleases
	default:
		return vfs.LayoutCDImage
	}
}

// folderChecksumPath returns the virtual folder-level checksum path for a
// source directory. Only the cdimage tree aliases a dated ubuntu-core build
// directory to its "current" name; the other layouts keep the source directory
// unchanged.
func folderChecksumPath(layout, dir, name string) string {
	if layout == "" || layout == layoutCDImage {
		parts := strings.Split(dir, "/")
		if len(parts) == 4 && parts[0] == "ubuntu-core" && parts[2] == "stable" {
			parts[3] = "current"
			dir = strings.Join(parts, "/")
		}
	}
	return dir + "/" + name
}

func resultFor(target Target, status string, err error) Result {
	result := Result{
		Container:  target.Container,
		Object:     target.Object,
		Source:     target.Source,
		SourceName: target.SourceName,
		Kind:       target.Kind.String(),
		Status:     status,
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
