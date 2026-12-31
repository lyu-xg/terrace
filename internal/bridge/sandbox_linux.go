package bridge

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strings"
	"time"
	"unicode"

	"github.com/lyu-xg/terrace/internal/model"
)

func (o *RunOptions) probeBwrap(ctx context.Context) error {
	if o.BwrapBin == "" {
		o.BwrapBin = "bwrap"
	}
	bin, err := exec.LookPath(o.BwrapBin)
	if err != nil {
		return fmt.Errorf("bwrap unavailable: %w", err)
	}
	o.BwrapBin, err = filepath.Abs(bin)
	if err != nil {
		return err
	}
	o.Dir, err = canonicalDir(o.Dir)
	if err != nil {
		return err
	}
	layout, err := o.sandboxArgs()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, o.BwrapBin, append(layout.Args, "--", "/bin/true")...)
	cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + sandboxHome, "TMPDIR=/tmp"}
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("bwrap probe failed: %w: %s", err, strings.TrimSpace(string(out)))
	}
	for i, driver := range o.Drivers {
		o.Drivers[i].PersistentSession = layout.persistent[driver.Name]
	}
	return nil
}

func within(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && filepath.IsLocal(rel)
}

func canonicalDir(path string) (string, error) {
	if !filepath.IsAbs(path) {
		return "", errors.New("sandbox requires absolute host directories")
	}
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", err
	}
	if info, err := os.Stat(real); err != nil || !info.IsDir() {
		return "", errors.New("invalid sandbox host directory")
	}
	return real, nil
}

type sandboxLayout struct {
	model.CommandSandbox
	state, cliHome string
	homes          []string
	persistent     map[string]bool
}

// Resolve both sides of every host boundary before comparing paths. The
// optional cli-home may be absent, but a symlink must never turn another
// piece of runner state into an allowed credential directory.
func (o *RunOptions) sandboxPaths() (*sandboxLayout, error) {
	state, err := canonicalDir(o.Dir)
	if err != nil {
		return nil, err
	}
	l := &sandboxLayout{state: state, cliHome: filepath.Join(state, "cli-home"), persistent: make(map[string]bool)}
	if _, err := os.Lstat(l.cliHome); !os.IsNotExist(err) {
		real, err := canonicalDir(l.cliHome)
		if err != nil || real != l.cliHome {
			return nil, errors.New("invalid sandbox cli-home")
		}
	}
	u, err := user.Current()
	if err != nil {
		return nil, err
	}
	for _, path := range []string{u.HomeDir, os.Getenv("HOME")} {
		home, err := canonicalDir(path)
		if err != nil {
			return nil, err
		}
		l.homes = append(l.homes, home)
	}
	return l, nil
}

func (l *sandboxLayout) checkSource(src string) error {
	switch src {
	case "/", "/etc", "/home", "/root", "/var", "/tmp":
		return errors.New("unsafe sandbox source")
	}
	for _, path := range []string{"/dev", "/sys", "/proc", "/run"} {
		if within(path, src) {
			return errors.New("unsafe sandbox source")
		}
	}
	for _, home := range l.homes {
		if within(src, home) {
			return errors.New("cannot mount the runner home")
		}
	}
	if within(src, l.state) {
		return errors.New("cannot mount runner state")
	}
	return nil
}

var systemDirs = []string{"/usr", "/bin", "/sbin", "/lib", "/lib64", "/lib32"}

func reservedTarget(dst string) bool {
	if dst == "/" || dst == sandboxHome || within("/run", dst) && !within(sandboxHome, dst) {
		return true
	}
	for _, root := range []string{"/tmp", "/dev", "/proc", sandboxWork, "/etc"} {
		if within(root, dst) {
			return true
		}
	}
	for _, root := range systemDirs {
		if within(root, dst) {
			return true
		}
	}
	return false
}

func (l *sandboxLayout) addMount(v string, writable bool) error {
	src, dst, ok := strings.Cut(v, ":")
	if !ok {
		dst = src
	}
	if strings.IndexFunc(v, unicode.IsControl) >= 0 || !filepath.IsAbs(src) || !filepath.IsAbs(dst) || filepath.Clean(dst) != dst || strings.Contains(dst, ":") || reservedTarget(dst) {
		return errors.New("invalid or reserved sandbox mount, expected absolute src[:dst]")
	}
	src, err := filepath.EvalSymlinks(src)
	if err != nil {
		return err
	}
	if strings.IndexFunc(src, unicode.IsControl) >= 0 {
		return errors.New("invalid sandbox source")
	}
	if err = l.checkSource(src); err != nil {
		return err
	}
	info, err := os.Stat(src)
	if err != nil || (!info.IsDir() && !info.Mode().IsRegular()) {
		return errors.New("sandbox mount requires directory or regular file")
	}
	if within(l.state, src) && (src == l.cliHome || !within(l.cliHome, src) || writable && !info.IsDir()) {
		return errors.New("reserved runner state")
	}
	flag := "--ro-bind"
	if writable {
		flag = "--bind"
	}
	l.Args = append(l.Args, flag, src, dst)
	l.CLIMounts = append(l.CLIMounts, model.SandboxMount{Source: src, Target: dst})
	for driver, dir := range map[string]string{"agy": ".gemini", "codex": ".codex", "claude": ".claude", "pi": ".pi"} {
		if dst == filepath.Join(sandboxHome, dir) {
			l.persistent[driver] = writable && info.IsDir()
		}
	}
	return nil
}

func (o *RunOptions) sandboxArgs() (*sandboxLayout, error) {
	l, err := o.sandboxPaths()
	if err != nil {
		return nil, err
	}
	l.Args = []string{"--unshare-user", "--unshare-pid", "--unshare-ipc", "--unshare-uts", "--die-with-parent", "--new-session", "--cap-drop", "ALL", "--tmpfs", "/"}
	for _, path := range systemDirs {
		if _, err := os.Lstat(path); os.IsNotExist(err) {
			continue
		}
		real, err := canonicalDir(path)
		if err != nil {
			return nil, err
		}
		if err = l.checkSource(real); err != nil {
			return nil, err
		}
		l.Args = append(l.Args, "--ro-bind", real, path)
		l.CLIMounts = append(l.CLIMounts, model.SandboxMount{Source: path, Target: path})
	}
	for _, path := range []string{"/etc/ld.so.cache", "/etc/hosts", "/etc/resolv.conf", "/etc/nsswitch.conf", "/etc/passwd", "/etc/group", "/etc/ssl/certs", "/etc/localtime"} {
		if _, err := os.Stat(path); err == nil {
			l.Args = append(l.Args, "--ro-bind", path, path)
		}
	}
	l.Args = append(l.Args, "--proc", "/proc", "--dev", "/dev", "--tmpfs", "/tmp", "--tmpfs", "/dev/shm", "--tmpfs", "/run", "--perms", "0700", "--dir", sandboxHome)
	for i, entries := range [][]string{o.SandboxRO, o.SandboxRW} {
		for _, v := range entries {
			if err := l.addMount(v, i == 1); err != nil {
				return nil, err
			}
		}
	}
	return l, nil
}

func (s *connection) bwrapTurn(t *localTurn, req *model.TurnRequest) error {
	l, err := s.sandboxArgs()
	if err != nil {
		return err
	}
	dir, err := canonicalDir(t.dir)
	if err != nil {
		return err
	}
	if err = l.checkSource(dir); err != nil {
		return err
	}
	if within(l.state, dir) && (!component.MatchString(req.ThreadID) || !within(filepath.Join(l.state, "workspaces", req.ThreadID), dir)) {
		return errors.New("cannot use runner state as workspace")
	}
	args := l.Args
	// The socket parent is unique, mode 0700 and owned by localTurn.close.
	// Keep writable CLI context separate from the read-only hub socket.
	req.CtxDir = filepath.Join(filepath.Dir(req.HubSock), "context")
	if err = os.Mkdir(req.CtxDir, 0700); err != nil {
		return err
	}
	bin, err := os.Executable()
	if err != nil {
		return err
	}
	args = append(args, "--bind", req.CtxDir, req.CtxDir, "--ro-bind", req.HubSock, sandboxRoot+"/hub.sock", "--ro-bind", bin, sandboxRoot+"/terrace")
	req.HubSock = sandboxRoot + "/hub.sock"
	req.MCPBridgeCmd = []string{sandboxRoot + "/terrace", "mcp-bridge"}
	if !req.ScheduledBrief && !req.ExternalReadOnly {
		bind := "--bind"
		if req.ReadOnly || model.IsExplainWorker(req.ThreadID) {
			bind = "--ro-bind"
		}
		args = append(args, bind, dir, sandboxWork)
		if len(req.Attachments) > 0 {
			args = append(args, "--ro-bind", t.attachmentDir, sandboxAttachments)
		}
	}
	l.Binary, l.Args, l.Home, l.AttachmentDir = s.BwrapBin, args, sandboxHome, t.attachmentDir
	l.PersistentSession = l.persistent[t.offer.Driver]
	if !l.PersistentSession {
		req.RemoteSessionID = ""
	}
	req.Sandbox = &l.CommandSandbox
	return nil
}
