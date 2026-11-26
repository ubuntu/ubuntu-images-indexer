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
	// SwiftEnv is passed to the swift CLI, typically the OS_* authentication
	// variables from the storage configuration.
	SwiftEnv []string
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
	// Run executes the command with env appended to the inherited environment
	// and returns its combined standard output and standard error. A failure
	// also includes that output in the error.
	Run(ctx context.Context, name string, env []string, args ...string) ([]byte, error)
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
func (ExecRunner) Run(ctx context.Context, name string, env []string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	if len(env) > 0 {
		cmd.Env = append(os.Environ(), env...)
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		return out, fmt.Errorf("%s %s: %w: %s", name, strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return out, nil
}

// Result is the outcome of one planned target.
type Result struct {
	Container string `json:"container"`
	Object    string `json:"object"`
	Source    string `json:"source"`
	Kind      string `json:"kind"`
	Status    string `json:"status"` // planned, existing, uploaded, skipped, failed, aborted
	Error     string `json:"error,omitempty"`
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
	Listed   int      `json:"listed"`
	Selected int      `json:"selected"`
	Targets  int      `json:"targets"`
	Planned  int      `json:"planned"`
	Existing int      `json:"existing"`
	Uploaded int      `json:"uploaded"`
	Skipped  int      `json:"skipped"`
	Failed   int      `json:"failed"`
	Aborted  int      `json:"aborted"`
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
	downloads   map[string]*download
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
	sizeByPath map[string]int64
	sumsSource map[string]string // source directory -> SHA256SUMS path
	gpgSource  map[string]string // source directory -> SHA256SUMS.gpg path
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
	s.downloadsMu.Lock()
	s.downloads = make(map[string]*download)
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
	// Planning resolves non-ISO serials from the listing and leaves ISO serials
	// to the upload pass, where each ISO is read and uploaded before the next
	// batch is staged.
	s.logger().Info("resolving serials and planning targets", "files", len(selected))
	prep, prepareIssues := s.prepare(selected, catalog)
	issues = append(issues, prepareIssues...)
	summary.Issues = issueMessages(issues)
	summary.Targets = len(prep.targets)
	s.logger().Info("translated cdimage targets",
		"targets", summary.Targets,
		"iso_units", len(prep.isoUnits),
		"issues", len(issues),
		"dry_run", s.Config.DryRun,
	)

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
	for _, result := range results {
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
		}
	}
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
func (s *Syncer) prepare(files []SourceFile, catalog *images.Catalog) (prepared, []error) {
	translator := NewTranslator(catalog)
	translator.Learn(files)
	p := prepared{
		sizeByPath: make(map[string]int64),
		sumsSource: make(map[string]string),
		gpgSource:  make(map[string]string),
		translator: translator,
	}
	var issues []error
	for _, file := range files {
		p.sizeByPath[file.Path] = file.Size
		switch baseName(file.Path) {
		case "SHA256SUMS":
			p.sumsSource[dirName(file.Path)] = file.Path
		case "SHA256SUMS.gpg":
			p.gpgSource[dirName(file.Path)] = file.Path
		}
	}

	serials, errs := translator.MTimeSerials(files)
	issues = append(issues, errs...)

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
		units[file.Path] = &isoUnit{primary: file}
		isoOrder = append(isoOrder, file.Path)
	}

	planFiles := make([]SourceFile, 0, len(files))
	for _, file := range files {
		if _, ok := units[file.Path]; ok {
			continue
		}
		if base, companion := translator.companionBase(file.Path); companion {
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
	for _, path := range isoOrder {
		p.isoUnits = append(p.isoUnits, *units[path])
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

// readISOSerial reads an ISO's serial from .disk/info with bsdtar.
func (s *Syncer) readISOSerial(ctx context.Context, file SourceFile, local string) (images.Serial, error) {
	info, err := s.Runner.Output(ctx, s.Config.Bsdtar, "-x", "-f", local, "-O", "./.disk/info")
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
// was cancelled. Its canonical targets are unknown until the ISO serial is
// read, so the results only carry the source paths.
func abortedISOUnitResults(unit isoUnit, err error) []Result {
	reason := ""
	if err != nil {
		reason = err.Error()
	}
	results := []Result{{
		Source: unit.primary.Path,
		Kind:   KindArtifact.String(),
		Status: statusAborted,
		Error:  reason,
	}}
	for _, file := range unit.companions {
		results = append(results, Result{
			Source: file.Path,
			Kind:   KindCompanion.String(),
			Status: statusAborted,
			Error:  reason,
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
			artifactBySource[target.Source] = i
			artifactByObject[objectKey(target.Container, target.Object)] = i
		case KindCompanion, KindChecksum:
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
	base, ok := p.translator.companionBase(target.Source)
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
	primary, err := p.translator.Translate(SourceFile{Path: base}, SourceMeta{Serial: target.Serial})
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

// logSkippedCompanion records why a companion was not uploaded.
func (s *Syncer) logSkippedCompanion(target Target, primary, reason string) {
	s.logger().Warn("skipping companion of unavailable image",
		"container", target.Container,
		"object", target.Object,
		"source", target.Source,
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
		"image", image,
		"reason", reason,
	)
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
	s.logger().Info("downloading ISO for serial and upload", "path", unit.primary.Path, "size", unit.primary.Size)
	local, err := s.download(ctx, unit.primary.Path)
	if err != nil {
		if aborted(ctx, err) {
			return abortedISOUnitResults(unit, err), nil, nil
		}
		return nil, nil, []error{fmt.Errorf("%s: %w", unit.primary.Path, err)}
	}
	serial, err := s.readISOSerial(ctx, unit.primary, local)
	if err != nil {
		s.release(unit.primary.Path)
		if aborted(ctx, err) {
			return abortedISOUnitResults(unit, err), nil, nil
		}
		return nil, nil, []error{err}
	}
	primary, err := p.translator.Translate(unit.primary, SourceMeta{Serial: serial})
	if err != nil {
		s.release(unit.primary.Path)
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
				"err", err,
			)
		}
	}

	// Upload the ISO first and release its staging copy immediately. The
	// companion and checksum targets below only need the resolved serial.
	status, err := s.applyLocal(ctx, p, primary, local)
	s.release(unit.primary.Path)
	record(primary, status, err)

	// Companions are only meaningful next to a present image. If the ISO did
	// not make it into the store, skip them instead of leaving orphans behind.
	primaryAvailable := status == statusExisting || status == statusUploaded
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
	dir := dirName(artifact.Source)
	var targets []Target
	if source, ok := p.sumsSource[dir]; ok {
		targets = append(targets, checksumTarget(artifact, source, ".sha256"))
	}
	if source, ok := p.gpgSource[dir]; ok {
		targets = append(targets, checksumTarget(artifact, source, ".sha256.gpg"))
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

	local, err := s.download(ctx, target.Source)
	if err != nil {
		return "failed", err
	}
	defer s.release(target.Source)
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
	defer s.release(source)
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
	out, err := s.Runner.Run(ctx, s.Config.Swift, s.Config.SwiftEnv, args...)
	s.logger().Info("swift command output",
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
func (s *Syncer) download(ctx context.Context, source string) (string, error) {
	if !fs.ValidPath(source) {
		return "", fmt.Errorf("invalid source path %q", source)
	}

	s.downloadsMu.Lock()
	if s.downloads == nil {
		s.downloads = make(map[string]*download)
	}
	d := s.downloads[source]
	if d == nil {
		d = &download{}
		s.downloads[source] = d
	}
	d.refs++
	s.downloadsMu.Unlock()

	d.mu.Lock()
	if d.path == "" && d.err == nil {
		d.path, d.err = s.fetch(ctx, source)
	}
	local, err := d.path, d.err
	d.mu.Unlock()
	if err != nil {
		s.release(source)
		return "", err
	}
	return local, nil
}

// release drops one reference to a staged source. The last reference removes
// the file from the work directory.
func (s *Syncer) release(source string) {
	s.downloadsMu.Lock()
	defer s.downloadsMu.Unlock()
	d := s.downloads[source]
	if d == nil {
		return
	}
	d.refs--
	if d.refs > 0 {
		return
	}
	delete(s.downloads, source)
	if d.path != "" {
		if err := os.Remove(d.path); err != nil && !os.IsNotExist(err) {
			s.logger().Warn("remove staged source", "source", source, "err", err)
		}
	}
}

// fetch transfers one source file over HTTP into the work directory. It is
// only called while the download entry is locked, so a source is transferred
// at most once per run even when several targets need it.
func (s *Syncer) fetch(ctx context.Context, source string) (string, error) {
	local := filepath.Join(s.Config.WorkDir, "downloads", filepath.FromSlash(source))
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
		if results[i].Status != statusExisting && results[i].Status != statusUploaded {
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
