package vfs

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"net"
	"os/exec"
	"slices"
	"strings"
	"testing"

	"github.com/gokrazy/rsync/rsyncd"
	"github.com/ubuntu/ubimi/internal/index"
	"github.com/ubuntu/ubimi/internal/storage"
)

const (
	filterEOL       = "24.04.6/ubuntu/ubuntu_desktop_24.04.6_amd64_20240418.iso"
	filterSupported = "24.04.5/ubuntu/ubuntu_desktop_24.04.5_amd64_20240418.iso"
	filterNoMeta    = "24.04.4/kubuntu/kubuntu_desktop_24.04.4_amd64_20240418.iso"
)

func filterTestStorage() fakeStorage {
	return fakeStorage{
		objects: map[string][]storage.Object{
			"noble": {
				{Name: filterEOL},
				{Name: filterEOL + ".metadata.json"},
				{Name: filterEOL + ".sha256"},
				{Name: filterSupported},
				{Name: filterSupported + ".metadata.json"},
				{Name: filterSupported + ".sha256"},
				{Name: filterNoMeta},
				{Name: "24.04/netboot/amd64/linux"},
			},
		},
		content: map[string]string{
			"noble/" + filterEOL + ".metadata.json":       `{"tags": ["canonical", "supported", "end-of-life"]}`,
			"noble/" + filterSupported + ".metadata.json": `{"tags": ["canonical", "supported"]}`,
			"noble/" + filterEOL:                          "eol",
			"noble/" + filterSupported:                    "supported",
			"noble/" + filterNoMeta:                       "no metadata",
			"noble/24.04/netboot/amd64/linux":             "kernel",
		},
	}
}

func filterTestIndex(t *testing.T) *index.Index {
	t.Helper()
	st := filterTestStorage()
	idx := index.New()
	if err := idx.Refresh(context.Background(), st); err != nil {
		t.Fatal(err)
	}
	return idx
}

func names(entries []fs.DirEntry) []string {
	out := make([]string, 0, len(entries))
	for _, entry := range entries {
		out = append(out, entry.Name())
	}
	return out
}

func TestViewFilterEOL(t *testing.T) {
	st := filterTestStorage()
	idx := filterTestIndex(t)
	view := NewCatalog(idx).View(context.Background(), st, LayoutImages)
	const dir = "noble/24.04.6/ubuntu"

	supported := view.FilterEOL(EOLSupportedOnly)
	entries, err := fs.ReadDir(supported, "noble/24.04.5/ubuntu")
	if err != nil {
		t.Fatalf("ReadDir supported: %v", err)
	}
	if !slices.Contains(names(entries), "ubuntu_desktop_24.04.5_amd64_20240418.iso") {
		t.Errorf("supported listing lost its image: %v", names(entries))
	}
	if entries, err := fs.ReadDir(supported, dir); err != nil {
		t.Fatalf("ReadDir eol dir: %v", err)
	} else if got := names(entries); len(got) != 0 {
		t.Errorf("supported filter exposed end-of-life entries: %v", got)
	}
	for _, hidden := range []string{filterEOL, filterEOL + ".metadata.json", filterEOL + ".sha256"} {
		if _, err := supported.Open("noble/" + hidden); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("supported filter opened end-of-life companion %q: %v", hidden, err)
		}
	}
	if _, err := fs.Stat(supported, dir); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("supported filter kept the folder made empty by filtering: %v", err)
	}
	if entries, err := fs.ReadDir(supported, "noble"); err != nil {
		t.Fatalf("ReadDir supported series: %v", err)
	} else if slices.Contains(names(entries), "24.04.6") {
		t.Errorf("supported filter kept the empty release folder: %v", names(entries))
	}

	archived := view.FilterEOL(EOLEndOfLifeOnly)
	entries, err = fs.ReadDir(archived, dir)
	if err != nil {
		t.Fatalf("ReadDir archived eol: %v", err)
	}
	got := names(entries)
	if !slices.Contains(got, "ubuntu_desktop_24.04.6_amd64_20240418.iso") {
		t.Errorf("archive listing lost its end-of-life image: %v", got)
	}
	if !slices.Contains(got, "ubuntu_desktop_24.04.6_amd64_20240418.iso.sha256") {
		t.Errorf("archive listing lost the end-of-life checksum: %v", got)
	}
	if entries, err := fs.ReadDir(archived, "noble/24.04.5/ubuntu"); err != nil {
		t.Fatalf("ReadDir archived supported: %v", err)
	} else if got := names(entries); len(got) != 0 {
		t.Errorf("archive filter exposed supported entries: %v", got)
	}
	for _, hidden := range []string{filterSupported, filterSupported + ".metadata.json", filterSupported + ".sha256"} {
		if _, err := archived.Open("noble/" + hidden); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("archive filter opened supported companion %q: %v", hidden, err)
		}
	}
	if _, err := fs.Stat(archived, "noble/24.04.5/ubuntu"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("archive filter kept the supported folder: %v", err)
	}
	if entries, err := fs.ReadDir(archived, "noble"); err != nil {
		t.Fatalf("ReadDir archived series: %v", err)
	} else if slices.Contains(names(entries), "24.04.5") {
		t.Errorf("archive filter kept the supported release folder: %v", names(entries))
	}

	// Files with no metadata are treated as supported.
	if _, err := supported.Open("noble/" + filterNoMeta); err != nil {
		t.Errorf("supported filter hid an image without metadata: %v", err)
	}
	if _, err := archived.Open("noble/" + filterNoMeta); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("archive filter exposed an image without metadata: %v", err)
	}
}

func TestFSFilterEOL(t *testing.T) {
	st := filterTestStorage()
	idx := filterTestIndex(t)
	canonical := New(context.Background(), idx, st)

	supported := canonical.FilterEOL(EOLSupportedOnly)
	if _, err := fs.Stat(supported, "noble/"+filterSupported); err != nil {
		t.Errorf("supported filter cannot stat its image: %v", err)
	}
	if _, err := fs.Stat(supported, "noble/"+filterEOL); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("supported filter statted an end-of-life image: %v", err)
	}

	archived := canonical.FilterEOL(EOLEndOfLifeOnly)
	file, err := archived.Open("noble/" + filterEOL)
	if err != nil {
		t.Fatalf("archive filter cannot open its image: %v", err)
	}
	defer file.Close()
	data, err := io.ReadAll(file)
	if err != nil || string(data) != "eol" {
		t.Errorf("archive image content = %q, %v", data, err)
	}
	if _, err := archived.Open("noble/" + filterSupported); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("archive filter opened a supported image: %v", err)
	}
}

// TestRsyncDaemonServesFilteredFS checks the filtered filesystems through the
// rsync daemon, since that is how the modules expose them in production.
func TestRsyncDaemonServesFilteredFS(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping rsync integration test in short mode")
	}
	rsyncBin, err := exec.LookPath("rsync")
	if err != nil {
		t.Skip("rsync client not installed")
	}

	st := filterTestStorage()
	idx := filterTestIndex(t)
	view := NewCatalog(idx).View(context.Background(), st, LayoutImages)
	server, err := rsyncd.NewServer([]rsyncd.Module{
		{Name: "supported", FS: view.FilterEOL(EOLSupportedOnly)},
		{Name: "archived", FS: view.FilterEOL(EOLEndOfLifeOnly)},
	}, rsyncd.DontRestrict())
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("Listen: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go server.Serve(ctx, ln)

	url := "rsync://" + ln.Addr().String()
	cases := []struct {
		module string
		dir    string
		want   []string
		absent []string
	}{
		{
			module: "supported", dir: "noble/24.04.5/ubuntu/",
			want: []string{"ubuntu_desktop_24.04.5_amd64_20240418.iso"},
		},
		{
			module: "supported", dir: "noble/",
			absent: []string{"24.04.6"},
		},
		{
			module: "archived", dir: "noble/24.04.6/ubuntu/",
			want: []string{
				"ubuntu_desktop_24.04.6_amd64_20240418.iso",
				"ubuntu_desktop_24.04.6_amd64_20240418.iso.sha256",
			},
		},
		{
			module: "archived", dir: "noble/",
			absent: []string{"24.04.5"},
		},
	}
	for _, tc := range cases {
		out, err := run(t, rsyncBin, "-r", "--list-only", url+"/"+tc.module+"/"+tc.dir)
		if err != nil {
			t.Fatalf("list %s/%s: %v\n%s", tc.module, tc.dir, err, out)
		}
		for _, want := range tc.want {
			if !strings.Contains(out, want) {
				t.Errorf("%s/%s missing %q:\n%s", tc.module, tc.dir, want, out)
			}
		}
		for _, absent := range tc.absent {
			if strings.Contains(out, absent) {
				t.Errorf("%s/%s unexpectedly contains %q:\n%s", tc.module, tc.dir, absent, out)
			}
		}
	}
}

// TestFilterKeepsNeutralFiles checks that files which are neither images nor
// companions to an image stay visible under either filter.
func TestFilterKeepsNeutralFiles(t *testing.T) {
	st := filterTestStorage()
	idx := filterTestIndex(t)
	view := NewCatalog(idx).View(context.Background(), st, LayoutImages)

	for _, filter := range []EOLFilter{EOLSupportedOnly, EOLEndOfLifeOnly} {
		entries, err := fs.ReadDir(view.FilterEOL(filter), "noble/24.04/netboot/amd64")
		if err != nil {
			t.Fatalf("ReadDir filter %d: %v", filter, err)
		}
		if got := strings.Join(names(entries), ","); got != "linux" {
			t.Errorf("filter %d neutral entries = %q, want linux", filter, got)
		}
	}
}
