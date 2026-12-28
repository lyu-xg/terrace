// Package chatsandbox isolates local CLI sessions for conversational turns.
package chatsandbox

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/lyu-xg/terrace/internal/model"
	"golang.org/x/sys/unix"
)

type Capability struct {
	Supported bool   `json:"chat_supported"`
	Web       bool   `json:"supports_web_search"`
	Images    bool   `json:"supports_images"`
	Resume    bool   `json:"supports_resume"`
	Reason    string `json:"reason"`
}

func Capabilities() map[string]Capability {
	caps := map[string]Capability{
		"codex":  {Supported: true, Web: true, Images: true, Resume: true},
		"pi":     {Supported: true, Images: true, Resume: true},
		"claude": {Supported: true, Web: true, Images: true, Resume: true},
		"agy":    {Supported: true, Web: true, Resume: true},
	}
	if _, err := exec.LookPath("jq"); err != nil {
		caps["agy"] = Capability{Reason: "The agy chat hook requires jq"}
	}
	return caps
}

// Prepare creates a private home, without inheriting workspace instructions,
// global hooks or CLI extensions. Only the driver's credential file is seeded.
func Prepare(ctx context.Context, root, name string, req *model.TurnRequest) (func(), error) {
	if !Capabilities()[name].Supported || req.Role != "chat" || !filepath.IsAbs(root) || !strings.HasPrefix(req.ThreadID, "chat_") || filepath.Base(req.ThreadID) != req.ThreadID {
		return nil, errors.New("invalid chat sandbox")
	}
	base := filepath.Join(root, req.ThreadID, name)
	req.CtxDir = base
	req.Workdir = filepath.Join(base, "work")
	cleanup := func() {
		for _, dir := range []string{"tmp", "inputs"} {
			os.RemoveAll(filepath.Join(base, dir))
		}
	}
	for _, path := range []string{root, filepath.Dir(base), base} {
		if err := privateChatDir(path); err != nil {
			return nil, err
		}
	}
	cleanup()
	for _, dir := range []string{"work", "work/.git", "work/.git/refs", "work/.git/objects", "home", "config", "tmp", "inputs"} {
		if err := privateChatDir(filepath.Join(base, dir)); err != nil {
			return nil, err
		}
	}
	// An empty .git is not a repository to git rev-parse. Keep ancestor
	// discovery inside work even for drivers which consult Git.
	if err := writePrivateFile(filepath.Join(req.Workdir, ".git", "HEAD"), []byte("ref: refs/heads/main\n")); err != nil {
		return nil, err
	}
	if name == "agy" {
		if err := agyChatHook(req.Workdir, req.ChatWebSearch); err != nil {
			return nil, err
		}
	}
	if name == "codex" {
		for i := range req.Attachments {
			a := &req.Attachments[i]
			data, err := os.ReadFile(a.FilePath)
			if err != nil {
				cleanup()
				return nil, err
			}
			a.FilePath = filepath.Join(base, "inputs", fmt.Sprintf("image-%d%s", i, filepath.Ext(a.FilePath)))
			if err = os.WriteFile(a.FilePath, data, 0400); err != nil {
				cleanup()
				return nil, err
			}
		}
	}
	release, err := stageAuth(ctx, root, base, name)
	if err != nil {
		cleanup()
		return nil, err
	}
	return func() { release(); cleanup() }, nil
}

func privateChatDir(path string) error {
	if err := os.Mkdir(path, 0700); err != nil && !os.IsExist(err) {
		return err
	}
	info, err := os.Lstat(path)
	if err != nil || !info.IsDir() || info.Mode().Perm() != 0700 {
		return errors.New("unsafe chat sandbox directory")
	}
	return nil
}

// Hold one cancellable mutex per driver and an advisory lock across the
// entire CLI invocation. A second chat must seed from the rotated token.
type authFile struct {
	path string
	lock chan struct{}
}

var authFiles = map[string]authFile{
	"codex":  {".codex/auth.json", make(chan struct{}, 1)},
	"pi":     {".pi/agent/auth.json", make(chan struct{}, 1)},
	"claude": {".claude/.credentials.json", make(chan struct{}, 1)},
	"agy":    {".gemini/antigravity-cli/antigravity-oauth-token", make(chan struct{}, 1)},
}

// CodexAuthPath is shared by the isolated Chat and briefing homes. Only
// the login follows CODEX_HOME, never the host configuration or plugins.
func CodexAuthPath() (string, error) {
	dir := os.Getenv("CODEX_HOME")
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		dir = filepath.Join(home, ".codex")
	}
	return filepath.Abs(filepath.Join(dir, "auth.json"))
}

func stageAuth(ctx context.Context, root, base, name string) (func(), error) {
	auth := authFiles[name]
	var src string
	var err error
	if name == "codex" {
		src, err = CodexAuthPath()
	} else {
		var home string
		home, err = os.UserHomeDir()
		src = filepath.Join(home, auth.path)
	}
	if err != nil {
		return nil, err
	}
	select {
	case auth.lock <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	f, err := os.OpenFile(filepath.Join(root, "."+name+".lock"), os.O_CREATE|os.O_RDWR|unix.O_NOFOLLOW, 0600)
	if err != nil {
		<-auth.lock
		return nil, err
	}
	unlock := func() { f.Close(); <-auth.lock }
	for {
		err = unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB)
		if err == nil {
			break
		}
		if !errors.Is(err, unix.EWOULDBLOCK) {
			unlock()
			return nil, err
		}
		select {
		case <-ctx.Done():
			unlock()
			return nil, ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
	target := filepath.Join(base, "config", filepath.Base(auth.path))
	if name == "agy" {
		target = filepath.Join(base, "home", auth.path)
	}
	syncBack, err := seedChatAuth(src, target)
	if err != nil {
		unlock()
		return nil, err
	}
	return func() {
		defer unlock()
		if err := syncBack(); err != nil {
			slog.Error("chat credential sync failed", "driver", name, "error", err)
		}
	}, nil
}

func seedChatAuth(src, target string) (func() error, error) {
	// Remove any old copy, including after logout or an interrupted turn.
	remove := func() error {
		if err := os.Remove(target); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	if err := remove(); err != nil {
		return nil, err
	}
	host, err := filepath.EvalSymlinks(src)
	if os.IsNotExist(err) {
		return remove, nil
	}
	if err != nil {
		return nil, err
	}
	// Keep the original inode pinned until cleanup, including across
	// unlink/re-login with identical bytes.
	source, err := os.OpenFile(host, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	seeded := false
	defer func() {
		if !seeded {
			source.Close()
		}
	}()
	identity, err := source.Stat()
	if err != nil || !identity.Mode().IsRegular() {
		return nil, errors.New("invalid host credentials")
	}
	original, err := io.ReadAll(source)
	if err != nil {
		return nil, err
	}
	if err = os.MkdirAll(filepath.Dir(target), 0700); err != nil {
		return nil, err
	}
	if err = writePrivateFile(target, original); err != nil {
		return nil, err
	}
	seeded = true
	return func() (err error) {
		defer source.Close()
		defer func() { err = errors.Join(err, remove()) }()
		info, err := os.Lstat(target)
		if os.IsNotExist(err) {
			return nil
		}
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return errors.New("invalid staged credentials")
		}
		updated, err := os.ReadFile(target)
		if err != nil || bytes.Equal(updated, original) {
			return err
		}
		if !json.Valid(updated) {
			return errors.New("invalid refreshed credentials")
		}
		// Stage the replacement first. Check both the configured path and
		// its original target under lock immediately before the exchange.
		tmp, err := privateTemp(host, updated)
		if err != nil {
			return err
		}
		defer os.Remove(tmp)
		if err = unix.Flock(int(source.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
			return err
		}
		current, err := io.ReadAll(io.NewSectionReader(source, 0, int64(len(original))+1))
		if err != nil || !bytes.Equal(current, original) {
			return err
		}
		resolved, err := filepath.EvalSymlinks(src)
		if os.IsNotExist(err) || err == nil && resolved != host {
			return nil
		}
		if err != nil {
			return err
		}
		now, err := os.Lstat(host)
		if os.IsNotExist(err) || err == nil && !os.SameFile(identity, now) {
			return nil
		}
		if err != nil {
			return err
		}
		// Unlike rename, exchange fails if logout unlinks the destination
		// between that last identity check and publication.
		if err := exchangeAuth(tmp, host); !os.IsNotExist(err) {
			return err
		}
		return nil
	}, nil
}

type object = map[string]any

func agyChatHook(work string, web bool) error {
	dir := filepath.Join(work, ".agents")
	if err := privateChatDir(dir); err != nil {
		return err
	}
	// agy 1.6.4 supplies toolCall.name. An unknown/malformed input must be denied.
	deny := `echo '{"decision":"deny","reason":"This tool is disabled in chat"}'`
	command := deny
	if web {
		command = `if jq -e -s 'length == 1 and .[0].toolCall.name == "search_web"' >/dev/null; then echo '{"decision":"allow"}'; else ` + deny + "; fi"
	}
	hook := object{"type": "command", "command": command}
	config := object{"hooks": object{"PreToolUse": []object{{"matcher": "*", "hooks": []object{hook}}}}}
	data, err := json.Marshal(config)
	if err != nil {
		return err
	}
	return writePrivateFile(filepath.Join(dir, "hooks.json"), data)
}

func writePrivateFile(path string, data []byte) error {
	tmp, err := privateTemp(path, data)
	if err != nil {
		return err
	}
	defer os.Remove(tmp)
	return os.Rename(tmp, path)
}

func privateTemp(path string, data []byte) (string, error) {
	f, err := os.CreateTemp(filepath.Dir(path), ".chat-*")
	if err != nil {
		return "", err
	}
	_, err = f.Write(data)
	if err = errors.Join(err, f.Close()); err != nil {
		os.Remove(f.Name())
		return "", err
	}
	return f.Name(), nil
}
