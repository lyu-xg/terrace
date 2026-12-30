package worktree

import (
	"archive/tar"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"

	"github.com/klauspost/compress/zstd"
	"github.com/lyu-xg/terrace/internal/model"
)

func (m *Manager) JanitorCleanup(repo, root, path, branch, base string, plan model.JanitorPlan) model.WorktreeCleanup {
	return m.cleanupWorktree(repo, root, path, branch, base, false, &plan, plan.CopyPaths)
}

const maxFile = 512 << 20
const maxArchive = 2 << 30

var protected = errors.New("protected")
var oversized = errors.New("oversized")
var archiveFailed = errors.New("archive")

func prepareArchive(repo, path, tempDir string, plan model.JanitorPlan, base, ref, tip string) error {
	files, err := inventory(repo, path, plan.CopyPaths, true)
	if err != nil {
		return err
	}
	dest := plan.Archive
	if _, err = os.Lstat(dest); dest == "" || !os.IsNotExist(err) {
		return archiveFailed
	}
	if plan.Bundle != "" {
		if err := checkBundle(repo, plan.Bundle, base, tip); err != nil {
			return err
		}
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
	var bundle string
	if plan.Bundle != "" {
		bundle, err = writeBundle(repo, tempDir, base, ref, tip, maxArchive)
		if err != nil {
			return err
		}
		defer os.Remove(bundle)
	}
	current, err := inventory(repo, path, plan.CopyPaths, true)
	if err != nil || !slices.Equal(files, current) {
		return errors.New("changed")
	}
	if bundle != "" {
		if err := publishArchive(bundle, plan.Bundle); err != nil {
			return err
		}
	}
	if err := publishArchive(tmp.Name(), dest); err != nil {
		if bundle != "" {
			rollbackArchive(bundle, plan.Bundle)
		}
		return err
	}
	return nil
}

// A hard link publishes atomically and never overwrites an earlier archive.
func publishArchive(tmp, dest string) error {
	if os.Link(tmp, dest) != nil {
		return archiveFailed
	}
	if syncDir(filepath.Dir(dest)) != nil {
		rollbackArchive(tmp, dest)
		return archiveFailed
	}
	return nil
}

// Undo only our own hard link. A competing archive must survive a failed publish.
func rollbackArchive(tmp, dest string) {
	src, err := os.Lstat(tmp)
	if err != nil {
		return
	}
	if dst, err := os.Lstat(dest); err == nil && os.SameFile(src, dst) {
		_ = os.Remove(dest)
		_ = syncDir(filepath.Dir(dest))
	}
}

func syncDir(dir string) error {
	folder, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer folder.Close()
	return folder.Sync()
}

func writeOutputs(w io.Writer, path string, files []output) error {
	enc, err := zstd.NewWriter(w, zstd.WithEncoderConcurrency(1))
	if err != nil {
		return err
	}
	defer enc.Close()
	tw := tar.NewWriter(enc)
	for _, entry := range files {
		f, err := openRegular(path, entry.name)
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
