// Package evidence provides the workspace file boundary shared by server and runner.
package evidence

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
)

const MaxBytes = 10 << 20

func SensitiveName(filename string) bool {
	name := strings.ToLower(filepath.Base(filename))
	switch name {
	case ".env", ".netrc", ".npmrc", ".pypirc", ".pgpass":
		return true
	}
	if strings.HasPrefix(name, ".env.") || strings.Contains(name, "id_rsa") || strings.Contains(name, "id_ed25519") ||
		strings.HasSuffix(name, ".pem") || strings.HasSuffix(name, ".key") {
		return true
	}
	return false
}

// Read rejects symlinks even when they stay inside the workspace.
func Read(base, workdir, path string) ([]byte, error) {
	if !filepath.IsAbs(base) {
		return nil, errors.New("thread workspace unavailable")
	}
	if strings.TrimSpace(path) == "" || slices.Contains(strings.Split(path, string(filepath.Separator)), "..") {
		return nil, errors.New("provide a file path without parent traversal")
	}
	info, err := os.Lstat(base)
	if err != nil || !info.IsDir() {
		return nil, errors.New("invalid thread workspace")
	}
	root, err := os.OpenRoot(base)
	if err != nil {
		return nil, errors.New("cannot open thread workspace")
	}
	defer root.Close()
	if opened, err := root.Stat("."); err != nil || !os.SameFile(info, opened) {
		return nil, errors.New("thread workspace changed while opening")
	}

	rel := filepath.Clean(path)
	if filepath.IsAbs(path) {
		rel, err = filepath.Rel(base, path)
		if err != nil || !filepath.IsLocal(rel) {
			return nil, errors.New("evidence path outside thread workspace")
		}
	} else if dir, err := filepath.Rel(base, workdir); err == nil && dir != "." && filepath.IsLocal(dir) {
		// Prefer the working directory and allow checkout-relative paths too.
		candidate := filepath.Join(dir, rel)
		if _, err := root.Lstat(candidate); !errors.Is(err, os.ErrNotExist) {
			rel = candidate
		}
	}
	// os.Root contains symlinks but permits those resolving within the root.
	// Reject those too, and ensure the opened file is the entry we checked.
	for dir := filepath.Dir(rel); dir != "."; dir = filepath.Dir(dir) {
		if entry, err := root.Lstat(dir); err != nil || !entry.IsDir() {
			return nil, errors.New("invalid evidence directory or symlink")
		}
	}
	entry, err := root.Lstat(rel)
	if err != nil || !entry.Mode().IsRegular() {
		return nil, errors.New("evidence must be a regular file, without symlinks")
	}
	f, err := root.OpenFile(rel, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_NOCTTY, 0)
	if err != nil {
		return nil, errors.New("cannot open evidence file")
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !opened.Mode().IsRegular() || !os.SameFile(entry, opened) || opened.Mode().Perm()&0111 != 0 {
		return nil, errors.New("evidence must be a regular, non-executable file")
	}
	if opened.Size() == 0 {
		return nil, errors.New("evidence file is empty")
	}
	if opened.Size() > MaxBytes {
		return nil, errors.New("evidence exceeds 10 MiB")
	}
	data, err := io.ReadAll(io.LimitReader(f, MaxBytes+1))
	if err != nil {
		return nil, errors.New("cannot read evidence file")
	}
	if len(data) == 0 {
		return nil, errors.New("evidence file is empty")
	}
	if len(data) > MaxBytes {
		return nil, errors.New("evidence exceeds 10 MiB")
	}
	return data, nil
}
