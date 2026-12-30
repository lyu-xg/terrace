package worktree

import (
	"crypto/sha256"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/sys/unix"
)

func sensitive(name string) bool {
	name = strings.ToLower(name)
	switch name {
	case ".env", ".ssh", ".aws", ".gnupg", ".netrc", ".npmrc", ".pypirc", ".git-credentials", "credentials", "credentials.json", "id_rsa", "id_ed25519", "secrets", "secrets.json":
		return true
	}
	return strings.HasPrefix(name, ".env.") || strings.HasSuffix(name, ".pem") || strings.HasSuffix(name, ".key")
}

func cacheDir(name string) bool {
	switch name {
	case ".venv", "venv", "__pycache__", ".cache", ".pytest_cache", ".ruff_cache", ".mypy_cache", "node_modules", ".venv-cache",
		".tox", ".next", ".nuxt", ".vite", ".turbo", ".parcel-cache", ".gradle", "htmlcov":
		return true
	}
	return false
}

func cacheFile(name string) bool {
	return name == ".DS_Store" || name == ".coverage" || name == "coverage.xml" ||
		strings.HasSuffix(name, ".pyc") || strings.HasSuffix(name, ".pyo")
}

func (m *Manager) HasRetainedIgnoredFiles(repo, dir string, copyPaths []string) (bool, error) {
	_, err := inventory(repo, dir, copyPaths, false)
	if errors.Is(err, protected) {
		return true, nil
	}
	return false, err
}

type output struct {
	name           string
	size, modified int64
}

// Git can collapse ignored directories and omit special files such as FIFOs
// entirely. Walk the checkout once, including caches, without following links.
// Only ignored regular files can become archive members.
func inventory(repo, path string, copies []string, archive bool) ([]output, error) {
	names, err := git(path, "ls-files", "--others", "--ignored", "--exclude-standard", "--directory", "-z")
	if err != nil {
		return nil, archiveFailed
	}
	ignored := make(map[string]bool)
	for name := range strings.SplitSeq(names, "\x00") {
		if name == "" {
			continue
		}
		if !filepath.IsLocal(name) {
			return nil, protected
		}
		ignored[filepath.Clean(name)] = true
	}
	root, err := os.OpenRoot(path)
	if err != nil {
		return nil, archiveFailed
	}
	defer root.Close()
	var files []output
	var copied []string
	var total int64
	var walk func(string, bool, bool, bool) error
	walk = func(dir string, excluded, cache, secret bool) error {
		entries, err := fs.ReadDir(root.FS(), dir)
		if err != nil {
			return archiveFailed
		}
		// A tracked package can share a cache directory's name.
		if dir != "." && excluded && !cache {
			cache = cacheDir(filepath.Base(dir)) || slices.ContainsFunc(entries, func(d fs.DirEntry) bool {
				return d.Name() == "pyvenv.cfg" && d.Type().IsRegular() || d.Name() == "conda-meta" && d.IsDir()
			})
		}
		for _, d := range entries {
			name := d.Name()
			rel := filepath.Join(dir, name)
			if strings.EqualFold(name, ".git") {
				if rel == ".git" && d.Type().IsRegular() {
					continue
				}
				return protected
			}
			isIgnored := excluded || ignored[rel]
			if d.IsDir() {
				if isIgnored && sensitive(name) {
					return protected
				}
				if err := walk(rel, isIgnored, cache, secret || sensitive(name)); err != nil {
					return err
				}
				continue
			}
			link := d.Type()&fs.ModeSymlink != 0
			if !link && !d.Type().IsRegular() {
				return protected
			}
			if !isIgnored {
				continue
			}
			// An explicit, byte-identical preparation copy is the only
			// exception for a credential file. Never archive its contents.
			if slices.Contains(copies, rel) {
				if link {
					return protected
				}
				copied = append(copied, rel)
				continue
			}
			if secret || sensitive(name) {
				return protected
			}
			if cache || link && archive || !link && cacheFile(name) {
				continue
			}
			if !archive {
				return protected
			}
			info, err := d.Info()
			if err != nil || !info.Mode().IsRegular() {
				return protected
			}
			total += info.Size()
			if info.Size() > maxFile || total > maxArchive || len(files) >= 100000 {
				return oversized
			}
			files = append(files, output{rel, info.Size(), info.ModTime().UnixNano()})
		}
		return nil
	}
	if err := walk(".", false, false, false); err != nil {
		return nil, err
	}
	// Compare copies last. Traversing a large dependency tree can take
	// considerably longer than checking a short list of setup files.
	for _, rel := range copied {
		if !sameCopy(repo, path, rel) {
			return nil, protected
		}
	}
	return files, nil
}

// Pin each parent while opening the next component. O_NOFOLLOW on just the
// final component would still allow a swapped parent to redirect the read.
func openRegular(dir, rel string) (*os.File, error) {
	if !filepath.IsLocal(rel) {
		return nil, protected
	}
	const flags = unix.O_RDONLY | unix.O_CLOEXEC | unix.O_NOFOLLOW | unix.O_NONBLOCK
	fd, err := unix.Open(dir, flags|unix.O_DIRECTORY, 0)
	if err != nil {
		return nil, err
	}
	for {
		name, rest, more := strings.Cut(rel, string(filepath.Separator))
		mode := flags
		if more {
			mode |= unix.O_DIRECTORY
		} else {
			var st unix.Stat_t
			if unix.Fstatat(fd, name, &st, unix.AT_SYMLINK_NOFOLLOW) != nil || st.Mode&unix.S_IFMT != unix.S_IFREG {
				unix.Close(fd)
				return nil, protected
			}
		}
		next, err := unix.Openat(fd, name, mode, 0)
		unix.Close(fd)
		if err != nil {
			return nil, err
		}
		fd = next
		if !more {
			break
		}
		rel = rest
	}
	f := os.NewFile(uintptr(fd), rel)
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		f.Close()
		return nil, protected
	}
	return f, nil
}

func sameCopy(repo, dir, rel string) bool {
	if !ValidCopyPath(rel) {
		return false
	}
	src, err := openRegular(repo, rel)
	if err != nil {
		return false
	}
	defer src.Close()
	dst, err := openRegular(dir, rel)
	if err != nil {
		return false
	}
	defer dst.Close()
	a, err := src.Stat()
	b, dstErr := dst.Stat()
	if err != nil || dstErr != nil || a.Size() > maxFile || b.Size() > maxFile || a.Size() != b.Size() {
		return false
	}
	h1, h2 := sha256.New(), sha256.New()
	if _, err := io.CopyN(h1, src, a.Size()); err != nil {
		return false
	}
	if _, err := io.CopyN(h2, dst, b.Size()); err != nil || !slices.Equal(h1.Sum(nil), h2.Sum(nil)) {
		return false
	}
	unchanged := func(root string, before os.FileInfo) bool {
		f, err := openRegular(root, rel)
		if err != nil {
			return false
		}
		defer f.Close()
		after, err := f.Stat()
		return err == nil && os.SameFile(before, after) && before.Size() == after.Size() && before.ModTime().Equal(after.ModTime())
	}
	return unchanged(repo, a) && unchanged(dir, b)
}
