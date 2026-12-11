package cdimage

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/ubuntu/ubimi/internal/images"
)

// metadataSuffix names the generated companion of every image artifact. It is
// appended to the image's full canonical object name.
const metadataSuffix = ".metadata.json"

// imageMetadata is the schema of an image's .metadata.json companion.
type imageMetadata struct {
	Name         string   `json:"name"`
	Project      string   `json:"project"`
	Subproject   *string  `json:"subproject"`
	BuildID      string   `json:"build_id"`
	BuildDate    string   `json:"build_date"`
	Series       string   `json:"series"`
	Architecture string   `json:"architecture"`
	Version      string   `json:"version"`
	Tags         []string `json:"tags"`
}

// metadataTarget returns the generated companion target for an image artifact.
func metadataTarget(image Target) Target {
	return Target{
		Container:  image.Container,
		Object:     image.Object + metadataSuffix,
		Source:     image.Source,
		SourceName: image.SourceName,
		Layout:     image.Layout,
		Kind:       KindMetadata,
		Serial:     image.Serial,
		Product:    image.Product,
		Release:    image.Release,
	}
}

// metadataImageObject returns the canonical image object a metadata companion
// describes.
func metadataImageObject(object string) (string, bool) {
	image, ok := strings.CutSuffix(object, metadataSuffix)
	if !ok || image == "" {
		return "", false
	}
	return image, true
}

// renderImageMetadata builds the JSON content of an image's metadata companion.
// buildTime is the image's last modification time from the source listing, now
// decides whether the image's series is past end of life, and eol carries the
// distro-info end-of-life dates.
func renderImageMetadata(image Target, buildTime, now time.Time, eol eolDates) ([]byte, error) {
	artifact, ok := images.ParseArtifact(image.Object)
	if !ok {
		return nil, fmt.Errorf("%s: cannot parse image artifact name", image.Object)
	}
	series, ok := seriesOf(image.Release)
	if !ok {
		return nil, fmt.Errorf("%s: release %q has no series", image.Object, image.Release)
	}
	meta := imageMetadata{
		Name:         baseName(image.Object),
		Project:      artifact.Project,
		BuildID:      image.Serial.String(),
		BuildDate:    buildTime.UTC().Format(time.RFC3339),
		Series:       series.String(),
		Architecture: artifact.Architecture,
		Version:      artifact.Version,
		Tags:         imageTags(artifact, series, eol, now),
	}
	if artifact.Subproject != "" {
		subproject := artifact.Subproject
		meta.Subproject = &subproject
	}
	data, err := json.MarshalIndent(meta, "", "    ")
	if err != nil {
		return nil, err
	}
	return append(data, '\n'), nil
}

// diskInfoSerialRE matches the build serial in an ISO's .disk/info line, for
// example "(20260423.1)". The rest of the line has varied between releases and
// is not used.
var diskInfoSerialRE = regexp.MustCompile(`\(\s*([0-9]{8}(?:[.-][0-9]+)?)\s*\)`)

// ParseDiskInfo extracts the serial from an ISO's .disk/info file. The line
// format has varied between releases, so only the parenthesised serial is
// interpreted; everything else in the file is ignored.
func ParseDiskInfo(data []byte) (images.Serial, error) {
	m := diskInfoSerialRE.FindSubmatch(data)
	if m == nil {
		return images.Serial{}, fmt.Errorf(".disk/info: no serial found in %q", bytes.TrimSpace(data))
	}
	serial, ok := images.ParseSerial(string(m[1]))
	if !ok {
		return images.Serial{}, fmt.Errorf(".disk/info: invalid serial %q", m[1])
	}
	return serial, nil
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
