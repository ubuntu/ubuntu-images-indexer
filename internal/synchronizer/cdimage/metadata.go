package cdimage

import (
	"bufio"
	"bytes"
	"fmt"
	"regexp"
	"strings"

	"github.com/ubuntu/ubimi/internal/images"
)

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
