package chatsandbox

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/lyu-xg/terrace/internal/model"
	"golang.org/x/sys/unix"
)

func TestChatSandboxCodexConfiguredHome(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	dir := t.TempDir()
	t.Setenv("CODEX_HOME", dir)
	const token = `{"synthetic":true}`
	src := filepath.Join(dir, "auth.json")
	if err := os.WriteFile(src, []byte(token), 0600); err != nil {
		t.Fatal(err)
	}
	req := model.TurnRequest{Role: "chat", ThreadID: "chat_example"}
	cleanup, err := Prepare(t.Context(), filepath.Join(t.TempDir(), "sandbox"), "codex", &req)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	data, err := os.ReadFile(filepath.Join(req.CtxDir, "config", "auth.json"))
	if err != nil || string(data) != token {
		t.Fatal("configured login not seeded", err)
	}
}

func TestChatSandboxCredentialRace(t *testing.T) {
	for _, action := range []string{"logout", "replaced", "locked", "retargeted"} {
		t.Run(action, func(t *testing.T) {
			dir := t.TempDir()
			src, target := filepath.Join(dir, "login"), filepath.Join(dir, "copy")
			check := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			check(os.WriteFile(src, []byte("{}"), 0600))
			link := filepath.Join(dir, "auth")
			check(os.Symlink(src, link))
			syncBack, err := seedChatAuth(link, target)
			check(err)
			check(os.WriteFile(target, []byte("[1]"), 0600))
			switch action {
			case "logout":
				check(os.Remove(src))
			case "replaced":
				check(os.Remove(src))
				check(os.WriteFile(src, []byte("{}"), 0600))
			case "locked":
				f, err := os.Open(src)
				check(err)
				defer f.Close()
				check(unix.Flock(int(f.Fd()), unix.LOCK_EX))
			case "retargeted":
				check(os.Remove(link))
				check(os.WriteFile(link, []byte("{}"), 0600))
			}
			err = syncBack()
			if action != "locked" {
				check(err)
			}
			if _, err := os.Stat(target); !os.IsNotExist(err) {
				t.Fatal("staged login retained")
			}
			data, err := os.ReadFile(src)
			if action == "logout" {
				if !os.IsNotExist(err) {
					t.Fatal("logout undone")
				}
			} else if err != nil || string(data) != "{}" {
				t.Fatal("host login overwritten")
			}
		})
	}
}
