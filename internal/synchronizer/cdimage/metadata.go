package cdimage

import (
	"bufio"
	"bytes"
	"fmt"
	"regexp"
	"strings"

	"github.com/ubuntu/ubimi/internal/images"
)

// DiskInfo is the metadata read from an ISO's .disk/info file.
type DiskInfo struct {
	Version      string
	Codename     string // display name, such as "Resolute Raccoon"
	CodenameSlug string // first word of Codename, lower-cased
	Architecture string
	Serial       images.Serial
}

var (
	diskInfoRE           = regexp.MustCompile(`(?m)^\s*\S+\s+(\d+(?:\.\d+)+)\s+(?:LTS\s+)?"([^"]+)"\s+Release\s+(\S+).*?\(([0-9]{8}(?:[.-][0-9]+)?)\)`)
	diskInfoNoCodenameRE = regexp.MustCompile(`(?m)^\s*\S+\s+(\d+(?:\.\d+)+)\s+Release\s+(\S+).*?\(([0-9]{8}(?:[.-][0-9]+)?)\)`)
)

// ParseDiskInfo parses the single line of an ISO's .disk/info file. The format
// has varied between releases, so a line without the quoted codename is also
// accepted.
func ParseDiskInfo(data []byte) (DiskInfo, error) {
	if m := diskInfoRE.FindSubmatch(data); m != nil {
		serial, ok := images.ParseSerial(string(m[4]))
		if !ok {
			return DiskInfo{}, fmt.Errorf(".disk/info: invalid serial %q", m[4])
		}
		codename := string(m[2])
		slug := ""
		if fields := strings.Fields(codename); len(fields) > 0 {
			slug = strings.ToLower(fields[0])
		}
		return DiskInfo{
			Version:      string(m[1]),
			Codename:     codename,
			CodenameSlug: slug,
			Architecture: string(m[3]),
			Serial:       serial,
		}, nil
	}
	if m := diskInfoNoCodenameRE.FindSubmatch(data); m != nil {
		serial, ok := images.ParseSerial(string(m[3]))
		if !ok {
			return DiskInfo{}, fmt.Errorf(".disk/info: invalid serial %q", m[3])
		}
		return DiskInfo{
			Version:      string(m[1]),
			Architecture: string(m[2]),
			Serial:       serial,
		}, nil
	}
	return DiskInfo{}, fmt.Errorf(".disk/info: no Ubuntu release line found in %q", bytes.TrimSpace(data))
}

// Validate checks the .disk/info fields against the source path and filename.
// Fields that cannot be checked (because the catalog does not know a codename)
// are skipped rather than guessed.
func (d DiskInfo) Validate(sourcePath string, catalog *images.Catalog) error {
	sp, err := classifyPath(sourcePath)
	if err != nil {
		return err
	}
	parsed, err := parseLegacyFilename(sp.file)
	if err != nil {
		return err
	}
	wantSeries, ok := seriesOf(parsed.version)
	if !ok {
		return fmt.Errorf("%s: artifact version %q has no series", sourcePath, parsed.version)
	}
	gotSeries, ok := seriesOf(d.Version)
	if !ok {
		return fmt.Errorf("%s: .disk/info version %q has no series", sourcePath, d.Version)
	}
	if gotSeries != wantSeries {
		return fmt.Errorf("%s: .disk/info series %v does not match artifact series %v", sourcePath, gotSeries, wantSeries)
	}
	if dirVersion, ok := images.ParseVersion(sp.dir); ok {
		if dirSeries, ok := dirVersion.Series(); ok && dirSeries != gotSeries {
			return fmt.Errorf("%s: .disk/info series %v does not match directory %q", sourcePath, gotSeries, sp.dir)
		}
	}
	if !architectureMatches(d.Architecture, parsed.architecture) {
		return fmt.Errorf("%s: .disk/info architecture %q does not match artifact architecture %q", sourcePath, d.Architecture, parsed.architecture)
	}
	if d.CodenameSlug != "" {
		container := sp.dir
		if isVersionDir(sp.dir) {
			container = ""
			if catalog != nil {
				if names := catalog.Codenames(gotSeries); len(names) > 0 {
					container = names[0]
				}
			}
		}
		if container != "" && d.CodenameSlug != container {
			return fmt.Errorf("%s: .disk/info codename %q does not match directory %q", sourcePath, d.CodenameSlug, container)
		}
	}
	return nil
}

func isVersionDir(dir string) bool {
	_, ok := images.ParseVersion(dir)
	return ok
}

func architectureMatches(a, b string) bool {
	if a == b {
		return true
	}
	baseA, _, _ := strings.Cut(a, "+")
	baseB, _, _ := strings.Cut(b, "+")
	return baseA == baseB
}

// ParseSHA256SUMS parses a SHA256SUMS file into a map of filename to digest.
// The file is never rewritten; this is only used to validate downloaded bytes.
func ParseSHA256SUMS(data []byte) (map[string]string, error) {
	sums := make(map[string]string)
	scanner := bufio.NewScanner(bytes.NewReader(data))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		hash, name, ok := strings.Cut(line, " ")
		if !ok {
			return nil, fmt.Errorf("malformed SHA256SUMS line %q", line)
		}
		name = strings.TrimSpace(strings.TrimPrefix(name, "*"))
		name = strings.TrimPrefix(name, "./")
		if len(hash) != 64 || !allHex(hash) {
			return nil, fmt.Errorf("malformed SHA256SUMS digest %q", hash)
		}
		if name == "" {
			return nil, fmt.Errorf("malformed SHA256SUMS line %q", line)
		}
		sums[name] = strings.ToLower(hash)
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	return sums, nil
}

func allHex(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') && (c < 'A' || c > 'F') {
			return false
		}
	}
	return true
}
