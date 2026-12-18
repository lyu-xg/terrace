package server

import (
	"context"
	"errors"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/lyu-xg/terrace/internal/model"
)

// Registered only on OperatorHandler, behind the UID-0 Unix listener.
func (s *Server) hygieneReport(w http.ResponseWriter, r *http.Request) (any, error) {
	w.Header().Set("Cache-Control", "no-store")
	var opts model.HygieneOptions
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return nil, badRequest("Malformed report query")
	}
	for key, values := range query {
		if len(values) != 1 {
			return nil, badRequest("Duplicate report option")
		}
		switch key {
		case "project":
			opts.ProjectID = strings.TrimSpace(values[0])
			if opts.ProjectID == "" {
				return nil, badRequest("Missing project ID")
			}
		case "titles", "keys":
			value, err := strconv.ParseBool(values[0])
			if err != nil {
				return nil, badRequest("Invalid report option")
			}
			if key == "titles" {
				opts.Titles = value
			} else {
				opts.Keys = value
			}
		default:
			return nil, badRequest("Unknown report option")
		}
	}
	opts.Policy, _, err = s.readHygienePolicy()
	if err != nil {
		return nil, err
	}
	report, err := s.orch.HygieneReport(r.Context(), opts)
	if err != nil {
		return nil, err
	}
	if opts.ProjectID != "" && len(report.Projects) == 0 {
		return nil, notFound("Project not found")
	}
	i := &report.Instance
	i.Version = s.version
	for path, size := range map[string]*int64{s.cfg.DBPath: &i.DBBytes, s.cfg.DBPath + "-wal": &i.WALBytes} {
		info, err := os.Stat(path)
		if err != nil {
			if path != s.cfg.DBPath && errors.Is(err, fs.ErrNotExist) {
				continue
			}
			return nil, err
		}
		*size = info.Size()
	}
	i.BackupsBytes, err = backupBytes(r.Context(), filepath.Join(s.cfg.DataDir, "backups"))
	return report, err
}

// Sum regular files only. WalkDir never follows symlinks outside backups.
func backupBytes(ctx context.Context, root string) (int64, error) {
	var total int64
	err := filepath.WalkDir(root, func(_ string, d fs.DirEntry, err error) error {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if d.Type().IsRegular() {
			info, err := d.Info()
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			if err != nil {
				return err
			}
			total += info.Size()
		}
		return nil
	})
	return total, err
}
