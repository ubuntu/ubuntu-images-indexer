// Package cdimage translates the released cdimage.ubuntu.com tree into the
// canonical images layout used by ubimi. It is deliberately a pure, one-way
// translator: the vfs stays the forward projection and the verification
// oracle, while this package computes the canonical objects a released source
// tree implies.
package cdimage

import (
	"bufio"
	"fmt"
	"io"
	"strings"
	"time"
)

// SourceFile is one entry in the rsync listing of the source tree. Path is
// relative to the cdimage module root and has no leading slash.
type SourceFile struct {
	Path   string
	Size   int64
	MTime  time.Time
	IsDir  bool
	IsLink bool
	LinkTo string
}

// ParseListing parses the long listing produced by `rsync --list-only`. Each
// line has the shape:
//
//	-rw-r--r--  1234 2026/04/23 12:34:56 ubuntu/releases/24.04/release/file
//	lrwxrwxrwx    0 2026/04/23 12:34:56 current -> 20260423.1
//
// Every malformed line is returned as a separate issue while the lines that
// did parse are still kept, so a single bad line does not hide the rest of the
// source tree.
func ParseListing(r io.Reader) ([]SourceFile, []error) {
	var files []SourceFile
	var issues []error
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 64*1024), 1024*1024)
	for line := 1; scanner.Scan(); line++ {
		text := strings.TrimRight(scanner.Text(), "\r")
		if strings.TrimSpace(text) == "" {
			continue
		}
		file, err := parseListingLine(text)
		if err != nil {
			issues = append(issues, fmt.Errorf("listing line %d: %w", line, err))
			continue
		}
		files = append(files, file)
	}
	if err := scanner.Err(); err != nil {
		issues = append(issues, err)
	}
	return files, issues
}

func parseListingLine(line string) (SourceFile, error) {
	fields := strings.Fields(line)
	if len(fields) < 5 {
		return SourceFile{}, fmt.Errorf("malformed listing %q", line)
	}
	mode := fields[0]
	if len(mode) != 10 {
		return SourceFile{}, fmt.Errorf("malformed mode %q", mode)
	}
	size, err := parseSize(fields[1])
	if err != nil {
		return SourceFile{}, err
	}
	mtime, err := time.ParseInLocation("2006/01/02 15:04:05", fields[2]+" "+fields[3], time.UTC)
	if err != nil {
		return SourceFile{}, fmt.Errorf("malformed mtime in %q", line)
	}
	name := strings.Join(fields[4:], " ")

	file := SourceFile{
		Path:   cleanSourcePath(name),
		Size:   size,
		MTime:  mtime,
		IsDir:  mode[0] == 'd',
		IsLink: mode[0] == 'l',
	}
	if file.IsLink {
		if path, target, ok := strings.Cut(name, " -> "); ok {
			file.Path = cleanSourcePath(path)
			file.LinkTo = target
		}
	}
	return file, nil
}

func parseSize(s string) (int64, error) {
	var n int64
	if s == "" {
		return 0, fmt.Errorf("empty size")
	}
	for i := 0; i < len(s); i++ {
		// rsync groups large sizes with the locale's thousands separator,
		// so accept both common forms ("4,096" and "4.096").
		if s[i] == ',' || s[i] == '.' {
			continue
		}
		if s[i] < '0' || s[i] > '9' {
			return 0, fmt.Errorf("malformed size %q", s)
		}
		n = n*10 + int64(s[i]-'0')
	}
	return n, nil
}

// cleanSourcePath normalises a listing path to the form used by the
// translator: relative, slash-separated, no leading "./" and no trailing "/".
func cleanSourcePath(name string) string {
	name = strings.TrimSpace(name)
	name = strings.TrimPrefix(name, "./")
	name = strings.TrimLeft(name, "/")
	name = strings.TrimSuffix(name, "/")
	if name == "." {
		return ""
	}
	return name
}

// IsChecksum reports whether path names a folder-level checksum file used as a
// source for per-artifact checksum duplication.
func IsChecksum(path string) bool {
	name := baseName(path)
	return name == "SHA256SUMS" || name == "SHA256SUMS.gpg"
}

// IsChecksumSignature reports whether path names the signed checksum file.
func IsChecksumSignature(path string) bool {
	return baseName(path) == "SHA256SUMS.gpg"
}

// Select returns the source files worth translating: regular files under the
// released trees, excluding daily builds, expanded netboot directories and
// the top-level netboot tree. Checksum files are kept so their bytes can be
// duplicated per artifact.
func Select(files []SourceFile) []SourceFile {
	// When a core major has a dated build directory, its "current" alias is
	// only another name for the same release. Prefer the dated directory and
	// never upload the alias as a second object.
	dated := make(map[string]bool)
	for _, f := range files {
		parts := strings.Split(f.Path, "/")
		if len(parts) == 5 && parts[0] == "ubuntu-core" && parts[2] == "stable" && parts[3] != "current" {
			dated[parts[1]] = true
		}
	}

	out := make([]SourceFile, 0, len(files))
	for _, f := range files {
		if f.IsDir || f.IsLink || f.Path == "" {
			continue
		}
		if !IsReleasedPath(f.Path) {
			continue
		}
		parts := strings.Split(f.Path, "/")
		if len(parts) == 5 && parts[0] == "ubuntu-core" && parts[2] == "stable" && parts[3] == "current" && dated[parts[1]] {
			continue
		}
		out = append(out, f)
	}
	return out
}

// IsReleasedPath reports whether path is in one of the released subtrees the
// sync mirrors. It is also the filter used by tests to state the intended
// include/exclude rules.
func IsReleasedPath(path string) bool {
	parts := strings.Split(path, "/")
	for _, part := range parts {
		if strings.HasPrefix(part, "daily-") {
			return false
		}
	}
	if parts[0] == "netboot" {
		return false
	}
	switch {
	case len(parts) == 5 && parts[0] == "ubuntu-core" && parts[2] == "stable":
		return true
	case len(parts) == 5 && parts[1] == "releases" && parts[3] == "release":
		return true
	}
	return false
}

// sourcePath is a classified, released source path.
type sourcePath struct {
	product string
	dir     string // series version or codename, or core major
	file    string
	core    bool
}

func classifyPath(path string) (sourcePath, error) {
	parts := strings.Split(path, "/")
	switch {
	case len(parts) == 5 && parts[0] == "ubuntu-core" && parts[2] == "stable":
		if parts[4] == "" {
			return sourcePath{}, fmt.Errorf("%s: missing core artifact name", path)
		}
		return sourcePath{product: parts[0], dir: parts[1], file: parts[4], core: true}, nil
	case len(parts) == 5 && parts[1] == "releases" && parts[3] == "release":
		if parts[4] == "" {
			return sourcePath{}, fmt.Errorf("%s: missing release artifact name", path)
		}
		return sourcePath{product: parts[0], dir: parts[2], file: parts[4]}, nil
	}
	return sourcePath{}, fmt.Errorf("%s: not a released cdimage path", path)
}

func baseName(path string) string {
	if i := strings.LastIndexByte(path, '/'); i >= 0 {
		return path[i+1:]
	}
	return path
}

func dirName(path string) string {
	if i := strings.LastIndexByte(path, '/'); i >= 0 {
		return path[:i]
	}
	return ""
}
