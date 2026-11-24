package cdimage

import (
	"fmt"
	"slices"
	"strings"

	"github.com/ubuntu/ubimi/internal/images"
)

// TargetKind says why a canonical object is planned.
type TargetKind int

const (
	// KindArtifact is a directly mirrored source artifact.
	KindArtifact TargetKind = iota
	// KindCompanion is a companion file (.manifest, .zsync, .torrent, ...)
	// that reuses the serial of the artifact it accompanies.
	KindCompanion
	// KindChecksum is the source SHA256SUMS or SHA256SUMS.gpg duplicated under
	// one artifact's canonical checksum name.
	KindChecksum
)

func (k TargetKind) String() string {
	switch k {
	case KindArtifact:
		return "artifact"
	case KindCompanion:
		return "companion"
	case KindChecksum:
		return "checksum"
	default:
		return fmt.Sprintf("kind(%d)", int(k))
	}
}

// SourceMeta is the metadata resolved for one source file before translation.
type SourceMeta struct {
	Serial  images.Serial
	Product string
	Release string
	Kind    TargetKind
}

// Target is one canonical object the sync plans to create.
type Target struct {
	Container string
	Object    string
	Source    string
	Kind      TargetKind
	Serial    images.Serial
	Product   string
	Release   string
}

// Translator maps released cdimage paths onto canonical object names. The
// catalog supplies series codenames for paths that only carry a version; the
// source inventory can also teach it codenames, which matters on a first sync
// when the store is still empty.
type Translator struct {
	catalog    *images.Catalog
	codenames  map[images.Series]string
	series     map[string]images.Series
	companions map[string]string // companion source path -> primary source path
}

// NewTranslator returns a translator that resolves codenames through catalog.
// A nil catalog still translates codename-keyed release paths, but cannot
// translate version-keyed release paths or ubuntu-core paths until Learn has
// seen a codename directory.
func NewTranslator(catalog *images.Catalog) *Translator {
	return &Translator{
		catalog:   catalog,
		codenames: make(map[images.Series]string),
		series:    make(map[string]images.Series),
	}
}

// Learn records which files are companions of which primary artifact, and the
// series a source codename directory belongs to, inferred from the artifact
// versions it contains. It lets a sync against an empty store translate
// version-keyed source directories and ubuntu-core by major version.
func (t *Translator) Learn(files []SourceFile) {
	t.companions = companionBases(files)
	for _, file := range Select(files) {
		if IsChecksum(file.Path) {
			continue
		}
		sp, err := classifyPath(file.Path)
		if err != nil || sp.core {
			continue
		}
		if _, isVersion := images.ParseVersion(sp.dir); isVersion {
			continue
		}
		parsed, err := parseLegacyFilename(sp.file)
		if err != nil {
			continue
		}
		series, ok := seriesOf(parsed.version)
		if !ok {
			continue
		}
		if prev, ok := t.codenames[series]; !ok || sp.dir < prev {
			t.codenames[series] = sp.dir
		}
		t.series[sp.dir] = series
	}
}

// ensureCompanions builds the companion mapping from files when the translator
// has not learned it yet. Plan and MTimeSerials are also called directly by
// tests, without Learn.
func (t *Translator) ensureCompanions(files []SourceFile) {
	if t.companions == nil {
		t.companions = companionBases(files)
	}
}

// companionBase returns the primary source path a companion accompanies. It
// prefers the inventory-derived mapping, which also resolves companion names
// that replace the primary extension (.manifest next to .iso), and falls back
// to the naming convention for callers that translate a single file.
func (t *Translator) companionBase(path string) (string, bool) {
	if base, ok := t.companions[path]; ok {
		return base, true
	}
	return companionBasePath(path)
}

// isCompanion reports whether path accompanies another source artifact.
func (t *Translator) isCompanion(path string) bool {
	_, ok := t.companionBase(path)
	return ok
}

// Translate maps one source file to its canonical target. The serial comes
// from the caller: .disk/info for ISOs, the source mtime for other artifacts,
// or the accompanying artifact for companions.
func (t *Translator) Translate(file SourceFile, meta SourceMeta) (Target, error) {
	c, err := t.candidate(file)
	if err != nil {
		return Target{}, err
	}
	if meta.Serial.IsZero() {
		return Target{}, fmt.Errorf("%s: no serial resolved", file.Path)
	}
	return c.target(meta.Serial), nil
}

// candidate is a source file translated to its canonical fields, before a
// serial is attached. Identity is used to group several builds of the same
// artifact.
type candidate struct {
	Container    string
	Product      string
	Release      string
	Project      string
	Subproject   string
	Version      string
	Architecture string
	Extension    string
	Source       string
	Kind         TargetKind
	primary      bool // an image artifact, not a companion
}

// object returns the canonical object name for a serial:
// {release}/{product}/{project}[_{subproject}]_{version}_{arch}_{serial}{ext}.
func (c candidate) object(serial images.Serial) string {
	parts := []string{c.Project}
	if c.Subproject != "" {
		parts = append(parts, c.Subproject)
	}
	parts = append(parts, c.Version, c.Architecture, serial.String())
	return c.Release + "/" + c.Product + "/" + strings.Join(parts, "_") + c.Extension
}

// identity names the artifact independently of its build serial.
func (c candidate) identity() string {
	return strings.Join([]string{
		c.Container,
		c.Product,
		c.Release,
		c.Project,
		c.Subproject,
		c.Version,
		c.Architecture,
		c.Extension,
	}, "\x00")
}

func (c candidate) target(serial images.Serial) Target {
	return Target{
		Container: c.Container,
		Object:    c.object(serial),
		Source:    c.Source,
		Kind:      c.Kind,
		Serial:    serial,
		Product:   c.Product,
		Release:   c.Release,
	}
}

func (t *Translator) candidate(file SourceFile) (candidate, error) {
	if file.IsDir {
		return candidate{}, fmt.Errorf("%s: is a directory", file.Path)
	}
	if file.IsLink {
		return candidate{}, fmt.Errorf("%s: is a symlink", file.Path)
	}
	if IsChecksum(file.Path) {
		return candidate{}, fmt.Errorf("%s: checksum files are expanded per artifact", file.Path)
	}
	sp, err := classifyPath(file.Path)
	if err != nil {
		return candidate{}, err
	}
	parsed, err := parseLegacyFilename(sp.file)
	if err != nil {
		return candidate{}, fmt.Errorf("%s: %w", file.Path, err)
	}
	if sp.core {
		return t.coreCandidate(file, sp, parsed)
	}
	return t.releaseCandidate(file, sp, parsed)
}

func (t *Translator) releaseCandidate(file SourceFile, sp sourcePath, parsed legacyFields) (candidate, error) {
	container, err := t.containerForDir(sp.dir, parsed.version)
	if err != nil {
		return candidate{}, fmt.Errorf("%s: %w", file.Path, err)
	}

	product := sp.product
	project := parsed.project
	subproject := parsed.subproject
	if sp.product == "ubuntu" && parsed.project == "ubuntu" {
		switch {
		case parsed.subproject == "wsl":
			product = "ubuntu-wsl"
			project = "ubuntu-wsl"
			subproject = ""
		case parsed.subproject == "server":
			product = "ubuntu-server"
			project = "ubuntu-server"
			subproject = ""
		case strings.HasSuffix(parsed.subproject, "-server"):
			product = "ubuntu-server"
			project = "ubuntu-server"
			subproject = strings.TrimSuffix(parsed.subproject, "-server")
		}
	}
	if repeated, ok := repeatedSubproject[product]; ok && subproject == repeated {
		subproject = ""
	}

	c := candidate{
		Container:    container,
		Product:      product,
		Release:      parsed.version,
		Project:      project,
		Subproject:   subproject,
		Version:      parsed.version,
		Architecture: parsed.architecture,
		Extension:    parsed.extension,
		Source:       file.Path,
		Kind:         KindArtifact,
		primary:      true,
	}
	if t.isCompanion(file.Path) {
		c.Kind = KindCompanion
		c.primary = false
	}
	return c, nil
}

func (t *Translator) coreCandidate(file SourceFile, sp sourcePath, parsed legacyFields) (candidate, error) {
	if parsed.project != "ubuntu-core" {
		return candidate{}, fmt.Errorf("%s: core filename must start with ubuntu-core", file.Path)
	}
	series, err := t.coreSeries(parsed.version)
	if err != nil {
		return candidate{}, fmt.Errorf("%s: %w", file.Path, err)
	}
	container, err := t.containerForSeries(series)
	if err != nil {
		return candidate{}, fmt.Errorf("%s: %w", file.Path, err)
	}
	c := candidate{
		Container:    container,
		Product:      "ubuntu-core",
		Release:      series.String(),
		Project:      "ubuntu-core",
		Subproject:   "",
		Version:      parsed.version,
		Architecture: parsed.architecture,
		Extension:    parsed.extension,
		Source:       file.Path,
		Kind:         KindArtifact,
		primary:      true,
	}
	if t.isCompanion(file.Path) {
		c.Kind = KindCompanion
		c.primary = false
	}
	return c, nil
}

// containerForDir resolves the series codename for a release directory that
// is either a version (24.04) or already a codename (noble).
func (t *Translator) containerForDir(dir, artifactVersion string) (string, error) {
	version, isVersion := images.ParseVersion(dir)
	if !isVersion {
		if looksVersionLike(dir) {
			// A milestone directory such as 24.04-beta still belongs to a
			// versioned series; only its canonical release keeps the suffix.
			series, ok := seriesOf(artifactVersion)
			if !ok {
				return "", fmt.Errorf("directory %q has no resolvable series", dir)
			}
			return t.containerForSeries(series)
		}
		series, ok := t.series[dir]
		if !ok && t.catalog != nil {
			series, ok = t.catalog.Resolve(dir)
		}
		if ok {
			if want, ok := seriesOf(artifactVersion); ok && want != series {
				return "", fmt.Errorf("directory %q is series %v, artifact is series %v", dir, series, want)
			}
		}
		return dir, nil
	}
	series, ok := version.Series()
	if !ok {
		return "", fmt.Errorf("directory %q has no year.month series", dir)
	}
	if want, ok := seriesOf(artifactVersion); ok && want != series {
		return "", fmt.Errorf("directory %q is series %v, artifact is series %v", dir, series, want)
	}
	return t.containerForSeries(series)
}

func looksVersionLike(dir string) bool {
	return dir != "" && dir[0] >= '0' && dir[0] <= '9'
}

func (t *Translator) containerForSeries(series images.Series) (string, error) {
	if codename := t.codenames[series]; codename != "" {
		return codename, nil
	}
	if t.catalog != nil {
		if codenames := t.catalog.Codenames(series); len(codenames) > 0 {
			return codenames[0], nil
		}
	}
	return "", fmt.Errorf("no container known for series %v", series)
}

// coreSeries maps a ubuntu-core major version (24) to the release series it
// tracks. The LTS month is preferred when the catalog knows more than one
// series with the same year.
func (t *Translator) coreSeries(major string) (images.Series, error) {
	version, ok := images.ParseVersion(major)
	if !ok || len(version) != 1 {
		return images.Series{}, fmt.Errorf("core version %q is not a major version", major)
	}
	seen := make(map[images.Series]bool)
	var candidates []images.Series
	add := func(series images.Series) {
		if series.Major != version[0] || seen[series] {
			return
		}
		seen[series] = true
		candidates = append(candidates, series)
	}
	if t.catalog != nil {
		for _, series := range t.catalog.Series() {
			add(series)
		}
	}
	for series := range t.codenames {
		add(series)
	}
	if len(candidates) == 0 {
		return images.Series{}, fmt.Errorf("no series known for ubuntu-core %s", major)
	}
	slices.SortFunc(candidates, func(a, b images.Series) int { return a.Compare(b) })
	for _, series := range candidates {
		if series.Minor == 4 {
			return series, nil
		}
	}
	return candidates[0], nil
}

func seriesOf(version string) (images.Series, bool) {
	// Milestone versions such as 24.04-beta belong to their base series.
	base, _, _ := strings.Cut(version, "-")
	v, ok := images.ParseVersion(base)
	if !ok {
		return images.Series{}, false
	}
	return v.Series()
}

// legacyFields is a parsed historical filename:
//
//	<project>-<version>[-<subproject>]-<arch><extension>
type legacyFields struct {
	project      string
	version      string
	subproject   string
	architecture string
	extension    string
}

// repeatedSubproject mirrors the vfs rule for products whose historical
// release filename repeats their project suffix, such as
// ubuntu-base-24.04.3-base-amd64.tar.gz. The canonical name does not repeat it.
var repeatedSubproject = map[string]string{
	"ubuntu-base":     "base",
	"ubuntu-mini-iso": "mini-iso",
}

// parseLegacyFilename parses a historical cdimage filename. The architecture
// and extension are found from the right, because project and subproject names
// may themselves contain hyphens. The version token anchors the split between
// the project and subproject.
func parseLegacyFilename(name string) (legacyFields, error) {
	stem, arch, ext, ok := splitArchExtension(name)
	if !ok {
		return legacyFields{}, fmt.Errorf("cannot parse architecture and extension from %q", name)
	}
	tokens := strings.Split(stem, "-")
	versionAt := -1
	for i := range tokens {
		if validVersionToken(tokens[i]) {
			versionAt = i
			break
		}
	}
	if versionAt <= 0 {
		return legacyFields{}, fmt.Errorf("cannot parse version from %q", name)
	}
	version, rest := takeVersion(tokens[versionAt:])
	return legacyFields{
		project:      strings.Join(tokens[:versionAt], "-"),
		version:      version,
		subproject:   strings.Join(rest, "-"),
		architecture: arch,
		extension:    ext,
	}, nil
}

// takeVersion consumes one version token, and optionally a known milestone
// suffix such as the beta in 24.04-beta.
func takeVersion(tokens []string) (string, []string) {
	version := tokens[0]
	next := tokens[1:]
	if len(next) > 0 && isMilestone(next[0]) {
		version += "-" + next[0]
		next = next[1:]
	}
	return version, next
}

func isMilestone(s string) bool {
	switch s {
	case "alpha", "beta", "rc":
		return true
	}
	return false
}

func validVersionToken(s string) bool {
	base, milestone, hasMilestone := strings.Cut(s, "-")
	if _, ok := images.ParseVersion(base); !ok {
		return false
	}
	if !hasMilestone {
		return true
	}
	return isMilestone(milestone)
}

// splitArchExtension splits <stem>-<arch>[+variant]<extension> into its parts.
// It tries hyphen positions from the right so an extension or variant that
// itself contains a hyphen is still handled.
func splitArchExtension(name string) (stem, arch, ext string, ok bool) {
	for i := len(name) - 1; i > 0; i-- {
		if name[i] != '-' {
			continue
		}
		arch, ext, ok = parseArchExtension(name[i+1:])
		if ok {
			return name[:i], arch, ext, true
		}
	}
	return "", "", "", false
}

func parseArchExtension(s string) (arch, ext string, ok bool) {
	arch, rest, ok := images.CutArchitecture(s)
	if !ok || (rest != "" && !strings.HasPrefix(rest, ".")) {
		return "", "", false
	}
	return arch, rest, true
}

// primaryExtensions lists the image extensions a companion file can follow.
// Longer extensions come first so .img.xz.manifest splits as .img.xz, not .img
// or .xz.
var primaryExtensions = []string{
	".squashfs", ".img.gz", ".img.xz", ".tar.gz", ".tar.xz", ".qcow2", ".vhdx",
	".iso", ".img", ".wsl", ".tar", ".vhd", ".ova", ".raw", ".zip",
}

// replacementCompanionExtensions lists companion suffixes that replace the
// primary artifact's extension instead of following it, as in
// ubuntu-24.04.5-desktop-amd64.manifest next to the .iso of the same name.
var replacementCompanionExtensions = []string{
	".manifest", ".list", ".metalink", ".jigdo", ".template", ".model-assertion",
}

func isPrimaryExtension(ext string) bool {
	for _, primary := range primaryExtensions {
		if ext == primary {
			return true
		}
	}
	return false
}

func isReplacementCompanion(ext string) bool {
	for _, companion := range replacementCompanionExtensions {
		if ext == companion {
			return true
		}
	}
	return false
}

type companionKey struct {
	dir  string
	stem string
}

// companionBases maps every companion source path to the primary artifact it
// accompanies. Append-style companions (.iso.zsync, .iso.torrent) name their
// primary directly; replacements (.manifest, .list, .model-assertion) are
// matched to the primary image with the same stem in the same directory, which
// is the only way to resolve them from the inventory.
func companionBases(files []SourceFile) map[string]string {
	selected := Select(files)

	primaries := make(map[companionKey]map[string]SourceFile)
	for _, file := range selected {
		if IsChecksum(file.Path) {
			continue
		}
		stem, _, ext, ok := splitArchExtension(baseName(file.Path))
		if !ok || !isPrimaryExtension(ext) {
			continue
		}
		key := companionKey{dir: dirName(file.Path), stem: stem}
		if primaries[key] == nil {
			primaries[key] = make(map[string]SourceFile)
		}
		primaries[key][ext] = file
	}

	bases := make(map[string]string)
	for _, file := range selected {
		if IsChecksum(file.Path) {
			continue
		}
		if base, ok := companionBasePath(file.Path); ok {
			bases[file.Path] = base
			continue
		}
		stem, _, ext, ok := splitArchExtension(baseName(file.Path))
		if !ok || !isReplacementCompanion(ext) {
			continue
		}
		byExtension := primaries[companionKey{dir: dirName(file.Path), stem: stem}]
		for _, primary := range primaryExtensions {
			if candidate, ok := byExtension[primary]; ok {
				bases[file.Path] = candidate.Path
				break
			}
		}
	}
	return bases
}

// companionBasePath returns the source path of the primary artifact an
// append-style companion file follows, such as the .iso before a .iso.zsync.
// Companions that replace the extension are resolved from the inventory by
// companionBases.
func companionBasePath(path string) (string, bool) {
	name := baseName(path)
	_, _, ext, ok := splitArchExtension(name)
	if !ok {
		return "", false
	}
	for _, primary := range primaryExtensions {
		if ext == primary {
			return "", false
		}
		if !strings.HasPrefix(ext, primary+".") {
			continue
		}
		base := name[:len(name)-len(ext)] + primary
		dir := dirName(path)
		if dir != "" {
			base = dir + "/" + base
		}
		return base, true
	}
	return "", false
}
