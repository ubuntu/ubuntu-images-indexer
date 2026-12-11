package cdimage

import (
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/ubuntu/ubimi/internal/images"
)

// Tag values attached to every image's metadata companion. An image always
// carries one authorship tag (canonical or community) and one status tag
// (supported, concept, beta or snapshot), plus end-of-life when its series has
// reached it.
const (
	tagCanonical = "canonical"
	tagCommunity = "community"
	tagSupported = "supported"
	tagConcept   = "concept"
	tagEndOfLife = "end-of-life"
	tagBeta      = "beta"
	tagSnapshot  = "snapshot"
)

// canonicalProducts lists the products built and published by Canonical. Any
// other product is a community flavour.
var canonicalProducts = map[string]bool{
	"ubuntu":          true,
	"ubuntu-server":   true,
	"ubuntu-base":     true,
	"ubuntu-core":     true,
	"ubuntu-mini-iso": true,
	"ubuntu-wsl":      true,
}

// conceptArchitectures lists the architectures whose ubuntu images are
// published as concepts rather than supported images.
var conceptArchitectures = map[string]bool{
	"amd64v3": true,
	"arm64":   true,
	"riscv64": true,
}

// ubuntuDistroInfoPath is the distro-info database of Ubuntu series and their
// end-of-life dates. It is a variable so tests can point at a fixture; the
// deployed synchronizer always reads the system database.
var ubuntuDistroInfoPath = "/usr/share/distro-info/ubuntu.csv"

// eolDates maps a release series to the date it reaches end of life.
type eolDates map[images.Series]time.Time

// readEOLDates reads and parses distro-info's Ubuntu CSV database.
func readEOLDates(path string) (eolDates, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return parseEOLDates(f)
}

// parseEOLDates parses the Ubuntu distro-info CSV. Only the version (such as
// "24.04 LTS") and eol columns are used; empty eol values mean the series has
// no announced end of life and are omitted.
func parseEOLDates(r io.Reader) (eolDates, error) {
	reader := csv.NewReader(r)
	// distro-info rows leave trailing columns empty, so rows may carry fewer
	// fields than the header.
	reader.FieldsPerRecord = -1
	header, err := reader.Read()
	if err != nil {
		return nil, fmt.Errorf("read distro-info header: %w", err)
	}
	versionCol, eolCol := -1, -1
	for i, name := range header {
		switch strings.TrimSpace(name) {
		case "version":
			versionCol = i
		case "eol":
			eolCol = i
		}
	}
	if versionCol < 0 || eolCol < 0 {
		return nil, fmt.Errorf("distro-info header is missing version or eol column")
	}

	dates := make(eolDates)
	for {
		record, err := reader.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("read distro-info row: %w", err)
		}
		if versionCol >= len(record) || eolCol >= len(record) {
			continue
		}
		fields := strings.Fields(record[versionCol])
		if len(fields) == 0 {
			continue
		}
		version, ok := images.ParseVersion(fields[0])
		if !ok {
			continue
		}
		series, ok := version.Series()
		if !ok {
			continue
		}
		value := strings.TrimSpace(record[eolCol])
		if value == "" {
			continue
		}
		date, err := time.Parse(time.DateOnly, value)
		if err != nil {
			return nil, fmt.Errorf("invalid eol date %q for %s: %w", value, version, err)
		}
		dates[series] = date
	}
	return dates, nil
}

// isPastEOL reports whether series reached end of life before now. A series
// missing from the database is not considered past end of life.
func (d eolDates) isPastEOL(series images.Series, now time.Time) bool {
	date, ok := d[series]
	return ok && now.After(date)
}

// imageTags returns the authorship and status tags for an image, plus
// end-of-life when its series has reached it.
func imageTags(artifact images.Artifact, series images.Series, eol eolDates, now time.Time) []string {
	canonical := isCanonicalProduct(artifact)
	authorship := tagCommunity
	if canonical {
		authorship = tagCanonical
	}

	support := tagSupported
	switch {
	case strings.Contains(artifact.Version, "beta"):
		support = tagBeta
	case strings.Contains(artifact.Version, "snapshot"):
		support = tagSnapshot
	case artifact.Project == "ubuntu" && conceptArchitectures[baseArchitecture(artifact.Architecture)]:
		support = tagConcept
	}
	tags := []string{authorship, support}
	if eol.isPastEOL(series, now) {
		tags = append(tags, tagEndOfLife)
	}
	return tags
}

// isCanonicalProduct reports whether an image is built by Canonical. The
// riscv64 xubuntu-minimal images are the one community exception.
func isCanonicalProduct(artifact images.Artifact) bool {
	if canonicalProducts[artifact.Project] {
		return true
	}
	return artifact.Project == "xubuntu" &&
		artifact.Subproject == "minimal" &&
		baseArchitecture(artifact.Architecture) == "riscv64"
}

// baseArchitecture strips an optional +variant suffix so architecture families
// such as riscv64+icicle are classified like their base architecture.
func baseArchitecture(arch string) string {
	base, _, _ := strings.Cut(arch, "+")
	return base
}
