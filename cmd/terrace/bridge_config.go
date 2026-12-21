package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/lyu-xg/terrace/internal/config"
)

type bridgeConfig struct {
	DisableDrivers []string          `json:"disable_drivers,omitempty"`
	Drivers        []string          `json:"drivers,omitempty"`
	DefaultWorkdir *string           `json:"default_workdir,omitempty"`
	Workspaces     map[string]string `json:"workspaces,omitempty"`
}

func (c *bridgeConfig) flags(f *flag.FlagSet, run bool) {
	f.Func("disable-driver", "exclude drivers (comma-separated, repeatable)", func(v string) error {
		c.DisableDrivers = append(c.DisableDrivers, strings.Split(v, ",")...)
		return nil
	})
	f.Func("drivers", "allow only these comma-separated drivers", func(v string) error {
		c.Drivers = strings.Split(v, ",")
		return nil
	})
	if run {
		f.Func("workdir", "absolute default shared workspace", func(v string) error {
			c.DefaultWorkdir = &v
			return nil
		})
		c.Workspaces = map[string]string{}
		f.Func("workspace", "map a project or repo ID or name to an absolute directory (key=path)", func(v string) error {
			k, path, _ := strings.Cut(v, "=")
			c.Workspaces[k] = path
			return nil
		})
	}
}

func validateBridgePath(path string) error {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path || strings.ContainsRune(path, 0) {
		return errors.New("bridge workspace requires a clean absolute path")
	}
	return nil
}

func (c bridgeConfig) validate() error {
	for _, list := range [][]string{c.Drivers, c.DisableDrivers} {
		for _, name := range list {
			if !slices.Contains(config.CatalogDriverOrder(), name) {
				return fmt.Errorf("unknown bridge driver %q", name)
			}
		}
	}
	for key, path := range c.Workspaces {
		if strings.TrimSpace(key) == "" {
			return errors.New("empty bridge workspace key")
		}
		if err := validateBridgePath(path); err != nil {
			return err
		}
	}
	if c.DefaultWorkdir != nil {
		return validateBridgePath(*c.DefaultWorkdir)
	}
	return nil
}

func (c bridgeConfig) enabled(name string) bool {
	return (c.Drivers == nil || slices.Contains(c.Drivers, name)) && !slices.Contains(c.DisableDrivers, name)
}

func readBridgeConfig(path string) (bridgeConfig, error) {
	var c bridgeConfig
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return c, nil
	}
	if err != nil {
		return c, err
	}
	if !info.Mode().IsRegular() {
		return c, errors.New("config.json must be a regular file without symlinks")
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return c, err
	}
	defer f.Close()
	if opened, err := f.Stat(); err != nil || !os.SameFile(info, opened) {
		return c, errors.New("config.json changed while opening")
	}
	dec := json.NewDecoder(f)
	dec.DisallowUnknownFields()
	var file *bridgeConfig
	if err := dec.Decode(&file); err != nil {
		return c, fmt.Errorf("config.json: %w", err)
	}
	if file == nil || dec.Decode(new(any)) != io.EOF {
		return c, errors.New("config.json requires a single object")
	}
	return *file, file.validate()
}

func loadBridgeConfig(dir string, overrides bridgeConfig) (bridgeConfig, error) {
	c, err := readBridgeConfig(filepath.Join(dir, "config.json"))
	if err != nil {
		return c, err
	}
	if err := overrides.validate(); err != nil {
		return c, err
	}
	c.DisableDrivers = append(c.DisableDrivers, overrides.DisableDrivers...)
	if overrides.Drivers != nil {
		c.Drivers = overrides.Drivers
	}
	if overrides.DefaultWorkdir != nil {
		c.DefaultWorkdir = overrides.DefaultWorkdir
	}
	if c.Workspaces == nil {
		c.Workspaces = map[string]string{}
	}
	maps.Copy(c.Workspaces, overrides.Workspaces)
	return c, nil
}
