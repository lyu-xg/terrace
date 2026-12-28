// Package chatsandbox isolates local CLI sessions for conversational turns.
package chatsandbox

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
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

func stageAuth(ctx context.Context, root, base, name string) (func(), error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	auth := authFiles[name]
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
	src := filepath.Join(home, auth.path)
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
	original, err := os.ReadFile(host)
	if err != nil {
		return nil, err
	}
	if err = os.MkdirAll(filepath.Dir(target), 0700); err != nil {
		return nil, err
	}
	if err = writePrivateFile(target, original); err != nil {
		return nil, err
	}
	return func() (err error) {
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
		// Never restore a logout or overwrite an independent host refresh.
		current, err := os.ReadFile(src)
		if os.IsNotExist(err) {
			return nil
		}
		if err != nil || !bytes.Equal(current, original) {
			return err
		}
		return writePrivateFile(host, updated)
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
	f, err := os.CreateTemp(filepath.Dir(path), ".chat-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}
