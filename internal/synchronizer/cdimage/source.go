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
	"path"
	"strings"
	"time"
)

// Source layouts understood by the importer.
const (
	layoutCDImage     = "cdimage"
	layoutReleases    = "releases"
	layoutOldReleases = "old-releases"
)

// maxLinkHops bounds symlink chains so a malformed listing cannot loop forever.
const maxLinkHops = 40

// SourceFile is one entry in the rsync listing of a source tree. Path is
// relative to the source root and has no leading slash. Source names the
// configured source it came from, and Layout selects the path grammar used to
// classify it.
type SourceFile struct {
	Source      string
	Layout      string
	SourceOrder int
	Path        string
	Size        int64
	MTime       time.Time
	IsDir       bool
	IsLink      bool
	LinkTo      string
	// LinkResolved is set on a file symlink that resolves to a regular file.
	// Size and MTime then describe the resolved target; Path stays the symlink
	// path because that is what HTTP and the virtual tree expose.
	LinkResolved bool
}

// Regular reports whether the entry is a regular file or a resolved file
// symlink. Directories, directory symlinks and dangling links are not regular.
func (f SourceFile) Regular() bool {
	return !f.IsDir && (!f.IsLink || f.LinkResolved)
}

// key identifies a file within its source. Sources can publish equal relative
// paths, so every map that holds file metadata is keyed by this instead of the
// bare path.
func (f SourceFile) key() string {
	return sourceKey(f.Source, f.Path)
}

func sourceKey(source, path string) string {
	if source == "" {
		return path
	}
	return source + "\x00" + path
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

// ResolveLinks resolves file symlinks to their final regular target. The source
// path stays the symlink path; Size and MTime are taken from the resolved
// file. Directory symlinks are dropped, and a dangling file symlink is reported
// as an issue and skipped rather than aborting the run.
func ResolveLinks(files []SourceFile) ([]SourceFile, []error) {
	byPath := make(map[string]SourceFile, len(files))
	for _, file := range files {
		byPath[file.Path] = file
	}

	out := make([]SourceFile, 0, len(files))
	var issues []error
	for _, file := range files {
		if !file.IsLink {
			out = append(out, file)
			continue
		}
		resolved, drop, err := resolveLink(file, byPath)
		if err != nil {
			issues = append(issues, err)
			continue
		}
		if drop {
			continue
		}
		out = append(out, resolved)
	}
	return out, issues
}

// resolveLink follows one symlink through the listing index. It reports drop
// for directory symlinks, which the importer never walks.
func resolveLink(file SourceFile, byPath map[string]SourceFile) (SourceFile, bool, error) {
	visited := map[string]bool{file.Path: true}
	current := file
	target := file.LinkTo
	for hop := 0; hop < maxLinkHops; hop++ {
		if target == "" {
			return SourceFile{}, false, fmt.Errorf("%s: symlink has no target", file.Path)
		}
		targetPath := linkTargetPath(current.Path, target)
		entry, ok := byPath[targetPath]
		if !ok {
			return SourceFile{}, false, fmt.Errorf("%s: dangling symlink to %s", file.Path, targetPath)
		}
		if entry.IsDir {
			return SourceFile{}, true, nil
		}
		if !entry.IsLink {
			resolved := file
			resolved.LinkResolved = true
			resolved.Size = entry.Size
			resolved.MTime = entry.MTime
			return resolved, false, nil
		}
		if visited[targetPath] {
			return SourceFile{}, false, fmt.Errorf("%s: symlink loop through %s", file.Path, targetPath)
		}
		visited[targetPath] = true
		current = entry
		target = entry.LinkTo
	}
	return SourceFile{}, false, fmt.Errorf("%s: symlink chain longer than %d hops", file.Path, maxLinkHops)
}

// linkTargetPath resolves a link target relative to the link's directory.
func linkTargetPath(linkPath, target string) string {
	if strings.HasPrefix(target, "/") {
		return cleanSourcePath(target)
	}
	return cleanSourcePath(path.Join(path.Dir(linkPath), target))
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

// Select returns the source files worth translating: regular files and resolved
// file symlinks under the released trees of every source. Checksum files are
// kept so their bytes can be duplicated per artifact.
func Select(files []SourceFile) []SourceFile {
	// When a core major has a dated build directory, its "current" alias is
	// only another name for the same release. Prefer the dated directory and
	// never upload the alias as a second object.
	dated := make(map[string]bool)
	for _, f := range files {
		parts := strings.Split(f.Path, "/")
		if len(parts) == 5 && parts[0] == "ubuntu-core" && parts[2] == "stable" && parts[3] != "current" {
			dated[sourceKey(f.Source, parts[1])] = true
		}
	}

	out := make([]SourceFile, 0, len(files))
	for _, f := range files {
		if !f.Regular() || f.Path == "" {
			continue
		}
		if !IsReleasedPathFor(f.Layout, f.Path) {
			continue
		}
		parts := strings.Split(f.Path, "/")
		if len(parts) == 5 && parts[0] == "ubuntu-core" && parts[2] == "stable" && parts[3] == "current" && dated[sourceKey(f.Source, parts[1])] {
			continue
		}
		out = append(out, f)
	}
	return out
}

// IsReleasedPath reports whether path is in one of the released cdimage
// subtrees. It is the cdimage-layout form kept for tests and callers that work
// on a single cdimage tree.
func IsReleasedPath(path string) bool {
	return IsReleasedPathFor(layoutCDImage, path)
}

// IsReleasedPathFor reports whether path is in a released subtree of a source
// layout.
func IsReleasedPathFor(layout, path string) bool {
	switch layout {
	case "", layoutCDImage:
		return isReleasedCDImagePath(path)
	case layoutReleases:
		return isReleasedReleasesPath(path)
	case layoutOldReleases:
		return isReleasedOldReleasesPath(path)
	default:
		return false
	}
}

// isReleasedCDImagePath keeps the historical cdimage rules, including netboot
// tarballs but not expanded netboot trees.
func isReleasedCDImagePath(path string) bool {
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

// releasesReserved are top-level directories of releases.ubuntu.com that are
// not codename directories. Unknown codenames are accepted by design.
var releasesReserved = map[string]bool{
	"include":  true,
	"streams":  true,
	"cdicons":  true,
	"netboot":  true,
	".pool":    true,
	".trace":   true,
	".vanilla": true,
}

// isReleasedReleasesPath accepts exactly <codename>/<file>. Version symlinks
// and expanded netboot trees have more segments or a reserved first segment,
// so they are dropped.
func isReleasedReleasesPath(path string) bool {
	parts := strings.Split(path, "/")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return false
	}
	if strings.HasPrefix(parts[0], ".") || releasesReserved[parts[0]] {
		return false
	}
	return true
}

// oldReleasesReserved are top-level entries of old-releases that are not a
// codename directory or a product directory. The nested releases/ and ports/
// official trees are handled by their own shape below.
var oldReleasesReserved = map[string]bool{
	"ubuntu-core":   true, // deferred in the first pass
	"ubuntu-server": true, // deferred in the first pass
	"source":        true,
	"mobile":        true,
	"netboot":       true,
}

// isReleasedOldReleasesPath accepts the historical archive shapes the importer
// understands and drops metadata, source, pre-release, snapshot and mobile
// trees.
func isReleasedOldReleasesPath(path string) bool {
	parts := strings.Split(path, "/")
	if len(parts) < 2 {
		return false
	}
	for i, part := range parts {
		if part == "" || strings.HasPrefix(part, ".") {
			return false
		}
		if i < len(parts)-1 && isExcludedOldDir(part) {
			return false
		}
	}
	if oldReleasesReserved[parts[0]] {
		return false
	}
	if isOldMetadata(parts[len(parts)-1]) {
		return false
	}
	// The nested official trees only accept their own shape, so stray files
	// under releases/ or ports/ are not mistaken for product directories.
	switch parts[0] {
	case "releases":
		return len(parts) == 4 && parts[2] == "release"
	case "ports":
		return len(parts) == 5 && parts[1] == "releases" && parts[3] == "release"
	}
	_, ok := classifyOldPath(parts)
	return ok
}

func isExcludedOldDir(name string) bool {
	switch name {
	case "source", "mobile":
		return true
	}
	for _, prefix := range []string{"alpha-", "beta", "pre-alpha", "pre-beta", "snapshot", "netboot"} {
		if strings.HasPrefix(name, prefix) {
			return true
		}
	}
	return false
}

func isOldMetadata(name string) bool {
	switch name {
	case ".htaccess", "HEADER.html", "FOOTER.html", "index.html", "robots.txt", "favicon.ico", "CHECKSUMS":
		return true
	}
	for _, prefix := range []string{"MD5SUMS", "SHA1SUMS", "SHA512SUMS"} {
		if strings.HasPrefix(name, prefix) {
			return true
		}
	}
	if strings.HasPrefix(name, "wubi") && strings.HasSuffix(name, ".exe") {
		return true
	}
	return strings.HasSuffix(name, ".iso.md5sum")
}

// sourcePath is a classified, released source path.
type sourcePath struct {
	product string
	dir     string // series version or codename, or core major
	file    string
	core    bool
}

func classifyPath(layout, path string) (sourcePath, error) {
	switch layout {
	case "", layoutCDImage:
		return classifyCDImagePath(path)
	case layoutReleases:
		return classifyReleasesPath(path)
	case layoutOldReleases:
		return classifyOldReleasesPath(path)
	default:
		return sourcePath{}, fmt.Errorf("%s: unknown source layout %q", path, layout)
	}
}

func classifyCDImagePath(path string) (sourcePath, error) {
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

func classifyReleasesPath(path string) (sourcePath, error) {
	parts := strings.Split(path, "/")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return sourcePath{}, fmt.Errorf("%s: not a releases path", path)
	}
	return sourcePath{product: "ubuntu", dir: parts[0], file: parts[1]}, nil
}

func classifyOldReleasesPath(path string) (sourcePath, error) {
	sp, ok := classifyOldPath(strings.Split(path, "/"))
	if !ok {
		return sourcePath{}, fmt.Errorf("%s: not an old-releases path", path)
	}
	return sp, nil
}

// classifyOldPath maps the historical old-releases path shapes onto the shared
// {product, seriesDir, file} fields.
func classifyOldPath(parts []string) (sourcePath, bool) {
	switch {
	case len(parts) == 2:
		return sourcePath{product: "ubuntu", dir: parts[0], file: parts[1]}, true
	case len(parts) == 4 && parts[0] == "releases" && parts[2] == "release":
		return sourcePath{product: "ubuntu", dir: parts[1], file: parts[3]}, true
	case len(parts) == 5 && parts[0] == "ports" && parts[1] == "releases" && parts[3] == "release":
		return sourcePath{product: "ubuntu", dir: parts[2], file: parts[4]}, true
	case len(parts) == 3:
		return sourcePath{product: parts[0], dir: parts[1], file: parts[2]}, true
	case len(parts) == 4 && parts[2] == "release":
		return sourcePath{product: parts[0], dir: parts[1], file: parts[3]}, true
	case len(parts) == 5 && parts[1] == "releases" && parts[3] == "release":
		return sourcePath{product: parts[0], dir: parts[2], file: parts[4]}, true
	case len(parts) == 6 && parts[1] == "ports" && parts[2] == "releases" && parts[4] == "release":
		return sourcePath{product: parts[0], dir: parts[3], file: parts[5]}, true
	}
	return sourcePath{}, false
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
