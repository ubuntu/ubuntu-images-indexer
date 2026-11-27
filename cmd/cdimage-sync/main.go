// Command cdimage-sync mirrors released Ubuntu source trees (cdimage,
// releases and the historical old-releases archive) into the canonical images
// tree ubimi serves. It is a one-shot, add-only sync: it never deletes or
// replaces an existing canonical object.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"slices"
	"strings"
	"syscall"

	"github.com/ubuntu/ubimi/internal/config"
	"github.com/ubuntu/ubimi/internal/index"
	"github.com/ubuntu/ubimi/internal/storage"
	"github.com/ubuntu/ubimi/internal/synchronizer/cdimage"
)

func main() {
	os.Exit(run())
}

func run() int {
	fs := flag.NewFlagSet("cdimage-sync", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)

	configPath := fs.String("config", "config.toml", "path to the configuration file")
	dryRun := fs.Bool("dry-run", false, "print the canonical target plan without downloading or uploading")
	jsonOut := fs.Bool("json", false, "emit a machine-readable plan/summary")
	verify := fs.Bool("verify", false, "verify every source path through the vfs after upload")
	limit := fs.Int("limit", 0, "debugging: process at most this many selected source files")
	filter := fs.String("filter", "", "debugging: only process source paths containing this substring")
	sourceNames := fs.String("source", "", "comma-separated configured source names to sync (default: all)")
	if err := fs.Parse(os.Args[1:]); err != nil {
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(os.Stderr, "unexpected argument %q\n", fs.Arg(0))
		return 2
	}

	cfg, err := config.Load(*configPath)
	if err != nil {
		slog.Error("load config", "err", err)
		return 2
	}

	set := make(map[string]bool)
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
	sources, err := selectSources(cfg.CDImageSync.Sources, *sourceNames)
	if err != nil {
		slog.Error("select sources", "err", err)
		return 2
	}
	syncCfg := cdimage.Config{
		Sources:     sources,
		WorkDir:     cfg.CDImageSync.WorkDir,
		Concurrency: cfg.CDImageSync.Concurrency,
		DryRun:      cfg.CDImageSync.DryRun,
		Verify:      cfg.CDImageSync.VerifyEnabled(),
		Bsdtar:      cfg.CDImageSync.Bsdtar,
		Swift:       cfg.CDImageSync.Swift,
		Rsync:       cfg.CDImageSync.Rsync,
		Include:     cfg.CDImageSync.Include,
		Exclude:     cfg.CDImageSync.Exclude,
		SwiftArgs:   cfg.CDImageSync.SwiftArgs,
		SwiftEnv:    cfg.Storage.SwiftEnv(),
		Limit:       *limit,
		Filter:      *filter,
	}
	if set["dry-run"] {
		syncCfg.DryRun = *dryRun
	}
	if set["verify"] {
		syncCfg.Verify = *verify
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	st := storage.New(cfg.Storage.Options())
	idx := index.New()
	syncer := cdimage.New(syncCfg, st, idx)

	summary, runErr := syncer.Run(ctx)
	if runErr != nil {
		summary.Error = runErr.Error()
	}
	if *jsonOut {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(summary); err != nil {
			slog.Error("encode summary", "err", err)
			return 1
		}
	} else {
		printSummary(summary)
	}
	if runErr != nil {
		slog.Error("cdimage-sync failed", "err", runErr)
		return 1
	}
	return 0
}

// selectSources returns the configured sources, optionally narrowed to the
// comma-separated names given with -source.
func selectSources(all []config.SourceConfig, names string) ([]cdimage.Source, error) {
	if len(all) == 0 {
		return nil, fmt.Errorf("no cdimage_sync.sources configured")
	}
	wanted := make(map[string]bool)
	if names != "" {
		for _, name := range strings.Split(names, ",") {
			name = strings.TrimSpace(name)
			if name != "" {
				wanted[name] = true
			}
		}
	}
	var out []cdimage.Source
	for _, src := range all {
		if len(wanted) > 0 && !wanted[src.Name] {
			continue
		}
		delete(wanted, src.Name)
		out = append(out, cdimage.Source{
			Name:     src.Name,
			Layout:   src.Layout,
			RsyncURL: src.RsyncURL,
			HTTPURL:  src.HTTPURL,
			Include:  src.Include,
			Exclude:  src.Exclude,
		})
	}
	if len(wanted) > 0 {
		var unknown []string
		for name := range wanted {
			unknown = append(unknown, name)
		}
		slices.Sort(unknown)
		return nil, fmt.Errorf("unknown source(s): %s", strings.Join(unknown, ", "))
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("no source selected")
	}
	return out, nil
}

func printSummary(summary cdimage.Summary) {
	for _, result := range summary.Results {
		line := fmt.Sprintf("%-9s", result.Status)
		if result.SourceName != "" {
			line += " [" + result.SourceName + "]"
		}
		line += " " + result.Source
		if result.Container != "" || result.Object != "" {
			line += fmt.Sprintf(" -> %s/%s", result.Container, result.Object)
		}
		if result.Error != "" {
			line += ": " + result.Error
		}
		fmt.Println(line)
	}
	for _, issue := range summary.Issues {
		fmt.Println("issue: " + issue)
	}
	for _, src := range summary.Sources {
		fmt.Printf("source=%s layout=%s listed=%d selected=%d targets=%d planned=%d existing=%d uploaded=%d skipped=%d failed=%d aborted=%d\n",
			src.Name, src.Layout, src.Listed, src.Selected, src.Targets, src.Planned,
			src.Existing, src.Uploaded, src.Skipped, src.Failed, src.Aborted)
	}
	fmt.Printf("listed=%d selected=%d targets=%d planned=%d existing=%d uploaded=%d skipped=%d failed=%d dry_run=%v\n",
		summary.Listed, summary.Selected, summary.Targets, summary.Planned,
		summary.Existing, summary.Uploaded, summary.Skipped, summary.Failed, summary.DryRun)
}
