package files

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// newStorage returns initialised storage in a fresh temporary directory.
func newStorage(t *testing.T, maxSize int64) *Storage {
	t.Helper()
	s := New(filepath.Join(t.TempDir(), "uploads"), maxSize)
	if err := s.Init(); err != nil {
		t.Fatalf("Init: %v", err)
	}
	return s
}

// tempUpload writes content to a new partial upload and returns its path.
func tempUpload(t *testing.T, s *Storage, content string) string {
	t.Helper()
	f, err := s.NewTempFile()
	if err != nil {
		t.Fatalf("NewTempFile: %v", err)
	}
	if _, err := f.WriteString(content); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	return f.Name()
}

func TestNewRoot(t *testing.T) {
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	abs := filepath.Join(t.TempDir(), "x", "..", "data")
	tests := []struct {
		name string
		dir  string
		want string
	}{
		{"empty uses uploads", "", filepath.Join(wd, "uploads")},
		{"blank uses uploads", "   ", filepath.Join(wd, "uploads")},
		{"relative made absolute", "some/dir", filepath.Join(wd, "some", "dir")},
		{"absolute is cleaned", abs, filepath.Clean(abs)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := New(tt.dir, 1).Root()
			if got != tt.want {
				t.Errorf("Root() = %q, want %q", got, tt.want)
			}
			if !filepath.IsAbs(got) {
				t.Errorf("Root() %q is not absolute", got)
			}
		})
	}
}

func TestEnabledAndMaxSize(t *testing.T) {
	tests := []struct {
		max     int64
		enabled bool
	}{
		{0, false},
		{-1, false},
		{1, true},
		{10 << 20, true},
	}
	for _, tt := range tests {
		s := New(t.TempDir(), tt.max)
		if s.Enabled() != tt.enabled {
			t.Errorf("New(_, %d).Enabled() = %v, want %v", tt.max, s.Enabled(), tt.enabled)
		}
		if s.MaxSize() != tt.max {
			t.Errorf("MaxSize() = %d, want %d", s.MaxSize(), tt.max)
		}
	}
}

func TestInitCreatesOwnerOnlyDirectories(t *testing.T) {
	s := New(filepath.Join(t.TempDir(), "a", "b"), 1)
	for i := 0; i < 2; i++ { // a second Init on existing directories must also succeed
		if err := s.Init(); err != nil {
			t.Fatalf("Init #%d: %v", i+1, err)
		}
	}
	for _, p := range []string{s.Root(), filepath.Join(s.Root(), "tmp"), filepath.Join(s.Root(), "files")} {
		info, err := os.Stat(p)
		if err != nil {
			t.Fatalf("stat %s: %v", p, err)
		}
		if !info.IsDir() {
			t.Errorf("%s is not a directory", p)
		}
		if perm := info.Mode().Perm(); perm != 0o700 {
			t.Errorf("%s has mode %o, want 700", p, perm)
		}
	}
}

func TestInitFailsWhenRootIsAFile(t *testing.T) {
	file := filepath.Join(t.TempDir(), "notadir")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := New(file, 1).Init(); err == nil {
		t.Error("Init succeeded with a regular file as the upload directory")
	}
}

func TestNewTempFile(t *testing.T) {
	s := New(filepath.Join(t.TempDir(), "uploads"), 1)
	if f, err := s.NewTempFile(); err == nil {
		f.Close()
		t.Fatal("NewTempFile succeeded before Init created tmp/")
	}
	if err := s.Init(); err != nil {
		t.Fatal(err)
	}
	f, err := s.NewTempFile()
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if dir := filepath.Dir(f.Name()); dir != filepath.Join(s.Root(), "tmp") {
		t.Errorf("temp file in %s, want tmp/", dir)
	}
	base := filepath.Base(f.Name())
	if !strings.HasPrefix(base, "upload-") || !strings.HasSuffix(base, ".part") {
		t.Errorf("temp file name %q doesn't match upload-*.part", base)
	}
}

func TestStore(t *testing.T) {
	tests := []struct {
		key     string
		wantRel string
		wantErr bool
	}{
		{key: "AbCdEf12", wantRel: "files/ab/AbCdEf12"},
		{key: "Z", wantRel: "files/z/Z"},
		{key: "abcdefghijklmnop", wantRel: "files/ab/abcdefghijklmnop"}, // 16 characters, the longest accepted
		{key: "", wantErr: true},
		{key: "abcdefghijklmnopq", wantErr: true}, // 17 characters
		{key: "../../etc", wantErr: true},
		{key: "ab/cd", wantErr: true},
		{key: "ab\\cd", wantErr: true},
		{key: "ab.cd", wantErr: true},
		{key: "/etc", wantErr: true},
		{key: "abc\x00", wantErr: true},
		{key: "ümlaut", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.key, func(t *testing.T) {
			s := newStorage(t, 100)
			tmp := tempUpload(t, s, "hello "+tt.key)
			rel, err := s.Store(tmp, tt.key)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("Store(%q) = %q, want an error", tt.key, rel)
				}
				if _, err := os.Stat(tmp); err != nil {
					t.Errorf("refused upload's temp file was touched: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("Store(%q): %v", tt.key, err)
			}
			if rel != tt.wantRel {
				t.Errorf("Store(%q) = %q, want %q", tt.key, rel, tt.wantRel)
			}
			if _, err := os.Stat(tmp); !os.IsNotExist(err) {
				t.Errorf("temp file still exists after Store (err %v)", err)
			}
			f, err := s.Open(rel)
			if err != nil {
				t.Fatalf("Open(%q): %v", rel, err)
			}
			defer f.Close()
			b, _ := io.ReadAll(f)
			if string(b) != "hello "+tt.key {
				t.Errorf("stored content %q", b)
			}
			info, _ := os.Stat(filepath.Dir(filepath.Join(s.Root(), rel)))
			if info.Mode().Perm() != 0o700 {
				t.Errorf("prefix directory mode %o, want 700", info.Mode().Perm())
			}
		})
	}
}

func TestStoreReplacesExistingFile(t *testing.T) {
	s := newStorage(t, 100)
	if _, err := s.Store(tempUpload(t, s, "first"), "key1"); err != nil {
		t.Fatal(err)
	}
	rel, err := s.Store(tempUpload(t, s, "second"), "key1")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(s.Root(), rel))
	if string(b) != "second" {
		t.Errorf("content %q, want second", b)
	}
}

func TestStoreErrors(t *testing.T) {
	t.Run("missing temp file", func(t *testing.T) {
		s := newStorage(t, 100)
		if _, err := s.Store(filepath.Join(s.Root(), "tmp", "nope.part"), "key1"); err == nil {
			t.Error("Store of a missing temp file succeeded")
		}
	})
	t.Run("target is a directory", func(t *testing.T) {
		s := newStorage(t, 100)
		// A non-empty directory where the file should go: the rename fails, and so does the copy fallback
		if err := os.MkdirAll(filepath.Join(s.Root(), "files", "ke", "key1", "x"), 0o700); err != nil {
			t.Fatal(err)
		}
		tmp := tempUpload(t, s, "data")
		if _, err := s.Store(tmp, "key1"); err == nil {
			t.Error("Store over a directory succeeded")
		}
	})
	t.Run("prefix directory can't be created", func(t *testing.T) {
		s := newStorage(t, 100)
		if err := os.WriteFile(filepath.Join(s.Root(), "files", "ke"), []byte("file in the way"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Store(tempUpload(t, s, "data"), "key1"); err == nil {
			t.Error("Store succeeded although files/ke is a regular file")
		}
	})
}

// TestStoreAcrossFileSystems covers the copy fallback when the temp file is on another file system.
func TestStoreAcrossFileSystems(t *testing.T) {
	s := newStorage(t, 100)
	other, err := os.MkdirTemp("/dev/shm", "pastefy-files-test-")
	if err != nil {
		t.Skipf("no /dev/shm: %v", err)
	}
	t.Cleanup(func() { os.RemoveAll(other) })
	var a, b syscall.Stat_t
	if syscall.Stat(other, &a) != nil || syscall.Stat(s.Root(), &b) != nil || a.Dev == b.Dev {
		t.Skip("/dev/shm is on the same file system as the temp directory")
	}
	tmp := filepath.Join(other, "upload.part")
	if err := os.WriteFile(tmp, []byte("cross-device"), 0o600); err != nil {
		t.Fatal(err)
	}
	rel, err := s.Store(tmp, "Cross1")
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(s.Root(), rel))
	if err != nil || string(got) != "cross-device" {
		t.Errorf("copied content %q, %v", got, err)
	}
	if _, err := os.Stat(tmp); !os.IsNotExist(err) {
		t.Errorf("source temp file not removed after copy (err %v)", err)
	}
	info, _ := os.Stat(filepath.Join(s.Root(), rel))
	if info.Mode().Perm() != 0o600 {
		t.Errorf("copied file mode %o, want 600", info.Mode().Perm())
	}
}

func TestResolve(t *testing.T) {
	s := New(filepath.Join(t.TempDir(), "uploads"), 1)
	files := filepath.Join(s.Root(), "files")
	tests := []struct {
		rel  string
		want string // "" means refused
	}{
		{"files/ab/abcd", filepath.Join(files, "ab", "abcd")},
		{"files/ab/../cd/x", filepath.Join(files, "cd", "x")},
		{"./files/ab/x", filepath.Join(files, "ab", "x")},
		{"files", files},
		{"files/", files},
		{"../../etc/passwd", ""},
		{"files/../../etc/passwd", ""},
		{"files/../tmp/upload-1.part", ""},
		{"tmp/upload-1.part", ""},
		{"/etc/passwd", ""}, // joined under the root, but outside files/
		{"/files/../../../etc/passwd", ""},
		{"files-evil/x", ""},
		{"filesx", ""},
		{"..", ""},
		{"", ""},
		{".", ""},
	}
	for _, tt := range tests {
		t.Run(tt.rel, func(t *testing.T) {
			got, err := s.resolve(tt.rel)
			if tt.want == "" {
				if err == nil {
					t.Errorf("resolve(%q) = %q, want refused", tt.rel, got)
				}
				return
			}
			if err != nil || got != tt.want {
				t.Errorf("resolve(%q) = %q, %v; want %q", tt.rel, got, err, tt.want)
			}
		})
	}
	// An absolute path starting with the files directory itself is still joined under the root, so it is refused
	if got, err := s.resolve(filepath.Join(files, "ab", "x")); err != nil {
		t.Logf("absolute files path refused: %v", err)
	} else if !strings.HasPrefix(got, files+string(filepath.Separator)) {
		t.Errorf("absolute files path resolved outside files/: %q", got)
	}
}

func TestOpenRefusesTraversal(t *testing.T) {
	s := newStorage(t, 100)
	secret := filepath.Join(filepath.Dir(s.Root()), "secret.txt")
	if err := os.WriteFile(secret, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, rel := range []string{"../secret.txt", "files/../../secret.txt", secret} {
		if f, err := s.Open(rel); err == nil {
			f.Close()
			t.Errorf("Open(%q) succeeded", rel)
		}
	}
	if _, err := s.Open("files/ab/missing"); !os.IsNotExist(err) {
		t.Errorf("Open of a missing file: %v, want not-exist", err)
	}
}

func TestDelete(t *testing.T) {
	s := newStorage(t, 100)
	rel, err := s.Store(tempUpload(t, s, "x"), "Del1")
	if err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(filepath.Dir(s.Root()), "keep.txt")
	if err := os.WriteFile(outside, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	inTmp := tempUpload(t, s, "partial")

	s.Delete("")                            // no-op
	s.Delete("files/zz/missing")            // missing file: no panic, nothing else touched
	s.Delete("../keep.txt")                 // traversal refused
	s.Delete(outside)                       // absolute path refused
	s.Delete("tmp/" + filepath.Base(inTmp)) // outside files/: refused

	for _, p := range []string{outside, inTmp, filepath.Join(s.Root(), rel)} {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("%s was removed: %v", p, err)
		}
	}
	s.Delete(rel)
	if _, err := os.Stat(filepath.Join(s.Root(), rel)); !os.IsNotExist(err) {
		t.Errorf("stored file still there after Delete (err %v)", err)
	}
	s.Delete(rel) // deleting again is harmless
}

func TestPurgeStale(t *testing.T) {
	s := newStorage(t, 100)
	old := tempUpload(t, s, "old")
	edge := tempUpload(t, s, "just over an hour")
	fresh := tempUpload(t, s, "fresh")
	recent := tempUpload(t, s, "59 minutes")
	now := time.Now()
	for p, age := range map[string]time.Duration{old: 48 * time.Hour, edge: time.Hour + time.Minute, recent: 59 * time.Minute} {
		if err := os.Chtimes(p, now.Add(-age), now.Add(-age)); err != nil {
			t.Fatal(err)
		}
	}
	// A stored file older than an hour is never purged: only tmp/ is cleaned
	rel, err := s.Store(tempUpload(t, s, "kept"), "Keep1")
	if err != nil {
		t.Fatal(err)
	}
	stored := filepath.Join(s.Root(), rel)
	if err := os.Chtimes(stored, now.Add(-72*time.Hour), now.Add(-72*time.Hour)); err != nil {
		t.Fatal(err)
	}

	s.PurgeStale()

	for p, wantGone := range map[string]bool{old: true, edge: true, fresh: false, recent: false, stored: false} {
		_, err := os.Stat(p)
		if gone := os.IsNotExist(err); gone != wantGone {
			t.Errorf("%s: gone=%v, want %v (err %v)", filepath.Base(p), gone, wantGone, err)
		}
	}
}

func TestPurgeStaleWithoutTmpDir(t *testing.T) {
	s := New(filepath.Join(t.TempDir(), "never-initialised"), 1)
	s.PurgeStale() // must not panic or create anything
	if _, err := os.Stat(s.Root()); !os.IsNotExist(err) {
		t.Errorf("PurgeStale created the upload directory (err %v)", err)
	}
}
