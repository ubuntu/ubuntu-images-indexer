package vfs

import (
	"slices"

	"github.com/ubuntu/ubimi/internal/images"
	"github.com/ubuntu/ubimi/internal/storage"
)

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
