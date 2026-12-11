package cdimage

import (
	"fmt"
	"log/slog"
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
	// KindMetadata is the generated .metadata.json companion that describes
	// an image artifact.
	KindMetadata
)

func (k TargetKind) String() string {
	switch k {
	case KindArtifact:
		return "artifact"
	case KindCompanion:
		return "companion"
	case KindChecksum:
		return "checksum"
	case KindMetadata:
		return "metadata"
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

// Target is one canonical object the sync plans to create. Source is the
// source-relative path; SourceName identifies the configured source it belongs
// to and Layout selects the grammar used to verify it.
type Target struct {
	Container  string
	Object     string
	Source     string
	SourceName string
	Layout     string
	Kind       TargetKind
	Serial     images.Serial
	Product    string
	Release    string
}

// Translator maps released cdimage paths onto canonical object names. The
// catalog supplies series codenames for paths that only carry a version; the
// source inventory can also teach it codenames, which matters on a first sync
// when the store is still empty.
type Translator struct {
	catalog    *images.Catalog
	codenames  map[images.Series]string
	series     map[string]images.Series
	companions map[string]string // companion source key -> primary source key
	logger     *slog.Logger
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
		sp, err := classifyPath(file.Layout, file.Path)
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

// companionBase returns the source key of the primary artifact a companion
// accompanies. It prefers the inventory-derived mapping, which also resolves
// companion names that replace the primary extension (.manifest next to .iso),
// and falls back to the naming convention for callers that translate a single
// file.
func (t *Translator) companionBase(file SourceFile) (string, bool) {
	if base, ok := t.companions[file.key()]; ok {
		return base, true
	}
	return companionBaseKey(file)
}

// isCompanion reports whether file accompanies another source artifact.
func (t *Translator) isCompanion(file SourceFile) bool {
	_, ok := t.companionBase(file)
	return ok
}

// companionBaseKey derives the primary key from a companion path using the
// append-style naming convention, within the companion's own source.
func companionBaseKey(file SourceFile) (string, bool) {
	base, ok := companionBasePath(file.Path)
	if !ok {
		return "", false
	}
	return sourceKey(file.Source, base), true
}

// companionExtension returns the canonical extension a companion keeps once
// attached to its primary artifact. The extension is always appended to the
// primary's full name with its extension, so a replacement-style .manifest next
// to an .iso becomes .iso.manifest, and an appended .iso.torrent stays
// .iso.torrent.
func (t *Translator) companionExtension(file SourceFile) (string, bool) {
	base, ok := t.companionBase(file)
	if !ok {
		return "", false
	}
	primaryPath := base
	if file.Source != "" {
		prefix := file.Source + "\x00"
		if !strings.HasPrefix(primaryPath, prefix) {
			return "", false
		}
		primaryPath = strings.TrimPrefix(primaryPath, prefix)
	}
	_, _, primaryExt, ok := splitArchExtension(baseName(primaryPath))
	if !ok {
		return "", false
	}
	_, _, companionExt, ok := splitArchExtension(baseName(file.Path))
	if !ok {
		return "", false
	}
	if strings.HasPrefix(companionExt, primaryExt+".") {
		return companionExt, true
	}
	return primaryExt + companionExt, true
}

// markCompanion records that c is a companion of another artifact and gives it
// the canonical extension built from the primary's extension and the
// companion's own suffix.
func (t *Translator) markCompanion(c *candidate, file SourceFile) {
	if !t.isCompanion(file) {
		return
	}
	c.Kind = KindCompanion
	c.primary = false
	if extension, ok := t.companionExtension(file); ok {
		c.Extension = extension
	}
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

// Deduplicate keeps one representative per canonical primary-artifact identity.
// Several sources and several historical old-releases path shapes can name the
// same artifact; resolving that during planning avoids duplicate downloads and
// uploads. The representative is chosen by configured source order, then by a
// directory that publishes SHA256SUMS, then a regular file over a symlink, and
// finally by lexicographic path. Companions are kept only for the chosen
// representative.
func (t *Translator) Deduplicate(files []SourceFile) []SourceFile {
	t.ensureCompanions(files)
	selected := Select(files)

	type entry struct {
		file      SourceFile
		candidate candidate
	}
	groups := make(map[string][]entry)
	failed := make(map[string]bool)
	for _, file := range selected {
		if IsChecksum(file.Path) || t.isCompanion(file) {
			continue
		}
		// A replacement-style companion without a matching image in the
		// inventory is an orphan; it must not become a primary artifact.
		if isReplacementCompanionPath(file.Path) {
			continue
		}
		c, err := t.candidate(file)
		if err != nil || !c.primary {
			// Keep untranslatable files so Plan can report them as issues.
			failed[file.key()] = true
			continue
		}
		key := c.identity()
		groups[key] = append(groups[key], entry{file: file, candidate: c})
	}

	sums := t.sumsSource(files)
	chosen := make(map[string]bool)
	for _, entries := range groups {
		slices.SortFunc(entries, func(a, b entry) int {
			return compareRepresentative(a.file, b.file, sums)
		})
		chosen[entries[0].file.key()] = true
	}

	out := make([]SourceFile, 0, len(selected))
	for _, file := range selected {
		if IsChecksum(file.Path) {
			out = append(out, file)
			continue
		}
		if t.isCompanion(file) {
			base, _ := t.companionBase(file)
			if chosen[base] {
				out = append(out, file)
			}
			continue
		}
		if chosen[file.key()] || failed[file.key()] {
			out = append(out, file)
		}
	}
	return out
}

// sumsSource reports which source directories publish SHA256SUMS. It is used
// only to rank duplicate representatives.
func (t *Translator) sumsSource(files []SourceFile) map[string]bool {
	sums := make(map[string]bool)
	for _, file := range files {
		if baseName(file.Path) == "SHA256SUMS" {
			sums[sourceKey(file.Source, dirName(file.Path))] = true
		}
	}
	return sums
}

func compareRepresentative(a, b SourceFile, sums map[string]bool) int {
	if a.SourceOrder != b.SourceOrder {
		if a.SourceOrder < b.SourceOrder {
			return -1
		}
		return 1
	}
	aSums := sums[sourceKey(a.Source, dirName(a.Path))]
	bSums := sums[sourceKey(b.Source, dirName(b.Path))]
	if aSums != bSums {
		if aSums {
			return -1
		}
		return 1
	}
	if a.IsLink != b.IsLink {
		if !a.IsLink {
			return -1
		}
		return 1
	}
	if n := strings.Compare(a.Source, b.Source); n != 0 {
		return n
	}
	return strings.Compare(a.Path, b.Path)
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
	SourceName   string
	Layout       string
	Kind         TargetKind
	primary      bool // an image artifact, not a companion
}

// object returns the canonical object name:
// {release}/{product}/{project}[_{subproject}]_{version}_{arch}{ext}. The
// build ID is not part of the name; it is recorded in the metadata companion.
func (c candidate) object() string {
	parts := []string{c.Project}
	if c.Subproject != "" {
		parts = append(parts, c.Subproject)
	}
	parts = append(parts, c.Version, c.Architecture)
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
		Container:  c.Container,
		Object:     c.object(),
		Source:     c.Source,
		SourceName: c.SourceName,
		Layout:     c.Layout,
		Kind:       c.Kind,
		Serial:     serial,
		Product:    c.Product,
		Release:    c.Release,
	}
}

func (t *Translator) candidate(file SourceFile) (candidate, error) {
	if file.IsDir {
		return candidate{}, fmt.Errorf("%s: is a directory", file.Path)
	}
	if file.IsLink && !file.LinkResolved {
		return candidate{}, fmt.Errorf("%s: is an unresolved symlink", file.Path)
	}
	if IsChecksum(file.Path) {
		return candidate{}, fmt.Errorf("%s: checksum files are expanded per artifact", file.Path)
	}
	sp, err := classifyPath(file.Layout, file.Path)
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

	product := normaliseProduct(sp.product)
	project := parsed.project
	subproject := parsed.subproject
	// Some historical ubuntu-server directories repeat the product in the
	// filename. Keep the canonical ubuntu-server product in that case.
	if sp.product == "ubuntu-server" && parsed.project == "ubuntu-server" {
		product = "ubuntu-server"
		project = "ubuntu-server"
		if subproject == "server" {
			subproject = ""
		}
	}
	if product == "ubuntu" && parsed.project == "ubuntu" {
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
		SourceName:   file.Source,
		Layout:       file.Layout,
		Kind:         KindArtifact,
		primary:      true,
	}
	t.markCompanion(&c, file)
	return c, nil
}

// normaliseProduct maps a source product directory onto the canonical product
// family. releases.ubuntu.com and the old ports trees publish the official
// images under the ubuntu product.
func normaliseProduct(product string) string {
	switch product {
	case "releases", "ports", "ubuntu-server":
		return "ubuntu"
	}
	return product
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
		SourceName:   file.Source,
		Layout:       file.Layout,
		Kind:         KindArtifact,
		primary:      true,
	}
	t.markCompanion(&c, file)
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

// isReplacementCompanionPath reports whether path has a companion extension
// that replaces an image extension, such as .manifest next to .iso.
func isReplacementCompanionPath(path string) bool {
	_, _, ext, ok := splitArchExtension(baseName(path))
	return ok && isReplacementCompanion(ext)
}

type companionKey struct {
	source string
	dir    string
	stem   string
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
		key := companionKey{source: file.Source, dir: dirName(file.Path), stem: stem}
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
			bases[file.key()] = sourceKey(file.Source, base)
			continue
		}
		stem, _, ext, ok := splitArchExtension(baseName(file.Path))
		if !ok || !isReplacementCompanion(ext) {
			continue
		}
		byExtension := primaries[companionKey{source: file.Source, dir: dirName(file.Path), stem: stem}]
		for _, primary := range primaryExtensions {
			if candidate, ok := byExtension[primary]; ok {
				bases[file.key()] = candidate.key()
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
