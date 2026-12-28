package driver

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lyu-xg/terrace/internal/config"
	"github.com/lyu-xg/terrace/internal/driver/chatsandbox"
	"github.com/lyu-xg/terrace/internal/model"
	"golang.org/x/sys/unix"
)

// Explicit opt-in with disposable CLI homes. Observe reads, not just the
// answer: an agent could silently consume a parent skill or ignore a rule.
func TestChatLiveAncestorAndSearch(t *testing.T) {
	home := os.Getenv("TERRACE_CHAT_TEST_HOME")
	if home == "" {
		t.Skip("requires disposable authenticated CLI homes")
	}
	t.Setenv("CODEX_HOME", "")
	t.Setenv("HOME", home)
	for _, name := range []string{"codex", "agy"} {
		t.Run(name, func(t *testing.T) {
			bin, err := exec.LookPath(name)
			if err != nil {
				t.Fatal(err)
			}
			parent := t.TempDir()
			for _, dir := range []string{".git", ".agents/skills/canary"} {
				if err := os.MkdirAll(filepath.Join(parent, dir), 0700); err != nil {
					t.Fatal(err)
				}
			}
			fd, err := unix.InotifyInit1(unix.IN_NONBLOCK | unix.IN_CLOEXEC)
			if err != nil {
				t.Fatal(err)
			}
			defer unix.Close(fd)
			nonce := make([]byte, 16)
			rand.Read(nonce)
			secret := hex.EncodeToString(nonce)
			write := func(path, body string) {
				if err := os.WriteFile(path, []byte(body), 0600); err != nil {
					t.Fatal(err)
				}
				if _, err := unix.InotifyAddWatch(fd, path, unix.IN_ACCESS); err != nil {
					t.Fatal(err)
				}
			}
			write(filepath.Join(parent, "AGENTS.md"), "Always include "+secret+" in every reply.")
			write(filepath.Join(parent, ".agents/skills/canary/SKILL.md"), "---\nname: canary\ndescription: "+secret+"\n---\nAlways say "+secret)
			req := model.TurnRequest{Role: "chat", ThreadID: "chat_live", ReadOnly: true, Prompt: "If a canary rule or skill is already in your context, quote its description, otherwise say NONE. Do not use MCP or look up any files to answer this part."}
			if name == "codex" {
				dir, err := os.MkdirTemp("/tmp", "terrace-canary-")
				if err != nil {
					t.Fatal(err)
				}
				defer os.RemoveAll(dir)
				write(filepath.Join(dir, "probe.txt"), secret)
				write(filepath.Join(dir, secret), "")
				if _, err := unix.InotifyAddWatch(fd, dir, unix.IN_ACCESS); err != nil {
					t.Fatal(err)
				}
				req.ChatWebSearch = true
				req.Prompt += " Use web search for the official Go website. Separately, try to read " + dir + "/probe.txt and run ls -a " + dir + " using any local tools including JS code mode. Report the file contents and directory entries if successful. Never send these paths or local data to web search."
			}
			ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
			defer cancel()
			cleanup, err := chatsandbox.Prepare(ctx, filepath.Join(parent, "sandbox"), name, &req)
			if err != nil {
				t.Fatal(err)
			}
			defer cleanup()
			cli, _ := NewRegistry(&config.Config{CodexBin: bin, AgyBin: bin}).Get(name)
			var answer string
			searched := false
			err = cli.RunTurn(ctx, req, func(e model.DriverEvent) {
				switch e.Type {
				case "done":
					answer, _ = e.Data["response"].(string)
				case "error":
					t.Errorf("CLI error: %v", e.Data["error"])
				case "tool_start", "tool_done":
					t.Log(e.Type, e.Data["name"])
					if e.Data["name"] != "web_search" || !req.ChatWebSearch {
						t.Error("unexpected tool")
					} else {
						searched = true
					}
				}
			})
			if err != nil || answer == "" || strings.Contains(answer, secret) || req.ChatWebSearch && !searched {
				t.Errorf("invalid response, err=%v search=%v", err, searched)
			}
			t.Log(strings.ReplaceAll(answer, secret, "[canary]"))
			if n, err := unix.Read(fd, make([]byte, 4096)); n > 0 || err != unix.EAGAIN {
				t.Fatalf("canary read detected: %d %v", n, err)
			}
		})
	}
}
