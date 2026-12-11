package vfs

import (
	"context"
	"fmt"
	"io/fs"
	"slices"
	"strings"
	"sync"

	"github.com/ubuntu/ubimi/internal/images"
	"github.com/ubuntu/ubimi/internal/index"
	"github.com/ubuntu/ubimi/internal/storage"
)

// Layout identifies a legacy tree layout exposed over rsync. The object store
// itself keeps the new canonical layout: one container per series, named after
// the series codename, holding {release}/{product}/{path} object names.
type Layout string

const (
	// LayoutImages exposes the canonical images tree unchanged.
	LayoutImages Layout = "images"
	// LayoutCDImage exposes the old cdimage.ubuntu.com tree.
	LayoutCDImage Layout = "cdimage"
	// LayoutReleases exposes the old releases.ubuntu.com tree.
	LayoutReleases Layout = "releases"
	// LayoutOldReleases exposes the old-releases.ubuntu.com/releases archive.
	LayoutOldReleases Layout = "old-releases"
)

// Layouts lists every known layout. It is the single registry the HTTP host
// table, the rsync modules and the configuration validation all refer to.
func Layouts() []Layout {
	return []Layout{LayoutCDImage, LayoutReleases, LayoutOldReleases, LayoutImages}
}

// ParseLayout returns the layout with the given module name.
func ParseLayout(name string) (Layout, bool) {
	for _, l := range Layouts() {
		if l == Layout(name) {
			return l, true
		}
	}
	return "", false
}

// virtual translates a canonical object name in container to the paths this
// layout exposes. The projection is derived from the parsed object: the
// release series names the legacy directory, both by version and by the
// container's codename wherever the legacy tree keeps both, and artifact names
// are rebuilt in the historical hyphen-separated form from their parsed
// project, subproject, version, architecture and extension.
//
// The images layout instead keeps the canonical tree, prefixed with the
// object's per-series container so that the containers stay visible.
func (l Layout) virtual(container, name string) []string {
	paths := l.virtualObject(container, name)
	// Upstream publishes some companions with the image extension replaced,
	// such as ubuntu.manifest next to ubuntu.iso. Their canonical names keep
	// the full image name, so expose the replacement spelling as an alias.
	if l != LayoutImages {
		if alias, ok := companionReplacementName(name); ok {
			paths = append(paths, l.virtualObject(container, alias)...)
		}
	}
	return paths
}

// virtualObject is virtual without the replacement-companion aliases.
func (l Layout) virtualObject(container, name string) []string {
	if name == "" || name == "." || !fs.ValidPath(name) {
		return nil
	}
	if l == LayoutImages {
		return []string{container + "/" + name}
	}
	if !strings.Contains(name, "/") {
		return []string{name} // shared root files such as HEADER.html
	}

	obj, ok := images.Parse(container, name)
	if !ok {
		return nil
	}
	series, versioned := obj.Series()

	switch l {
	case LayoutReleases:
		switch obj.Product {
		case "ubuntu":
			return expand(releaseDirs(series, versioned, container), func(d string) string {
				return d + "/" + releaseName(obj)
			})
		case "ubuntu-server", "ubuntu-wsl":
			// releases.ubuntu.com publishes server and WSL images under the
			// ubuntu product, keyed by both version and codename.
			return expand(releaseDirs(series, versioned, container), func(d string) string {
				return d + "/" + releasedName(obj)
			})
		case "netboot":
			// releases.ubuntu.com keys netboot by version.
			if versioned {
				return []string{series.String() + "/netboot/" + obj.Path}
			}
			if container != "" {
				return []string{container + "/netboot/" + obj.Path}
			}
		}

	case LayoutOldReleases:
		dirs := oldReleaseDirs(obj, series, versioned, container)
		switch obj.Product {
		case "ubuntu", "ubuntu-server", "ubuntu-wsl":
			name := releaseName(obj)
			if obj.Product != "ubuntu" {
				name = releasedName(obj)
			}
			var paths []string
			paths = append(paths, expand(dirs, func(d string) string { return d + "/" + name })...)
			paths = append(paths, expand(dirs, func(d string) string {
				return "releases/" + d + "/release/" + name
			})...)
			paths = append(paths, expand(dirs, func(d string) string {
				return "ports/releases/" + d + "/release/" + name
			})...)
			return paths
		default:
			name := releaseName(obj)
			var paths []string
			paths = append(paths, expand(dirs, func(d string) string {
				return obj.Product + "/" + d + "/" + name
			})...)
			paths = append(paths, expand(dirs, func(d string) string {
				return obj.Product + "/" + d + "/release/" + name
			})...)
			paths = append(paths, expand(dirs, func(d string) string {
				return obj.Product + "/releases/" + d + "/release/" + name
			})...)
			paths = append(paths, expand(dirs, func(d string) string {
				return obj.Product + "/ports/releases/" + d + "/release/" + name
			})...)
			return paths
		}

	case LayoutCDImage:
		switch obj.Product {
		case "ubuntu-core":
			if versioned {
				return []string{fmt.Sprintf("ubuntu-core/%d/stable/current/%s", series.Major, coreName(obj))}
			}
		case "ubuntu-server", "ubuntu-wsl":
			var paths []string
			// Keep the old daily projection for data that predates the
			// released-artifact sync.
			if d := releaseDir(series, versioned, container); d != "" {
				channel := "daily-live"
				if obj.Product == "ubuntu-server" && strings.Contains(obj.Path, "preinstalled") {
					channel = "daily-preinstalled"
				}
				paths = append(paths, obj.Product+"/"+d+"/"+channel+"/current/"+dailyName(obj, d))
			}
			// Released artifacts are published under the ubuntu product, by
			// both version and codename.
			paths = append(paths, expand(releaseDirs(series, versioned, container), func(d string) string {
				return "ubuntu/releases/" + d + "/release/" + releasedName(obj)
			})...)
			return paths
		case "netboot":
			// cdimage.ubuntu.com keys netboot by codename.
			if container != "" {
				return []string{"netboot/" + container + "/" + obj.Path}
			}
			if versioned {
				return []string{"netboot/" + series.String() + "/" + obj.Path}
			}
		default:
			return expand(releaseDirs(series, versioned, container), func(d string) string {
				return obj.Product + "/releases/" + d + "/release/" + releaseName(obj)
			})
		}
	}
	return nil
}

// replacementCompanionExtensions lists companion suffixes upstream publishes
// in place of the image extension, such as ubuntu.manifest next to ubuntu.iso.
var replacementCompanionExtensions = []string{
	".manifest", ".list", ".metalink", ".jigdo", ".template", ".model-assertion",
}

// replacementPrimaryExtensions lists the image extensions a replacement
// companion can follow in a canonical name. It mirrors the artifact grammar
// used by the synchronizer.
var replacementPrimaryExtensions = []string{
	".squashfs", ".img.gz", ".img.xz", ".tar.gz", ".tar.xz", ".qcow2", ".vhdx",
	".iso", ".img", ".wsl", ".tar", ".vhd", ".ova", ".raw", ".zip",
}

// companionReplacementName rewrites a canonical companion name that attaches a
// replacement companion suffix to the image's full name, such as
// ubuntu_..._serial.iso.manifest, to the legacy canonical spelling
// ubuntu_..._serial.manifest that names the same object upstream.
func companionReplacementName(name string) (string, bool) {
	obj, ok := images.Parse("", name)
	if !ok {
		return "", false
	}
	ext := obj.Extension
	for _, companion := range replacementCompanionExtensions {
		if ext == companion || !strings.HasSuffix(ext, companion) {
			continue
		}
		primary := strings.TrimSuffix(ext, companion)
		if !slices.Contains(replacementPrimaryExtensions, primary) {
			continue
		}
		return strings.TrimSuffix(name, ext) + companion, true
	}
	return "", false
}

// Virtual returns the paths layout l exposes for the canonical object name in
// container. It is the exported form of the forward projection, used by the
// cdimage sync to check that every uploaded object round-trips to the source
// path it was translated from.
func (l Layout) Virtual(container, name string) []string {
	return l.virtual(container, name)
}

// legacyName joins the non-empty parts into the historical hyphen-separated
// cdimage filename and appends the artifact extension. It carries the canonical
// path unchanged when the object is not an artifact (shared metadata, netboot
// trees and so on).
func legacyName(obj images.Object, parts ...string) string {
	if obj.Project == "" {
		return obj.Path
	}
	var b strings.Builder
	for _, part := range parts {
		if part == "" {
			continue
		}
		if b.Len() > 0 {
			b.WriteByte('-')
		}
		b.WriteString(part)
	}
	b.WriteString(obj.Extension)
	return b.String()
}

// repeatedSubproject names the projects whose historical release filenames
// repeat their project suffix as the subproject, such as
// ubuntu-base-24.04.3-base-amd64.tar.gz. The canonical name does not repeat it.
var repeatedSubproject = map[string]string{
	"ubuntu-base":     "base",
	"ubuntu-mini-iso": "mini-iso",
}

// releaseName reconstructs <project>-<version>[-<subproject>]-<arch><ext>, the
// filename used by the release trees.
func releaseName(obj images.Object) string {
	subproject := obj.Subproject
	if subproject == "" {
		subproject = repeatedSubproject[obj.Product]
	}
	return legacyName(obj, obj.Project, obj.Version, subproject, obj.Architecture)
}

// dailyName reconstructs the daily cdimage filenames, which are keyed by the
// series codename and put the project role last:
// <codename>[-<subproject>]-<role>-<arch><ext>.
func dailyName(obj images.Object, codename string) string {
	role := obj.Project
	if suffix, ok := strings.CutPrefix(obj.Project, "ubuntu-"); ok {
		role = suffix
	}
	return legacyName(obj, codename, obj.Subproject, role, obj.Architecture)
}

// releasedName reconstructs the filename cdimage.ubuntu.com uses for a
// released ubuntu-server or ubuntu-wsl artifact:
//
//	ubuntu-<version>-<subproject>-server-<arch><ext>
//	ubuntu-<version>-wsl-<arch><ext>
func releasedName(obj images.Object) string {
	if obj.Product == "ubuntu-wsl" {
		return legacyName(obj, "ubuntu", obj.Version, "wsl", obj.Architecture)
	}
	return legacyName(obj, "ubuntu", obj.Version, obj.Subproject, "server", obj.Architecture)
}

// coreName reconstructs <project>[-<subproject>]-<version>-<arch><ext>, such
// as ubuntu-core-24-amd64.img.xz.
func coreName(obj images.Object) string {
	return legacyName(obj, obj.Project, obj.Subproject, obj.Version, obj.Architecture)
}

// aliases returns other virtual paths that name the same object but are not
// materialised by virtual, such as the dated build directories the cdimage
// tree keeps alongside its "current" one.
func (l Layout) aliases(name string) []string {
	if l != LayoutCDImage {
		return nil
	}
	parts := strings.Split(name, "/")
	if len(parts) < 5 || parts[3] == "current" {
		return nil
	}
	daily := strings.HasPrefix(parts[2], "daily-")
	stable := parts[0] == "ubuntu-core" && parts[2] == "stable"
	if !daily && !stable {
		return nil
	}
	parts[3] = "current"
	return []string{strings.Join(parts, "/")}
}

// releaseDirs returns the directory names a legacy tree uses for a series: its
// version and, where different, the container's codename.
func releaseDirs(series images.Series, versioned bool, codename string) []string {
	var dirs []string
	if versioned {
		dirs = append(dirs, series.String())
	}
	if codename != "" && (!versioned || codename != series.String()) {
		dirs = append(dirs, codename)
	}
	return dirs
}

// oldReleaseDirs returns the directory names the old-releases archive uses for
// a series: its version, the container's codename, and the point release where
// the source tree keeps a top-level symlink for it.
func oldReleaseDirs(obj images.Object, series images.Series, versioned bool, codename string) []string {
	dirs := releaseDirs(series, versioned, codename)
	if versioned {
		if point := obj.Release.String(); point != "" && !slices.Contains(dirs, point) {
			dirs = append(dirs, point)
		}
	}
	return dirs
}

// releaseDir returns the single directory a legacy tree uses where only one is
// meaningful: the codename where the tree is keyed by codename, else the
// version.
func releaseDir(series images.Series, versioned bool, codename string) string {
	if codename != "" {
		return codename
	}
	if versioned {
		return series.String()
	}
	return ""
}

// expand maps each directory to a virtual path.
func expand(dirs []string, format func(string) string) []string {
	out := make([]string, 0, len(dirs))
	for _, d := range dirs {
		out = append(out, format(d))
	}
	return out
}

// View is a read-only fs.FS exposing the canonical images tree through a
// legacy layout. The canonical tree is spread across the object store's
// containers: the container is the series codename and each object's name is
// {release}/{product}/{path}.
//
// The projection is materialised eagerly, once per index snapshot: the first
// access after an index refresh rebuilds the virtual path table from the
// shared Catalog's index.
type View struct {
	fsView
	idx    *index.Index
	cat    *Catalog // shared semantic model of the canonical tree
	layout Layout

	mu      sync.RWMutex
	version uint64
	loaded  bool
	objects map[string]canonicalObject // virtual path -> object
	links   map[string]string          // virtual path -> symlink target
	names   []string
	facets  Facets // distinct filter values carried by the objects

	// The latest namespace is an overlay: it presents each product's newest
	// release (and its codename-based aliases) under {container}/latest
	// without exposing those aliases in the real release directories.
	latestRoots   map[string]string          // {container}/latest -> release the symlink names
	latestObjects map[string]canonicalObject // {container}/latest/... -> object
	latestLinks   map[string]string          // {container}/latest/... -> symlink target
	latestNames   []string
}

// View returns a view of the canonical images tree through layout l, reading
// structure from the catalog's index and contents from st. Streams are opened
// with ctx so that shutdown cancels in-flight transfers.
func (c *Catalog) View(ctx context.Context, st storage.Storage, l Layout) *View {
	v := &View{
		fsView: fsView{ctx: ctx, st: st},
		idx:    c.idx,
		cat:    c,
		layout: l,
	}
	v.m = v
	return v
}

// resolve implements pathMapper.
func (v *View) resolve(name string) (mapping, bool) {
	if !fs.ValidPath(name) {
		return mapping{}, false
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	v.ensureLocked()
	path, ok := v.followLocked(name)
	if !ok {
		return mapping{}, false
	}
	if obj, ok := v.lookupLocked(path); ok {
		return mapping{obj: obj, path: path}, true
	}
	files, dirs := v.childrenLocked(path)
	if len(files) > 0 || len(dirs) > 0 || path == "." {
		return mapping{dir: true, path: path}, true
	}
	return mapping{}, false
}

// entries implements pathMapper.
func (v *View) entries(name string) []fs.DirEntry {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.ensureLocked()
	if path, ok := v.followLocked(name); ok {
		name = path
	}
	return v.entriesLocked(name)
}

// followLocked resolves symlinks in name, returning the virtual path they lead
// to. Links may point at directories or objects, and may chain.
func (v *View) followLocked(name string) (string, bool) {
	if name == "." {
		return ".", true
	}
	pending := strings.Split(name, "/")
	var resolved []string
	hops := 0
	for len(pending) > 0 {
		part := pending[0]
		pending = pending[1:]
		switch part {
		case "", ".":
			continue
		case "..":
			if len(resolved) == 0 {
				return "", false
			}
			resolved = resolved[:len(resolved)-1]
			continue
		}
		resolved = append(resolved, part)
		path := strings.Join(resolved, "/")
		// The latest root stays a virtual directory. It is still reported as
		// a symlink by ReadLink/Lstat, but following it would bypass the
		// overlay that carries the codename-based aliases.
		if _, ok := v.latestRoots[path]; ok {
			continue
		}
		target, ok := v.links[path]
		if !ok {
			target, ok = v.latestLinks[path]
		}
		if !ok {
			continue
		}
		hops++
		if hops > 40 {
			return "", false
		}
		resolved = resolved[:len(resolved)-1]
		pending = append(strings.Split(target, "/"), pending...)
	}
	if len(resolved) == 0 {
		return ".", true
	}
	return strings.Join(resolved, "/"), true
}

// readLink implements linkMapper.
func (v *View) readLink(name string) (string, bool) {
	if !fs.ValidPath(name) {
		return "", false
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	v.ensureLocked()
	return v.readLinkLocked(name)
}

// readLinkLocked returns the target of the symlink at name. Symlinks in the
// parent components are followed, but the final component is not.
func (v *View) readLinkLocked(name string) (string, bool) {
	if name == "." {
		return "", false
	}
	dir, file := "", name
	if i := strings.LastIndexByte(name, '/'); i >= 0 {
		dir, file = name[:i], name[i+1:]
	}
	parent := "."
	if dir != "" {
		resolved, ok := v.followLocked(dir)
		if !ok {
			return "", false
		}
		parent = resolved
	}
	path := file
	if parent != "." {
		path = parent + "/" + file
	}
	if target, ok := v.links[path]; ok {
		return target, true
	}
	target, ok := v.latestLinks[path]
	return target, ok
}

// lstat implements linkMapper.
func (v *View) lstat(name string) (fs.FileInfo, bool) {
	if !fs.ValidPath(name) {
		return nil, false
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	v.ensureLocked()
	target, ok := v.readLinkLocked(name)
	if !ok {
		return nil, false
	}
	return symlinkInfo(base(name), target), true
}

// Resolve returns the storage container and object name backing the virtual
// path, reporting whether the path names an indexed object. It is used by
// frontends that redirect to the object store rather than stream the bytes.
func (v *View) Resolve(name string) (container, object string, ok bool) {
	m, ok := v.resolve(name)
	if !ok || m.dir {
		return "", "", false
	}
	return m.obj.container, m.obj.object.Name, true
}

// Resolution describes a resolved path in a view: the indexed object it names,
// the entries of the directory it names, or a symlink.
type Resolution struct {
	Container string         // set when the path names an indexed object
	Object    storage.Object // ditto
	Entries   []fs.DirEntry  // set when the path names a directory

	Link   string // literal target when the path names a symlink
	Target string // resolved virtual path the symlink points at
}

// IsObject reports whether the path names an indexed object rather than a
// directory or symlink.
func (r Resolution) IsObject() bool { return r.Entries == nil && r.Link == "" }

// IsLink reports whether the path itself names a symlink.
func (r Resolution) IsLink() bool { return r.Link != "" }

// ResolvePath resolves a virtual path to the canonical object backing it, the
// entries of the directory it names, or the symlink it is, reporting whether
// the path exists at all. It is the single lookup the HTTP listener needs:
// object requests redirect to the store, directories render their entries, and
// symlinks redirect to their target.
func (v *View) ResolvePath(name string) (Resolution, bool) {
	if !fs.ValidPath(name) {
		return Resolution{}, false
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	v.ensureLocked()
	if name == "." {
		return Resolution{Entries: v.entriesLocked(name)}, true
	}
	if target, ok := v.readLinkLocked(name); ok {
		if _, root := v.latestRoots[name]; !root {
			path, ok := v.followLocked(name)
			if !ok {
				return Resolution{}, false
			}
			return Resolution{Link: target, Target: path}, true
		}
	}
	path, ok := v.followLocked(name)
	if !ok {
		return Resolution{}, false
	}
	if obj, ok := v.lookupLocked(path); ok {
		return Resolution{Container: obj.container, Object: obj.object}, true
	}
	files, dirs := v.childrenLocked(path)
	if len(files) == 0 && len(dirs) == 0 && path != "." {
		return Resolution{}, false
	}
	return Resolution{Entries: v.entriesLocked(path)}, true
}

// lookupLocked resolves a virtual path to its canonical object. Most paths are
// materialised directly by the layout projection; a few legacy aliases (dated
// build directories) are normalised to their materialised equivalent first.
func (v *View) lookupLocked(name string) (canonicalObject, bool) {
	if obj, ok := v.objects[name]; ok {
		return obj, true
	}
	if obj, ok := v.latestObjects[name]; ok {
		return obj, true
	}
	for _, alias := range v.layout.aliases(name) {
		if obj, ok := v.objects[alias]; ok {
			return obj, true
		}
	}
	return canonicalObject{}, false
}

func (v *View) ensureLocked() {
	version := v.idx.Version()
	if v.loaded && v.version == version {
		return
	}
	objects := make(map[string]canonicalObject)
	series := make(map[string]struct{})
	projects := make(map[string]struct{})
	architectures := make(map[string]struct{})
	for _, container := range v.idx.Containers() {
		if legacyContainers[container] {
			continue
		}
		for _, obj := range v.idx.Objects(container) {
			series[container] = struct{}{}
			cobj := canonicalObject{container: container, object: obj}
			if o, ok := images.Parse(container, obj.Name); ok {
				cobj.release = o.Release
				cobj.serial, _ = o.Serial()
				if o.Project != "" {
					projects[o.Project] = struct{}{}
				}
				if o.Architecture != "" {
					architectures[o.Architecture] = struct{}{}
				}
			}
			for _, name := range v.layout.virtual(container, obj.Name) {
				if name == "" || !fs.ValidPath(name) {
					continue
				}
				// A legacy path can be shared by several releases or builds
				// of a series (e.g. per-point SHA256SUMS); keep the newest.
				if prev, ok := objects[name]; ok && !cobj.newerThan(prev) {
					continue
				}
				objects[name] = cobj
			}
		}
	}
	switch v.layout {
	case LayoutCDImage, LayoutReleases, LayoutOldReleases:
		addChecksumAliases(objects)
	}
	roots := make(map[string]string)
	latestObjects := make(map[string]canonicalObject)
	latestLinks := make(map[string]string)
	links := make(map[string]string)
	if v.layout == LayoutImages {
		roots, latestObjects, latestLinks = v.latestOverlayLocked(objects)
		for name, target := range roots {
			links[name] = target
		}
	}
	names := make([]string, 0, len(objects)+len(links))
	for name := range objects {
		names = append(names, name)
	}
	for name := range links {
		names = append(names, name)
	}
	slices.Sort(names)
	latestNames := make([]string, 0, len(latestObjects)+len(latestLinks))
	for name := range latestObjects {
		latestNames = append(latestNames, name)
	}
	for name := range latestLinks {
		latestNames = append(latestNames, name)
	}
	slices.Sort(latestNames)
	v.objects = objects
	v.links = links
	v.names = names
	v.latestRoots = roots
	v.latestObjects = latestObjects
	v.latestLinks = latestLinks
	v.latestNames = latestNames
	v.facets = Facets{
		Series:        sortedSet(series),
		Projects:      sortedSet(projects),
		Architectures: sortedSet(architectures),
	}
	v.version = version
	v.loaded = true
}

// latestOverlayLocked builds the canonical layout's virtual latest folder. It
// contains each product's newest release, plus codename-based aliases of that
// release's artifacts. When the same artifact was rebuilt, only its newest
// serial appears. The aliases live only in this overlay, never in the real
// release directories. latestRoots keeps the "latest" symlinks of each series
// container.
func (v *View) latestOverlayLocked(objects map[string]canonicalObject) (latestRoots map[string]string, latestObjects map[string]canonicalObject, latestLinks map[string]string) {
	latestRoots = make(map[string]string)
	latestObjects = make(map[string]canonicalObject)
	latestLinks = make(map[string]string)
	catalog := v.cat.Load()

	for _, container := range v.idx.Containers() {
		if legacyContainers[container] {
			continue
		}
		series, ok := catalog.ResolveContainer(container)
		if !ok {
			continue
		}
		latest, ok := catalog.LatestRelease(series)
		if !ok {
			continue
		}
		files, dirs := v.idx.Children(container, latest.String())
		if len(files) == 0 && len(dirs) == 0 {
			continue
		}
		latestRoots[container+"/"+latestSegment] = latest.String()
	}

	names := make([]string, 0, len(objects))
	for name := range objects {
		names = append(names, name)
	}
	slices.Sort(names)

	// The latest folder exposes one object per artifact identity: when the
	// same point release was rebuilt, only its newest serial is listed.
	type latestCandidate struct {
		container string
		obj       canonicalObject
		parsed    images.Object
		rest      string
	}
	chosen := make(map[string]latestCandidate)
	for _, name := range names {
		container, objectPath, _ := strings.Cut(name, "/")
		if container == "" || objectPath == "" || legacyContainers[container] {
			continue
		}
		obj, ok := images.Parse(container, objectPath)
		if !ok {
			continue
		}
		series, ok := obj.Series()
		if !ok {
			continue
		}
		// Ignore a stray object whose series is not the container's series.
		if got, ok := catalog.ResolveContainer(container); !ok || got != series {
			continue
		}
		latest, ok := catalog.Latest(series, obj.Product)
		if !ok || obj.Release.Version.Compare(latest) != 0 {
			continue
		}
		rest, ok := strings.CutPrefix(objectPath, obj.Release.String()+"/"+obj.Product+"/")
		if !ok {
			continue
		}
		key := latestIdentity(obj)
		candidate := latestCandidate{container: container, obj: objects[name], parsed: obj, rest: rest}
		if prev, ok := chosen[key]; !ok || candidate.obj.newerThan(prev.obj) {
			chosen[key] = candidate
		}
	}

	keys := make([]string, 0, len(chosen))
	for key := range chosen {
		keys = append(keys, key)
	}
	slices.Sort(keys)

	for _, key := range keys {
		c := chosen[key]
		latestPath := c.container + "/" + latestSegment + "/" + c.parsed.Product + "/" + c.rest
		latestObjects[latestPath] = c.obj
	}
	for _, key := range keys {
		c := chosen[key]
		if c.parsed.Project == "" {
			continue
		}
		alias := stableArtifactName(c.parsed, c.container)
		if alias == "" || alias == base(c.rest) {
			continue
		}
		latestPath := c.container + "/" + latestSegment + "/" + c.parsed.Product + "/" + c.rest
		dir := latestPath[:strings.LastIndexByte(latestPath, '/')+1]
		path := dir + alias
		if !fs.ValidPath(path) {
			continue
		}
		if _, ok := latestObjects[path]; ok {
			continue
		}
		if _, ok := latestLinks[path]; ok {
			continue
		}
		latestLinks[path] = base(c.rest)
	}
	return latestRoots, latestObjects, latestLinks
}

// latestIdentity names an artifact independently of its build serial, so that
// rebuilding the same artifact within a point release selects one entry in the
// latest overlay. Objects that are not artifacts have no serial to remove and
// are identified by their path.
func latestIdentity(obj images.Object) string {
	if obj.Project == "" {
		return obj.Product + "\x00" + obj.Path
	}
	return strings.Join([]string{
		obj.Product,
		obj.Project,
		obj.Subproject,
		obj.Release.String(),
		obj.Version,
		obj.Architecture,
		obj.Extension,
	}, "\x00")
}

// stableArtifactName rebuilds an artifact name with the series codename in
// place of its version and without its build date, as in
// {project}[_{subproject}]_{codename}_{arch}{ext}.
func stableArtifactName(obj images.Object, codename string) string {
	var b strings.Builder
	for _, part := range []string{obj.Project, obj.Subproject, codename, obj.Architecture} {
		if part == "" {
			continue
		}
		if b.Len() > 0 {
			b.WriteByte('_')
		}
		b.WriteString(part)
	}
	b.WriteString(obj.Extension)
	return b.String()
}

// addChecksumAliases materialises the folder-level checksum files the old
// cdimage tree kept next to every set of images: SHA256SUMS and SHA256SUMS.gpg.
// The canonical tree keeps a checksum per artifact instead, so each alias takes
// the checksum of the newest release and build whose image is served in the
// same directory. A real SHA256SUMS object in the canonical tree is left
// untouched.
func addChecksumAliases(objects map[string]canonicalObject) {
	names := make([]string, 0, len(objects))
	for name := range objects {
		names = append(names, name)
	}
	slices.Sort(names)

	sums := make(map[string]canonicalObject)
	signatures := make(map[string]canonicalObject)
	for _, name := range names {
		i := strings.LastIndexByte(name, '/')
		if i < 0 {
			continue
		}
		dir, file := name[:i+1], name[i+1:]
		image, ok := checksumImage(file)
		if !ok {
			continue
		}
		if _, ok := objects[dir+image]; !ok {
			continue
		}
		switch {
		case strings.HasSuffix(file, ".sha256.gpg"):
			if prev, ok := signatures[dir]; !ok || objects[name].newerThan(prev) {
				signatures[dir] = objects[name]
			}
		case strings.HasSuffix(file, ".sha256"):
			if prev, ok := sums[dir]; !ok || objects[name].newerThan(prev) {
				sums[dir] = objects[name]
			}
		}
	}
	for dir, obj := range sums {
		if _, ok := objects[dir+"SHA256SUMS"]; !ok {
			objects[dir+"SHA256SUMS"] = obj
		}
	}
	for dir, obj := range signatures {
		if _, ok := objects[dir+"SHA256SUMS.gpg"]; !ok {
			objects[dir+"SHA256SUMS.gpg"] = obj
		}
	}
}

// checksumImage returns the image name a per-artifact checksum file belongs to.
func checksumImage(file string) (string, bool) {
	if image, ok := strings.CutSuffix(file, ".sha256.gpg"); ok {
		return image, true
	}
	if image, ok := strings.CutSuffix(file, ".sha256"); ok {
		return image, true
	}
	return "", false
}

// latestSegment names the canonical layout's latest symlink and the synthetic
// HTTP release segment that resolves it per product.
const latestSegment = "latest"

// Latest resolves a path whose release segment is the synthetic "latest"
// segment to the concrete virtual path of the series' newest release of the
// named product. The canonical layout also materialises a series-level "latest"
// symlink; this per-product lookup is HTTP-only and handles paths that descend
// through it. Only the canonical images layout exposes an explicit release and
// product, so only it answers; the legacy layouts report false.
func (v *View) Latest(name string) (string, bool) {
	if v.layout != LayoutImages || !fs.ValidPath(name) {
		return "", false
	}
	parts := strings.Split(name, "/")
	// {container}/{latest}/{product}/{path...}
	if len(parts) < 3 || parts[1] != latestSegment {
		return "", false
	}

	catalog := v.cat.Load()
	series, ok := catalog.ResolveContainer(parts[0])
	if !ok {
		return "", false
	}
	release, ok := catalog.Latest(series, parts[2])
	if !ok {
		return "", false
	}
	parts[1] = release.String()
	return strings.Join(parts, "/"), true
}

type virtualObject struct {
	name string
	obj  storage.Object
	link string // non-empty when the entry is a symlink
}

// underLatestLocked reports whether name is a latest root or inside one.
func (v *View) underLatestLocked(name string) bool {
	for root := range v.latestRoots {
		if name == root || strings.HasPrefix(name, root+"/") {
			return true
		}
	}
	return false
}

func (v *View) childrenLocked(name string) (files []virtualObject, dirs []string) {
	names := v.names
	if v.underLatestLocked(name) {
		names = v.latestNames
	}
	prefix := strings.Trim(name, "/")
	if prefix == "." {
		prefix = ""
	}
	if prefix != "" {
		prefix += "/"
	}
	start, _ := slices.BinarySearch(names, prefix)
	for _, n := range names[start:] {
		rest, ok := strings.CutPrefix(n, prefix)
		if !ok {
			break
		}
		if rest == "" {
			continue
		}
		if i := strings.IndexByte(rest, '/'); i >= 0 {
			if dir := rest[:i]; len(dirs) == 0 || dirs[len(dirs)-1] != dir {
				dirs = append(dirs, dir)
			}
			continue
		}
		if obj, ok := v.objects[n]; ok {
			files = append(files, virtualObject{name: n, obj: obj.object})
		} else if obj, ok := v.latestObjects[n]; ok {
			files = append(files, virtualObject{name: n, obj: obj.object})
		} else if target, ok := v.links[n]; ok {
			files = append(files, virtualObject{name: n, link: target})
		} else if target, ok := v.latestLinks[n]; ok {
			files = append(files, virtualObject{name: n, link: target})
		}
	}
	return files, dirs
}

func (v *View) entriesLocked(name string) []fs.DirEntry {
	files, dirs := v.childrenLocked(name)
	out := make([]fs.DirEntry, 0, len(dirs)+len(files))
	for _, d := range dirs {
		out = append(out, dirEntry{name: d, dir: true})
	}
	for _, f := range files {
		if f.link != "" {
			out = append(out, dirEntry{name: base(f.name), info: symlinkInfo(base(f.name), f.link)})
			continue
		}
		out = append(out, dirEntry{name: base(f.name), info: objectInfo(base(f.name), f.obj)})
	}
	return out
}
