package vfs

import (
	"io"
	"io/fs"
	"strings"
	"sync"

	"github.com/ubuntu/ubimi/internal/index"
)

// EOLFilter selects which images a filesystem exposes: everything, only
// supported images, or only images past end of life. Companions follow the
// image they belong to; files that are not images are always exposed.
type EOLFilter int

const (
	// EOLAll exposes every image.
	EOLAll EOLFilter = iota
	// EOLSupportedOnly exposes supported images and hides end-of-life ones.
	EOLSupportedOnly
	// EOLEndOfLifeOnly exposes only end-of-life images.
	EOLEndOfLifeOnly
)

// Image extensions and companion suffixes mirror the artifact grammar used by
// the HTTP views. They only decide which files belong to an image for the
// purposes of filtering.
var metadataImageExtensions = []string{
	".img",
	".img.bz2",
	".img.gz",
	".img.xz",
	".img.zst",
	".iso",
	".ova",
	".qcow2",
	".raw",
	".squashfs",
	".tar",
	".tar.bz2",
	".tar.gz",
	".tar.xz",
	".tar.zst",
	".vhd",
	".vhdx",
	".vmdk",
	".wsl",
}

var metadataCompanionExtensions = []string{
	".asc",
	".buildinfo",
	".changes",
	".contents",
	".dsc",
	".gpg",
	".json",
	".list",
	".log",
	".manifest",
	".md5",
	".metalink",
	".model-assertion",
	".sha1",
	".sha256",
	".sha512",
	".sig",
	".torrent",
	".txt",
	".xml",
	".zsync",
}

// filteredFS hides objects from an underlying filesystem according to an
// end-of-life policy. Directories stay visible; their entries are filtered.
type filteredFS struct {
	fs.FS
	filter      EOLFilter
	resolve     func(name string) (container, object string, ok bool)
	isEndOfLife func(container, object string) bool
	version     func() uint64

	mu           sync.Mutex
	cacheVersion uint64
	visibleDirs  map[string]bool
}

// FilterEOL returns a filesystem exposing v's tree filtered by filter.
func (v *View) FilterEOL(filter EOLFilter) fs.FS {
	return &filteredFS{
		FS:          v,
		filter:      filter,
		resolve:     v.Resolve,
		isEndOfLife: v.IsEndOfLife,
		version:     v.idx.Version,
	}
}

// FilterEOL returns a filesystem exposing f's canonical tree filtered by
// filter.
func (f *FS) FilterEOL(filter EOLFilter) fs.FS {
	return &filteredFS{
		FS:          f,
		filter:      filter,
		resolve:     f.Resolve,
		isEndOfLife: f.IsEndOfLife,
		version:     f.cat.idx.Version,
	}
}

// Resolve returns the storage container and object name backing a canonical
// path, reporting whether it names an indexed object.
func (f *FS) Resolve(name string) (container, object string, ok bool) {
	m, ok := f.m.resolve(name)
	if !ok || m.dir {
		return "", "", false
	}
	return m.obj.container, m.obj.object.Name, true
}

// IsEndOfLife reports whether the object in container is an end-of-life image
// in f's canonical tree.
func (f *FS) IsEndOfLife(container, object string) bool {
	return f.cat.IsEndOfLife(f.ctx, f.st, container, object)
}

// visible reports whether the file or object at name passes the filter.
func (f *filteredFS) visible(name string) bool {
	if f.filter == EOLAll {
		return true
	}
	container, object, ok := f.resolve(name)
	if !ok {
		return true
	}
	image, ok := imageObject(object)
	if !ok {
		return true
	}
	eol := f.isEndOfLife(container, image)
	if f.filter == EOLEndOfLifeOnly {
		return eol
	}
	return !eol
}

// pathVisible reports whether name is exposed at all, hiding directories that
// have no visible entries left after filtering.
func (f *filteredFS) pathVisible(name string) bool {
	if name == "." {
		return true
	}
	if !f.visible(name) {
		return false
	}
	info, err := fs.Stat(f.FS, name)
	if err != nil || !info.IsDir() {
		// Let the underlying filesystem report a missing path itself.
		return true
	}
	return f.hasVisible(name)
}

// entryVisible reports whether a directory entry is exposed.
func (f *filteredFS) entryVisible(path string, entry fs.DirEntry) bool {
	if entry.IsDir() {
		return f.hasVisible(path)
	}
	if entry.Type()&fs.ModeSymlink != 0 {
		// A symlink may name a directory (such as the canonical "latest"
		// folder), whose filtered contents decide whether it stays visible.
		return f.pathVisible(path)
	}
	return f.visible(path)
}

// hasVisible reports whether the directory at name has at least one entry left
// after filtering. A directory that was empty to begin with is kept: only
// folders made empty by the filter are hidden.
func (f *filteredFS) hasVisible(name string) bool {
	if f.filter == EOLAll {
		return true
	}
	version := f.version()

	f.mu.Lock()
	if f.cacheVersion != version || f.visibleDirs == nil {
		f.cacheVersion = version
		f.visibleDirs = make(map[string]bool)
	}
	if visible, ok := f.visibleDirs[name]; ok {
		f.mu.Unlock()
		return visible
	}
	f.mu.Unlock()

	entries, err := fs.ReadDir(f.FS, name)
	visible := true
	if err == nil {
		visible = len(entries) == 0
		for _, entry := range entries {
			path := entry.Name()
			if name != "." {
				path = name + "/" + path
			}
			if f.entryVisible(path, entry) {
				visible = true
				break
			}
		}
	}

	f.mu.Lock()
	if f.cacheVersion == version {
		f.visibleDirs[name] = visible
	}
	f.mu.Unlock()
	return visible
}

// imageObject returns the image object a file belongs to, following companion
// suffixes such as .sha256, .metadata.json or .manifest back to the image.
func imageObject(object string) (string, bool) {
	lower := strings.ToLower(object)
	for _, extension := range metadataImageExtensions {
		if strings.HasSuffix(lower, extension) {
			return object, true
		}
	}
	if strings.HasSuffix(lower, index.MetadataSuffix) {
		image := object[:len(object)-len(index.MetadataSuffix)]
		if imageObjectNameIsImage(image) {
			return image, true
		}
	}
	base := lower
	for {
		stripped := false
		for _, extension := range metadataCompanionExtensions {
			if strings.HasSuffix(base, extension) {
				base = base[:len(base)-len(extension)]
				stripped = true
				break
			}
		}
		if !stripped {
			return "", false
		}
		image := object[:len(base)]
		if imageObjectNameIsImage(image) {
			return image, true
		}
	}
}

// imageObjectNameIsImage reports whether name ends in a known image extension.
func imageObjectNameIsImage(name string) bool {
	lower := strings.ToLower(name)
	for _, extension := range metadataImageExtensions {
		if strings.HasSuffix(lower, extension) {
			return true
		}
	}
	return false
}

// Open implements fs.FS.
func (f *filteredFS) Open(name string) (fs.File, error) {
	if !f.pathVisible(name) {
		return nil, notExist(name)
	}
	file, err := f.FS.Open(name)
	if err != nil {
		return nil, err
	}
	info, err := file.Stat()
	if err != nil {
		file.Close()
		return nil, err
	}
	if !info.IsDir() {
		return file, nil
	}
	entries, err := f.ReadDir(name)
	if err != nil {
		file.Close()
		return nil, err
	}
	return &filteredDir{File: file, entries: entries}, nil
}

// ReadDir implements fs.ReadDirFS.
func (f *filteredFS) ReadDir(name string) ([]fs.DirEntry, error) {
	entries, err := fs.ReadDir(f.FS, name)
	if err != nil {
		return nil, err
	}
	if f.filter == EOLAll {
		return entries, nil
	}
	out := make([]fs.DirEntry, 0, len(entries))
	for _, entry := range entries {
		path := entry.Name()
		if name != "." {
			path = name + "/" + path
		}
		if f.entryVisible(path, entry) {
			out = append(out, entry)
		}
	}
	return out, nil
}

// Stat implements fs.StatFS, hiding filtered files and empty folders.
func (f *filteredFS) Stat(name string) (fs.FileInfo, error) {
	if !f.pathVisible(name) {
		return nil, notExist(name)
	}
	return fs.Stat(f.FS, name)
}

// Lstat implements fs.ReadLinkFS, hiding filtered files and empty folders.
func (f *filteredFS) Lstat(name string) (fs.FileInfo, error) {
	if !f.pathVisible(name) {
		return nil, notExist(name)
	}
	return fs.Lstat(f.FS, name)
}

// ReadLink implements fs.ReadLinkFS, hiding filtered files and empty folders.
func (f *filteredFS) ReadLink(name string) (string, error) {
	if !f.pathVisible(name) {
		return "", notExist(name)
	}
	return fs.ReadLink(f.FS, name)
}

// filteredDir is a directory whose entries have already been filtered.
type filteredDir struct {
	fs.File
	entries []fs.DirEntry
	offset  int
}

// ReadDir implements fs.ReadDirFile.
func (d *filteredDir) ReadDir(n int) ([]fs.DirEntry, error) {
	if n <= 0 {
		entries := d.entries[d.offset:]
		d.offset = len(d.entries)
		return entries, nil
	}
	if d.offset >= len(d.entries) {
		return nil, io.EOF
	}
	end := min(d.offset+n, len(d.entries))
	entries := d.entries[d.offset:end]
	d.offset = end
	return entries, nil
}
