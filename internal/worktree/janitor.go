package worktree

import (
	"archive/tar"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/klauspost/compress/zstd"
	"github.com/lyu-xg/terrace/internal/model"
)

func (m *Manager) JanitorCleanup(repo, root, path, branch, base string, plan model.JanitorPlan) model.WorktreeCleanup {
	return m.cleanupWorktree(repo, root, path, branch, base, false, &plan)
}

const maxFile = 512 << 20
const maxArchive = 2 << 30

var protected = errors.New("protected")
var oversized = errors.New("oversized")
var archiveFailed = errors.New("archive")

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
	case ".venv", "venv", "__pycache__", ".cache", ".pytest_cache", ".ruff_cache", ".mypy_cache", "node_modules", ".venv-cache":
		return true
	}
	return false
}

type output struct {
	name           string
	size, modified int64
}

// Walk ignored entries explicitly. A nested repository or special file can
// contain data Git cannot recover, including inside an otherwise disposable cache.
func inventory(path string) ([]output, error) {
	names, err := git(path, "ls-files", "--others", "--ignored", "--exclude-standard", "--directory", "-z")
	if err != nil {
		return nil, archiveFailed
	}
	var files []output
	var total int64
	for name := range strings.SplitSeq(names, "\x00") {
		if name == "" {
			continue
		}
		if !filepath.IsLocal(name) {
			return nil, protected
		}
		var skip string
		err = filepath.WalkDir(filepath.Join(path, name), func(full string, d fs.DirEntry, err error) error {
			if err != nil {
				return archiveFailed
			}
			if d.Name() == ".git" || sensitive(d.Name()) {
				return protected
			}
			rel, err := filepath.Rel(path, full)
			if err != nil {
				return protected
			}
			if skip != "" && !strings.HasPrefix(full, skip+"/") {
				skip = ""
			}
			if d.IsDir() {
				if skip == "" {
					_, venv := os.Lstat(filepath.Join(full, "pyvenv.cfg"))
					_, conda := os.Lstat(filepath.Join(full, "conda-meta"))
					if cacheDir(d.Name()) || venv == nil || conda == nil {
						skip = full
					}
				}
				return nil
			}
			if skip != "" {
				return nil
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
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	return files, nil
}

func prepareArchive(path, tempDir string, plan model.JanitorPlan) error {
	files, err := inventory(path)
	if err != nil {
		return err
	}
	dest := plan.Archive
	if _, err = os.Lstat(dest); !os.IsNotExist(err) {
		return archiveFailed
	}
	if plan.DryRun {
		return nil
	}
	dir := filepath.Dir(dest)
	if os.MkdirAll(dir, 0700) != nil {
		return archiveFailed
	}
	if tempDir == "" {
		tempDir = dir
	}
	tmp, err := os.CreateTemp(tempDir, ".pending-*")
	if err != nil {
		return archiveFailed
	}
	defer os.Remove(tmp.Name())
	defer tmp.Close()
	if writeOutputs(tmp, path, files) != nil || tmp.Sync() != nil || tmp.Close() != nil {
		return archiveFailed
	}
	current, err := inventory(path)
	if err != nil || !slices.Equal(files, current) {
		return errors.New("changed")
	}
	// A hard link publishes atomically and never overwrites an earlier archive.
	if os.Link(tmp.Name(), dest) != nil {
		return archiveFailed
	}
	folder, err := os.Open(dir)
	if err != nil {
		return archiveFailed
	}
	defer folder.Close()
	if folder.Sync() != nil {
		return archiveFailed
	}
	return nil
}

func writeOutputs(w io.Writer, path string, files []output) error {
	root, err := os.OpenRoot(path)
	if err != nil {
		return err
	}
	defer root.Close()
	enc, err := zstd.NewWriter(w, zstd.WithEncoderConcurrency(1))
	if err != nil {
		return err
	}
	defer enc.Close()
	tw := tar.NewWriter(enc)
	for _, entry := range files {
		f, err := root.Open(entry.name)
		if err != nil {
			return err
		}
		info, err := f.Stat()
		if err != nil || !info.Mode().IsRegular() || info.Size() != entry.size || info.ModTime().UnixNano() != entry.modified {
			f.Close()
			return archiveFailed
		}
		h, err := tar.FileInfoHeader(info, "")
		if err == nil {
			h.Name = entry.name
			err = tw.WriteHeader(h)
		}
		if err == nil {
			_, err = io.CopyN(tw, f, entry.size)
		}
		f.Close()
		if err != nil {
			return err
		}
	}
	if err = tw.Close(); err != nil {
		return err
	}
	return enc.Close()
}
