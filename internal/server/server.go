// Package server renders autoindex-style listings and redirects object
// requests straight to the object store. Requests are mapped to the canonical
// images tree through one of the vfs layouts, selected by hostname.
package server

import (
	"embed"
	"fmt"
	"html/template"
	"io/fs"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/ubuntu/ubimi/internal/storage"
	"github.com/ubuntu/ubimi/internal/vfs"
)

//go:embed base.html.tmpl listing.html.tmpl search.html.tmpl
var tmplFS embed.FS

var (
	tmpl_listing = template.Must(template.ParseFS(tmplFS, "base.html.tmpl", "listing.html.tmpl"))
	tmpl_search  = template.Must(template.ParseFS(tmplFS, "base.html.tmpl", "search.html.tmpl"))
)

// Server serves the canonical images tree through the layout selected for each
// request hostname, redirecting object requests to the object store.
type Server struct {
	st        storage.Storage
	layouts   map[string]vfs.Layout // lower-case hostname -> layout
	fallback  vfs.Layout
	views     vfs.Views // one view per known layout, built by the caller
	supported map[*vfs.View]fs.FS
}

// New returns a Server redirecting objects through st. The layouts map selects
// a tree layout per request hostname; hosts not listed fall back to the images
// layout, whose first path segment selects the container. The views provide
// one filesystem per layout, built from a shared index.
func New(st storage.Storage, layouts map[string]vfs.Layout, views vfs.Views) *Server {
	hosts := make(map[string]vfs.Layout, len(layouts))
	for host, layout := range layouts {
		hosts[strings.ToLower(host)] = layout
	}
	supported := make(map[*vfs.View]fs.FS, len(views))
	for _, view := range views {
		supported[view] = view.FilterEOL(vfs.EOLSupportedOnly)
	}
	return &Server{
		st:        st,
		layouts:   hosts,
		fallback:  vfs.LayoutImages,
		views:     views,
		supported: supported,
	}
}

// supportedView returns the view with end-of-life images and their companions
// filtered out. The filtered filesystem is reused across requests so its empty
// folder cache survives, and invalidates itself when the index snapshot changes.
func (s *Server) supportedView(view *vfs.View) fs.FS {
	if filtered, ok := s.supported[view]; ok {
		return filtered
	}
	return view.FilterEOL(vfs.EOLSupportedOnly)
}

type entry struct {
	Name     string
	URL      string
	Size     string
	Modified string
}

type pageData struct {
	Path    string
	Parent  string
	Dirs    []entry
	Files   []entry
	Query   string
	Series  string
	Project string
	Arch    string
	// ShowEOL and Action drive the end-of-life toggle. Action is the page the
	// toggle submits back to, so toggling it stays in the current view.
	ShowEOL bool
	Action  string
	Options vfs.Facets
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	view := s.view(r.Host)
	if r.URL.Path == "/search" || r.URL.Path == "/search/" {
		if err := s.renderSearch(w, r, view); err != nil {
			http.Error(w, "render error", http.StatusInternalServerError)
		}
		return
	}
	clean := strings.Trim(r.URL.Path, "/")
	name := clean
	if name == "" {
		name = "."
	}

	res, ok := view.ResolvePath(name)
	if !ok {
		http.NotFound(w, r)
		return
	}
	if res.IsLink() {
		// HTTP has no symlinks: a link is just a redirect to its target.
		if container, object, ok := view.Resolve(res.Target); ok {
			http.Redirect(w, r, s.st.URL(container, object), http.StatusFound)
			return
		}
		http.Redirect(w, r, "/"+res.Target, http.StatusFound)
		return
	}
	if res.IsObject() {
		// An indexed object is served by redirecting to the object store.
		http.Redirect(w, r, s.st.URL(res.Container, res.Object.Name), http.StatusFound)
		return
	}
	if err := s.renderListing(w, r, view, res.Entries, clean); err != nil {
		http.Error(w, "render error", http.StatusInternalServerError)
	}
}

// view returns the layout view for the request host. Every layout view is
// built up front, so this is a plain lookup.
func (s *Server) view(host string) *vfs.View {
	name := host
	if h, _, err := net.SplitHostPort(host); err == nil {
		name = h
	}
	layout, ok := s.layouts[strings.ToLower(name)]
	if !ok {
		layout = s.fallback
	}
	return s.views[layout]
}

func (s *Server) renderListing(w http.ResponseWriter, r *http.Request, view *vfs.View, entries []fs.DirEntry, clean string) error {
	query := r.URL.Query()
	data := pageData{
		Path:    "/",
		Query:   query.Get("q"),
		Series:  query.Get("series"),
		Project: query.Get("project"),
		Arch:    query.Get("arch"),
		ShowEOL: showEndOfLife(query),
		Action:  r.URL.Path,
		Options: view.Facets(),
	}
	if data.Action == "" {
		data.Action = "/"
	}
	if clean != "" {
		data.Path = "/" + clean + "/"
		data.Parent = "/" + parentOf(clean)
	}
	if !data.ShowEOL {
		// Hide end-of-life images, their companions and any folder left empty
		// by that filtering.
		name := clean
		if name == "" {
			name = "."
		}
		var err error
		entries, err = fs.ReadDir(s.supportedView(view), name)
		if err != nil {
			return err
		}
	}
	for _, e := range entries {
		full := e.Name()
		if clean != "" {
			full = clean + "/" + e.Name()
		}
		if e.Type()&fs.ModeSymlink != 0 {
			// HTTP has no symlinks: render one as a normal link to whatever
			// it targets. The latest root is a virtual folder even though it is
			// reported as a symlink, so link to it as a directory instead.
			link, ok := view.ResolvePath(full)
			if !ok {
				continue
			}
			if !link.IsLink() {
				data.Dirs = append(data.Dirs, entry{Name: e.Name(), URL: "/" + full + "/"})
				continue
			}
			target, ok := view.ResolvePath(link.Target)
			if !ok {
				continue
			}
			if target.IsObject() {
				data.Files = append(data.Files, entry{
					Name:     e.Name(),
					URL:      s.st.URL(target.Container, target.Object.Name),
					Size:     humanSize(target.Object.Size),
					Modified: formatTime(target.Object.LastModified),
				})
				continue
			}
			data.Dirs = append(data.Dirs, entry{Name: e.Name(), URL: "/" + link.Target + "/"})
			continue
		}
		if e.IsDir() {
			data.Dirs = append(data.Dirs, entry{Name: e.Name(), URL: "/" + full + "/"})
			continue
		}
		container, object, ok := view.Resolve(full)
		if !ok {
			continue
		}
		info, _ := e.Info()
		data.Files = append(data.Files, entry{
			Name:     e.Name(),
			URL:      s.st.URL(container, object),
			Size:     humanSize(info.Size()),
			Modified: formatTime(info.ModTime()),
		})
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	return tmpl_listing.ExecuteTemplate(w, "base", data)
}

// parentOf returns the parent prefix with a trailing slash, or "" at the root.
func parentOf(prefix string) string {
	p := strings.TrimSuffix(prefix, "/")
	if i := strings.LastIndex(p, "/"); i >= 0 {
		return p[:i] + "/"
	}
	return ""
}

func formatTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.Format("2006-01-02 15:04")
}

func humanSize(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for n/div >= unit && exp < 5 {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}
