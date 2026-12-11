package cdimage

import (
	"fmt"
	"slices"
	"strings"

	"github.com/ubuntu/ubimi/internal/images"
)

// Plan translates a selected source inventory into canonical targets. serials
// must carry the resolved build ID for every primary artifact source key; it
// becomes the image metadata's build_id, and companions and checksum duplicates
// inherit it. Files that cannot be
// translated are reported as issues and skipped so one bad name does not hide
// the rest of the plan.
func (t *Translator) Plan(files []SourceFile, serials map[string]images.Serial) ([]Target, []error) {
	t.ensureCompanions(files)
	files = t.Deduplicate(files)
	slices.SortFunc(files, compareSourceFile)

	sums := make(map[string]string)
	signatures := make(map[string]string)
	var targets []Target
	var issues []error

	for _, file := range files {
		dir := sourceKey(file.Source, dirName(file.Path))
		switch {
		case baseName(file.Path) == "SHA256SUMS":
			sums[dir] = file.Path
			continue
		case baseName(file.Path) == "SHA256SUMS.gpg":
			signatures[dir] = file.Path
			continue
		}

		c, err := t.candidate(file)
		if err != nil {
			issues = append(issues, err)
			continue
		}
		serial, err := t.resolveSerial(file, serials)
		if err != nil {
			issues = append(issues, err)
			continue
		}
		targets = append(targets, c.target(serial))
	}

	// The source checksum file is never uploaded folder-level. Its bytes are
	// duplicated under every primary artifact in the same source directory.
	// Every image also gets a generated metadata companion.
	var checksumTargets, metadataTargets []Target
	for _, target := range targets {
		if target.Kind != KindArtifact {
			continue
		}
		dir := sourceKey(target.SourceName, dirName(target.Source))
		if path, ok := sums[dir]; ok {
			checksumTargets = append(checksumTargets, checksumTarget(target, path, ".sha256"))
		}
		if path, ok := signatures[dir]; ok {
			checksumTargets = append(checksumTargets, checksumTarget(target, path, ".sha256.gpg"))
		}
		metadataTargets = append(metadataTargets, metadataTarget(target))
	}
	targets = append(targets, checksumTargets...)
	targets = append(targets, metadataTargets...)
	return t.dedupeTargets(targets), issues
}

// dedupeTargets keeps one target per canonical (container, object) pair as a
// safety net after primary and checksum de-duplication. Two different source
// paths producing the same canonical object are logged so the ambiguity is
// visible.
func (t *Translator) dedupeTargets(targets []Target) []Target {
	seen := make(map[string]Target, len(targets))
	out := make([]Target, 0, len(targets))
	for _, target := range targets {
		key := objectKey(target.Container, target.Object)
		if prev, ok := seen[key]; ok {
			if t.logger != nil && (prev.Source != target.Source || prev.SourceName != target.SourceName) {
				t.logger.Warn("duplicate canonical object",
					"container", target.Container,
					"object", target.Object,
					"source", target.Source,
					"source_name", target.SourceName,
					"kept_source", prev.Source,
					"kept_source_name", prev.SourceName,
				)
			}
			continue
		}
		seen[key] = target
		out = append(out, target)
	}
	return out
}

func checksumTarget(artifact Target, source, suffix string) Target {
	return Target{
		Container:  artifact.Container,
		Object:     artifact.Object + suffix,
		Source:     source,
		SourceName: artifact.SourceName,
		Layout:     artifact.Layout,
		Kind:       KindChecksum,
		Serial:     artifact.Serial,
		Product:    artifact.Product,
		Release:    artifact.Release,
	}
}

// resolveSerial returns the serial for file, following a companion file to the
// artifact it accompanies when necessary.
func (t *Translator) resolveSerial(file SourceFile, serials map[string]images.Serial) (images.Serial, error) {
	if serial, ok := serials[file.key()]; ok && !serial.IsZero() {
		return serial, nil
	}
	if base, ok := t.companionBase(file); ok {
		if serial, ok := serials[base]; ok && !serial.IsZero() {
			return serial, nil
		}
	}
	return images.Serial{}, fmt.Errorf("%s: no serial resolved", file.Path)
}

// MTimeSerials assigns serials to non-checksum, primary artifacts from their
// modification times. Distinct builds of one identity on the same day get
// increasing build counters in mtime order. Files that cannot be translated
// are reported as issues and skipped.
func (t *Translator) MTimeSerials(files []SourceFile) (map[string]images.Serial, []error) {
	t.ensureCompanions(files)
	type day struct {
		date  images.Serial
		files []SourceFile
	}
	groups := make(map[string]map[string]*day)
	var issues []error
	for _, file := range Select(files) {
		if IsChecksum(file.Path) {
			continue
		}
		if t.isCompanion(file) {
			continue
		}
		c, err := t.candidate(file)
		if err != nil {
			issues = append(issues, err)
			continue
		}
		date := images.DateSerial(file.MTime)
		key := c.identity()
		if groups[key] == nil {
			groups[key] = make(map[string]*day)
		}
		d := groups[key][date.String()]
		if d == nil {
			d = &day{date: date}
			groups[key][date.String()] = d
		}
		d.files = append(d.files, file)
	}

	serials := make(map[string]images.Serial)
	for _, byDay := range groups {
		for _, d := range byDay {
			slices.SortFunc(d.files, func(a, b SourceFile) int {
				if n := a.MTime.Compare(b.MTime); n != 0 {
					return n
				}
				return strings.Compare(a.key(), b.key())
			})
			build := 0
			var lastFile SourceFile
			for i, file := range d.files {
				if i > 0 && file.MTime.After(lastFile.MTime) {
					build++
				}
				serials[file.key()] = images.Serial{Date: d.date.Date, Build: build}
				lastFile = file
			}
		}
	}
	return serials, issues
}

// compareSourceFile orders files deterministically: configured source order,
// source name, then path.
func compareSourceFile(a, b SourceFile) int {
	if a.SourceOrder != b.SourceOrder {
		if a.SourceOrder < b.SourceOrder {
			return -1
		}
		return 1
	}
	if n := strings.Compare(a.Source, b.Source); n != 0 {
		return n
	}
	return strings.Compare(a.Path, b.Path)
}
