// Package chatsandbox isolates local CLI sessions for conversational turns.
package chatsandbox

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/lyu-xg/terrace/internal/model"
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
	if info, err := os.Stat("/usr/bin/jq"); err != nil || info.Mode()&0111 == 0 {
		caps["agy"] = Capability{Reason: "The agy chat hook requires /usr/bin/jq"}
	}
	return caps
}

// Prepare creates a private home, without inheriting workspace instructions,
// global hooks or CLI extensions. Only the driver's credential file is seeded.
func Prepare(root, name string, req *model.TurnRequest) (func(), error) {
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
	for _, dir := range []string{"work", "home", "config", "tmp", "inputs"} {
		if err := privateChatDir(filepath.Join(base, dir)); err != nil {
			return nil, err
		}
	}
	if err := seedChatAuth(base, name); err != nil {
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
	return cleanup, nil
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

func seedChatAuth(base, name string) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	src := map[string]string{"codex": ".codex/auth.json", "pi": ".pi/agent/auth.json", "claude": ".claude/.credentials.json", "agy": ".gemini/antigravity-cli/antigravity-oauth-token"}[name]
	target := filepath.Join(base, "config", filepath.Base(src))
	if name == "agy" {
		target = filepath.Join(base, "home", src)
	}
	info, err := os.Stat(filepath.Join(home, src))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if old, err := os.Lstat(target); err == nil && old.Mode().IsRegular() && !old.ModTime().Before(info.ModTime()) {
		return nil
	}
	data, err := os.ReadFile(filepath.Join(home, src))
	if err != nil {
		return err
	}
	if err = os.MkdirAll(filepath.Dir(target), 0700); err != nil {
		return err
	}
	return writePrivateFile(target, data)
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
		command = `if /usr/bin/jq -e -s 'length == 1 and .[0].toolCall.name == "search_web"' >/dev/null; then echo '{"decision":"allow"}'; else ` + deny + "; fi"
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
