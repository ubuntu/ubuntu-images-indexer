package storage

import (
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestURL(t *testing.T) {
	s := New(Options{PublicURL: "https://images.example.com/"})
	if got, want := s.URL("images", "a b/c.txt"), "https://images.example.com/images/a%20b/c.txt"; got != want {
		t.Errorf("URL = %q, want %q", got, want)
	}
}

func TestS3OptionsEnv(t *testing.T) {
	got := S3Options{
		Provider:        "Ceph",
		Endpoint:        "https://radosgw.example.com:443/",
		AccessKeyID:     "access",
		SecretAccessKey: "secret",
	}.Env()
	want := []string{
		"RCLONE_S3_PROVIDER=Ceph",
		"RCLONE_S3_ENDPOINT=https://radosgw.example.com:443/",
		"RCLONE_S3_ACCESS_KEY_ID=access",
		"RCLONE_S3_SECRET_ACCESS_KEY=secret",
	}
	if !slices.Equal(got, want) {
		t.Errorf("Env() = %v; want %v", got, want)
	}
}

type fakeRunner struct {
	output []byte
	err    error
	reader io.ReadCloser
	name   string
	env    []string
	args   []string
}

func (f *fakeRunner) Output(_ context.Context, name string, env []string, args ...string) ([]byte, error) {
	f.name = name
	f.env = append([]string(nil), env...)
	f.args = append([]string(nil), args...)
	return f.output, f.err
}

func (f *fakeRunner) Open(_ context.Context, name string, env []string, args ...string) (io.ReadCloser, error) {
	f.name = name
	f.env = append([]string(nil), env...)
	f.args = append([]string(nil), args...)
	return f.reader, f.err
}

func TestContainers(t *testing.T) {
	runner := &fakeRunner{output: []byte("images/\nother/\n")}
	s := New(Options{})
	s.Runner = runner

	got, err := s.Containers(context.Background())
	if err != nil {
		t.Fatalf("Containers: %v", err)
	}
	if want := []string{"images", "other"}; !slices.Equal(got, want) {
		t.Errorf("Containers() = %v; want %v", got, want)
	}
	if want := []string{"lsf", ":s3:", "--dirs-only", "--format", "p"}; !slices.Equal(runner.args, want) {
		t.Errorf("args = %v; want %v", runner.args, want)
	}
}

func TestList(t *testing.T) {
	runner := &fakeRunner{output: []byte(`[
		{"Path":"a.txt","Name":"a.txt","Size":11,"MimeType":"text/plain","ModTime":"2024-01-02T03:04:05Z","IsDir":false},
		{"Path":"dir/b.txt","Name":"b.txt","Size":6,"MimeType":"text/plain","ModTime":"2024-01-02T03:04:06Z","IsDir":false}
	]`)}
	s := New(Options{})
	s.Runner = runner

	var got []Object
	if err := s.List(context.Background(), "images", func(o Object) error {
		got = append(got, o)
		return nil
	}); err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(got) != 2 || got[0].Name != "a.txt" || got[1].Name != "dir/b.txt" || got[1].Size != 6 {
		t.Errorf("List objects = %+v", got)
	}
	if !got[0].LastModified.Equal(time.Date(2024, 1, 2, 3, 4, 5, 0, time.UTC)) {
		t.Errorf("LastModified = %v", got[0].LastModified)
	}
	if want := []string{"lsjson", ":s3:images", "--recursive", "--files-only"}; !slices.Equal(runner.args, want) {
		t.Errorf("args = %v; want %v", runner.args, want)
	}
}

func TestStat(t *testing.T) {
	runner := &fakeRunner{output: []byte(`{
		"Path":"a.txt","Name":"a.txt","Size":11,"MimeType":"text/plain","ModTime":"2024-01-02T03:04:05Z","IsDir":false
	}`)}
	s := New(Options{})
	s.Runner = runner

	obj, ok, err := s.Stat(context.Background(), "images", "a.txt")
	if err != nil {
		t.Fatalf("Stat existing: %v", err)
	}
	if !ok || obj.Name != "a.txt" || obj.Size != 11 {
		t.Errorf("Stat existing = %+v, %v", obj, ok)
	}
	if want := []string{"lsjson", ":s3:images/a.txt", "--stat"}; !slices.Equal(runner.args, want) {
		t.Errorf("args = %v; want %v", runner.args, want)
	}
}

func TestStatMissing(t *testing.T) {
	runner := &fakeRunner{err: &commandError{name: "rclone", args: []string{"lsjson"}, err: io.EOF, code: 3, stderr: "directory not found"}}
	s := New(Options{})
	s.Runner = runner

	if obj, ok, err := s.Stat(context.Background(), "images", "nope"); err != nil || ok {
		t.Errorf("Stat missing = %+v, %v, %v; want zero, false, nil", obj, ok, err)
	}
}

func TestOpen(t *testing.T) {
	runner := &fakeRunner{reader: io.NopCloser(strings.NewReader("world"))}
	s := New(Options{})
	s.Runner = runner

	rc, err := s.Open(context.Background(), "images", "a.txt", 6)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	got, err := io.ReadAll(rc)
	rc.Close()
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	if string(got) != "world" {
		t.Errorf("content = %q; want %q", got, "world")
	}
	if want := []string{"cat", ":s3:images/a.txt", "--offset", "6"}; !slices.Equal(runner.args, want) {
		t.Errorf("args = %v; want %v", runner.args, want)
	}
}

// TestRcloneLocal exercises the real rclone binary against its local backend
// when rclone is installed, covering command construction and output parsing.
func TestRcloneLocal(t *testing.T) {
	bin, err := exec.LookPath("rclone")
	if err != nil {
		t.Skip("rclone not installed")
	}
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "images", "dir"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "images", "a.txt"), []byte("hello world"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "images", "dir", "b.txt"), []byte("nested"), 0o644); err != nil {
		t.Fatal(err)
	}

	s := New(Options{Rclone: bin, Remote: root})
	ctx := context.Background()

	containers, err := s.Containers(ctx)
	if err != nil {
		t.Fatalf("Containers: %v", err)
	}
	if want := []string{"images"}; !slices.Equal(containers, want) {
		t.Errorf("Containers() = %v; want %v", containers, want)
	}

	var got []Object
	if err := s.List(ctx, "images", func(o Object) error {
		got = append(got, o)
		return nil
	}); err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(got) != 2 || got[0].Name != "a.txt" || got[1].Name != "dir/b.txt" {
		t.Errorf("List objects = %+v", got)
	}

	obj, ok, err := s.Stat(ctx, "images", "a.txt")
	if err != nil || !ok || obj.Size != int64(len("hello world")) {
		t.Errorf("Stat = %+v, %v, %v", obj, ok, err)
	}
	if _, ok, err := s.Stat(ctx, "images", "nope"); err != nil || ok {
		t.Errorf("Stat missing = %v, %v; want false, nil", ok, err)
	}

	rc, err := s.Open(ctx, "images", "a.txt", 6)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	data, err := io.ReadAll(rc)
	rc.Close()
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	if string(data) != "world" {
		t.Errorf("Open offset content = %q; want %q", data, "world")
	}
}
