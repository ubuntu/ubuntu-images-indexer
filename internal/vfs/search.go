package vfs

import (
	"slices"

	"github.com/ubuntu/ubimi/internal/images"
	"github.com/ubuntu/ubimi/internal/storage"
)

// Facets are the values the index exposes for the search filters: the series
// (one container per series), the artifact projects and the architectures.
// Each list is sorted and free of duplicates.
type Facets struct {
	Series        []string
	Projects      []string
	Architectures []string
}

// sortedSet returns the keys of set in lexicographic order.
func sortedSet(set map[string]struct{}) []string {
	out := make([]string, 0, len(set))
	for key := range set {
		out = append(out, key)
	}
	slices.Sort(out)
	return out
}

// File is an object exposed by a View's layout: the virtual path clients use
// to reach it and the canonical object it resolves to. Parsed is the semantic
// model of the canonical object, or the zero value when its name does not
// follow the artifact grammar (shared metadata, netboot trees and so on).
type File struct {
	Path      string
	Container string
	Object    storage.Object
	Parsed    images.Object
}

// Files returns every object exposed by v, in virtual path order. A canonical
// object that a legacy layout projects onto several paths is reported once,
// under its first path, so searches over a legacy tree do not repeat the same
// artifact. The virtual latest aliases are not included: they name the same
// objects as their real release directories.
func (v *View) Files() []File {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.ensureLocked()

	paths := make([]string, 0, len(v.objects))
	for path := range v.objects {
		paths = append(paths, path)
	}
	slices.Sort(paths)

	type objectKey struct {
		container string
		object    string
	}
	seen := make(map[objectKey]struct{}, len(paths))
	files := make([]File, 0, len(paths))
	for _, path := range paths {
		obj := v.objects[path]
		key := objectKey{container: obj.container, object: obj.object.Name}
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		parsed, _ := images.Parse(obj.container, obj.object.Name)
		files = append(files, File{
			Path:      path,
			Container: obj.container,
			Object:    obj.object,
			Parsed:    parsed,
		})
	}
	return files
}

// Facets returns the distinct filter values exposed by v, sorted. It reads the
// same canonical objects as Files, but reports the series, project and
// architecture each one carries rather than the objects themselves.
func (v *View) Facets() Facets {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.ensureLocked()
	return v.facets
}
