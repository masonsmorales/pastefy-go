// Package files stores uploaded files on disk under PASTEFY_UPLOAD_DIR. Paths are built only from the paste key,
// never from anything the uploader sent, and every path is checked to stay inside the upload directory.
package files

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

var keyPattern = regexp.MustCompile(`^[A-Za-z0-9]{1,16}$`)

// Storage is the upload directory.
type Storage struct {
	root    string
	maxSize int64
}

// New returns storage rooted at dir (default "uploads") accepting files up to maxSize bytes (0 turns uploads off).
func New(dir string, maxSize int64) *Storage {
	if strings.TrimSpace(dir) == "" {
		dir = "uploads"
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		abs = dir
	}
	return &Storage{root: filepath.Clean(abs), maxSize: maxSize}
}

// Enabled reports whether uploads are on.
func (s *Storage) Enabled() bool { return s.maxSize > 0 }

// MaxSize is the largest accepted file in bytes.
func (s *Storage) MaxSize() int64 { return s.maxSize }

// Root is the absolute upload directory.
func (s *Storage) Root() string { return s.root }

// Init creates the directory with tmp/ and files/ inside, readable by the owner only.
func (s *Storage) Init() error {
	for _, p := range []string{s.root, filepath.Join(s.root, "tmp"), filepath.Join(s.root, "files")} {
		if err := os.MkdirAll(p, 0o700); err != nil {
			return err
		}
		_ = os.Chmod(p, 0o700)
	}
	return nil
}

// NewTempFile creates a partial upload file in tmp/.
func (s *Storage) NewTempFile() (*os.File, error) {
	return os.CreateTemp(filepath.Join(s.root, "tmp"), "upload-*.part")
}

// Store moves a finished temp file into place and returns its path relative to the upload directory.
func (s *Storage) Store(tempFile, pasteKey string) (string, error) {
	if !keyPattern.MatchString(pasteKey) {
		return "", errors.New("invalid paste key")
	}
	prefix := strings.ToLower(pasteKey[:min(2, len(pasteKey))])
	relative := "files/" + prefix + "/" + pasteKey
	target, err := s.resolve(relative)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
		return "", err
	}
	if err := os.Rename(tempFile, target); err != nil {
		// Different file systems: copy instead
		in, err2 := os.Open(tempFile)
		if err2 != nil {
			return "", err
		}
		defer in.Close()
		out, err2 := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
		if err2 != nil {
			return "", err2
		}
		if _, err2 := io.Copy(out, in); err2 != nil {
			out.Close()
			return "", err2
		}
		out.Close()
		os.Remove(tempFile)
	}
	return relative, nil
}

// Open opens a stored file.
func (s *Storage) Open(relative string) (*os.File, error) {
	p, err := s.resolve(relative)
	if err != nil {
		return nil, err
	}
	return os.Open(p)
}

// Delete removes a stored file; errors are ignored.
func (s *Storage) Delete(relative string) {
	if relative == "" {
		return
	}
	if p, err := s.resolve(relative); err == nil {
		os.Remove(p)
	}
}

func (s *Storage) resolve(relative string) (string, error) {
	p := filepath.Clean(filepath.Join(s.root, relative))
	filesDir := filepath.Join(s.root, "files")
	if p != filesDir && !strings.HasPrefix(p, filesDir+string(filepath.Separator)) {
		return "", errors.New("path outside the upload directory")
	}
	return p, nil
}

// PurgeStale removes partial uploads older than an hour, left behind by interrupted requests.
func (s *Storage) PurgeStale() {
	tmp := filepath.Join(s.root, "tmp")
	entries, err := os.ReadDir(tmp)
	if err != nil {
		return
	}
	cutoff := time.Now().Add(-time.Hour)
	for _, e := range entries {
		info, err := e.Info()
		if err == nil && info.ModTime().Before(cutoff) {
			os.Remove(filepath.Join(tmp, e.Name()))
		}
	}
}
