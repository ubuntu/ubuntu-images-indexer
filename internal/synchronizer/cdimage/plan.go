package cdimage

import (
	"fmt"
	"slices"
	"strings"

	"github.com/ubuntu/ubimi/internal/images"
)

// Plan translates a selected source inventory into canonical targets. serials
// must carry the resolved serial for every primary artifact source path;
// companions and checksum duplicates inherit it. Targets are deduplicated by
// (container, object), keeping the lexicographically first source so that a
// version directory wins over its codename sibling. Files that cannot be
// translated are reported as issues and skipped so one bad name does not hide
// the rest of the plan.
func (t *Translator) Plan(files []SourceFile, serials map[string]images.Serial) ([]Target, []error) {
	files = Select(files)
	slices.SortFunc(files, func(a, b SourceFile) int { return strings.Compare(a.Path, b.Path) })

	sums := make(map[string]string)
	signatures := make(map[string]string)
	var targets []Target
	var issues []error

	for _, file := range files {
		dir := dirName(file.Path)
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
		serial, err := resolveSerial(file.Path, serials)
		if err != nil {
			issues = append(issues, err)
			continue
		}
		targets = append(targets, c.target(serial))
	}

	// The source checksum file is never uploaded folder-level. Its bytes are
	// duplicated under every primary artifact in the same source directory.
	var checksumTargets []Target
	for _, target := range targets {
		if target.Kind != KindArtifact {
			continue
		}
		dir := dirName(target.Source)
		if path, ok := sums[dir]; ok {
			checksumTargets = append(checksumTargets, checksumTarget(target, path, ".sha256"))
		}
		if path, ok := signatures[dir]; ok {
			checksumTargets = append(checksumTargets, checksumTarget(target, path, ".sha256.gpg"))
		}
	}
	targets = append(targets, checksumTargets...)
	return dedupe(targets), issues
}

func checksumTarget(artifact Target, source, suffix string) Target {
	return Target{
		Container: artifact.Container,
		Object:    artifact.Object + suffix,
		Source:    source,
		Kind:      KindChecksum,
		Serial:    artifact.Serial,
		Product:   artifact.Product,
		Release:   artifact.Release,
	}
}

// resolveSerial returns the serial for file, following a companion file to the
// artifact it accompanies when necessary.
func resolveSerial(path string, serials map[string]images.Serial) (images.Serial, error) {
	if serial, ok := serials[path]; ok && !serial.IsZero() {
		return serial, nil
	}
	if base, ok := companionBasePath(path); ok {
		if serial, ok := serials[base]; ok && !serial.IsZero() {
			return serial, nil
		}
	}
	return images.Serial{}, fmt.Errorf("%s: no serial resolved", path)
}

func dedupe(targets []Target) []Target {
	slices.SortFunc(targets, func(a, b Target) int {
		if n := strings.Compare(a.Container, b.Container); n != 0 {
			return n
		}
		if n := strings.Compare(a.Object, b.Object); n != 0 {
			return n
		}
		return strings.Compare(a.Source, b.Source)
	})
	out := targets[:0]
	last := ""
	for _, target := range targets {
		key := target.Container + "\x00" + target.Object
		if key == last {
			continue
		}
		last = key
		out = append(out, target)
	}
	return out
}

// MTimeSerials assigns serials to non-checksum, primary artifacts from their
// modification times. Files mirroring the same artifact under both a version
// and a codename directory share an identity; when they also share a build
// time they get the same serial. Distinct builds of one identity on the same
// day get increasing build counters in mtime order. Files that cannot be
// translated are reported as issues and skipped.
func (t *Translator) MTimeSerials(files []SourceFile) (map[string]images.Serial, []error) {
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
		if _, companion := companionBasePath(file.Path); companion {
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
				return strings.Compare(a.Path, b.Path)
			})
			build := 0
			var lastFile SourceFile
			for i, file := range d.files {
				if i > 0 && file.MTime.After(lastFile.MTime) {
					build++
				}
				serials[file.Path] = images.Serial{Date: d.date.Date, Build: build}
				lastFile = file
			}
		}
	}
	return serials, issues
}
