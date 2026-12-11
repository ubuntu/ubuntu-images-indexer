package server

import (
	"net/http"
	"net/url"
	"path"
	"strings"

	"github.com/ubuntu/ubimi/internal/images"
	"github.com/ubuntu/ubimi/internal/vfs"
)

// searchPageData is the data rendered by search.html.tmpl.
type searchPageData struct {
	Query   string
	Release string
	Product string
	Arch    string
	Results []searchEntry
}

// searchEntry is one image in a flat search result list. URL points straight
// at the object store, while FolderURL points back into the web UI's folder
// listing so companion files (checksums, signatures, manifests) stay reachable.
type searchEntry struct {
	Name      string
	URL       string
	Folder    string
	FolderURL string
	Size      string
	Modified  string
}

// renderSearch renders the flat image search page for view. An empty query
// lists every image the view exposes; query parameters narrow that list.
func (s *Server) renderSearch(w http.ResponseWriter, r *http.Request, view *vfs.View) error {
	query := r.URL.Query()
	data := searchPageData{
		Query:   query.Get("q"),
		Release: firstValue(query, "release", "series"),
		Product: firstValue(query, "product", "project"),
		Arch:    firstValue(query, "arch", "architecture"),
	}

	for _, file := range view.Files() {
		if !isImage(file) || !matchesSearch(file, query) {
			continue
		}
		folder := path.Dir(file.Path)
		folderURL := "/"
		if folder != "." {
			folderURL = "/" + folder + "/"
		}
		data.Results = append(data.Results, searchEntry{
			Name:      path.Base(file.Path),
			URL:       s.st.URL(file.Container, file.Object.Name),
			Folder:    folderURL,
			FolderURL: folderURL,
			Size:      humanSize(file.Object.Size),
			Modified:  formatTime(file.Object.LastModified),
		})
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	return tmpl_search.ExecuteTemplate(w, "base", data)
}

// isImage reports whether an object is an image rather than one of the
// companion files stored next to it. Companion checksums, signatures,
// manifests and zsync/torrent metadata are deliberately excluded so the search
// results are a flat list of installable images. Canonical artifacts are
// accepted by their parsed extension; a plain file that does not follow the
// canonical grammar is only included when its name has an image-like suffix.
func isImage(file vfs.File) bool {
	extension := strings.ToLower(file.Parsed.Extension)
	if file.Parsed.Project == "" {
		name := strings.ToLower(file.Object.Name)
		if isCompanion(name) {
			return false
		}
		for _, candidate := range []string{
			".iso", ".img", ".img.xz", ".img.gz", ".img.zst", ".img.bz2",
			".tar", ".tar.gz", ".tar.xz", ".tar.zst", ".tar.bz2", ".wsl",
			".vmdk", ".vhd", ".vhdx", ".qcow2", ".raw", ".ova", ".squashfs",
		} {
			if strings.HasSuffix(name, candidate) {
				return true
			}
		}
		return false
	}
	return !isCompanion(extension)
}

// isCompanion reports whether a file name or artifact extension names a
// companion file rather than an image.
func isCompanion(name string) bool {
	for _, companion := range []string{
		".sha1", ".sha256", ".sha512", ".md5", ".gpg", ".sig", ".asc",
		".zsync", ".torrent", ".manifest", ".contents", ".list", ".log",
		".txt", ".json", ".xml", ".dsc", ".changes", ".buildinfo",
	} {
		if strings.HasSuffix(name, companion) {
			return true
		}
	}
	return false
}

// matchesSearch reports whether file satisfies every filter in query. Unknown
// parameters are ignored so links can carry unrelated tracking parameters.
func matchesSearch(file vfs.File, query url.Values) bool {
	obj := file.Parsed
	haystack := strings.ToLower(strings.Join([]string{
		file.Path,
		file.Container,
		file.Object.Name,
		obj.Product,
		obj.Project,
		obj.Subproject,
		obj.Version,
		obj.Architecture,
		obj.Extension,
	}, " "))

	// Free text is split into terms that must all occur somewhere in the
	// canonical path or its parsed fields.
	for _, key := range []string{"q", "query", "search", "term", "filter", "text"} {
		for _, value := range query[key] {
			for _, term := range strings.Fields(value) {
				if !strings.Contains(haystack, strings.ToLower(term)) {
					return false
				}
			}
		}
	}

	filters := []struct {
		keys       []string
		candidates []string
	}{
		{[]string{"release"}, []string{obj.Release.String(), seriesOf(obj), file.Container, obj.Version}},
		{[]string{"series", "container", "codename"}, []string{file.Container, seriesOf(obj), obj.Release.String()}},
		{[]string{"product", "flavour", "flavor"}, []string{obj.Product}},
		{[]string{"project"}, []string{obj.Project}},
		{[]string{"subproject"}, []string{obj.Subproject}},
		{[]string{"arch", "architecture"}, []string{obj.Architecture}},
		{[]string{"version"}, []string{obj.Version, obj.Release.String(), seriesOf(obj)}},
		{[]string{"ext", "extension", "type"}, []string{obj.Extension, strings.TrimPrefix(obj.Extension, ".")}},
		{[]string{"name", "filename"}, []string{path.Base(file.Path), file.Object.Name}},
		{[]string{"folder", "path"}, []string{file.Path}},
	}
	for _, filter := range filters {
		for _, key := range filter.keys {
			values, ok := query[key]
			if !ok {
				continue
			}
			if !matchesAny(values, filter.candidates) {
				return false
			}
		}
	}
	return true
}

// matchesAny reports whether any comma-separated value equals a candidate,
// ignoring case. Repeated parameters are alternatives, so they narrow a search
// as a group rather than each having to match.
func matchesAny(values, candidates []string) bool {
	for _, value := range values {
		for _, want := range strings.Split(value, ",") {
			want = strings.TrimSpace(want)
			if want == "" {
				continue
			}
			for _, candidate := range candidates {
				if candidate != "" && strings.EqualFold(candidate, want) {
					return true
				}
			}
		}
	}
	return false
}

func seriesOf(obj images.Object) string {
	if series, ok := obj.Release.Series(); ok {
		return series.String()
	}
	return ""
}

func firstValue(values url.Values, keys ...string) string {
	for _, key := range keys {
		if value := values.Get(key); value != "" {
			return value
		}
	}
	return ""
}
