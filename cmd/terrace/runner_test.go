package main

import (
	"context"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lyu-xg/terrace/internal/db"
	"github.com/lyu-xg/terrace/internal/model"
	"github.com/lyu-xg/terrace/internal/orchestrator"
	"github.com/lyu-xg/terrace/internal/remote"
	"github.com/lyu-xg/terrace/internal/runner"
	"github.com/lyu-xg/terrace/internal/worktree"
)

// Re-exec this test binary through the production CLI parser, including
// the detached supervisor and its process-group guardians.
func TestMain(m *testing.M) {
	if os.Getenv("TERRACE_TEST_RUNNER_CHILD") == "1" {
		main()
		return
	}
	os.Exit(m.Run())
}

const fakeClaude = `
IFS= read -r frame
uuid=$(printf '%s' "$frame" | sed -n 's/.*"uuid":"\([^"]*\)".*/\1/p')
printf '{"type":"assistant","session_id":"fixture","message":{"id":"m","content":[{"type":"text","text":"remote reply"}]}}\n'
printf '{"type":"result","session_id":"fixture","is_error":false,"result":"remote reply","user_message_uuids":["%s"]}\n' "$uuid"
printf '{"type":"command_lifecycle","command_uuid":"%s","state":"completed","session_id":"fixture"}\n' "$uuid"
cat >/dev/null
`

const fakeCodex = `
read -r init
echo '{"id":1,"result":{"userAgent":"fixture"}}'
read -r initialized
read -r thread
echo '{"id":2,"result":{"thread":{"id":"fixture"}}}'
read -r turn
echo '{"id":3,"result":{"turn":{"id":"t","status":"inProgress","items":[]}}}'
echo '{"method":"item/agentMessage/delta","params":{"threadId":"fixture","turnId":"t","itemId":"a","delta":"remote reply"}}'
echo '{"method":"item/completed","params":{"threadId":"fixture","turnId":"t","item":{"id":"a","type":"agentMessage","text":"remote reply","phase":"final_answer"}}}'
echo '{"method":"turn/completed","params":{"threadId":"fixture","turn":{"id":"t","status":"completed","items":[]}}}'
cat >/dev/null
`

func TestRemoteRunnerProcess(t *testing.T) {
	for _, name := range []string{"claude", "codex"} {
		t.Run(name, func(t *testing.T) {
			must := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			// Keep Unix socket paths within Darwin's shorter sockaddr_un limit.
			base, err := os.MkdirTemp("/tmp", "terrace-")
			must(err)
			defer os.RemoveAll(base)
			base, err = filepath.EvalSymlinks(base)
			must(err)
			home := filepath.Join(base, "home")
			must(os.Mkdir(home, 0700))
			repo := filepath.Join(base, "project")
			shadow := filepath.Join(base, "worker")
			must(os.Mkdir(repo, 0700))
			runGit := func(dir string, args ...string) string {
				t.Helper()
				cmd := exec.Command("git", args...)
				cmd.Dir = dir
				cmd.Env = []string{"HOME=" + base, "PATH=" + os.Getenv("PATH"), "GIT_CONFIG_NOSYSTEM=1"}
				out, err := cmd.Output()
				must(err)
				return strings.TrimSpace(string(out))
			}
			runGit(repo, "init", "-b", "main")
			runGit(repo, "-c", "user.name=Fixture", "-c", "user.email=test@example.invalid", "commit", "--allow-empty", "-m", "base")
			original := runGit(repo, "rev-parse", "HEAD")
			runGit(repo, "worktree", "add", "-b", "worker", shadow)
			store, err := db.Open(filepath.Join(base, "state.db"), "")
			must(err)
			defer store.Close()
			project, coord, err := store.CreateProject(model.Project{Name: "fixture", WorkspacePath: repo, WorkerFallback: model.FallbackPolicy{Enabled: true}})
			must(err)
			worker, err := store.CreateThread(model.Thread{ProjectID: project.ID, ParentThreadID: &coord.ID, Role: "worker", WorkspaceMode: "worktree", Workdir: shadow, CheckoutPath: shadow, Driver: name, BranchName: "worker", BaseBranch: "main"})
			must(err)
			l, err := net.Listen("tcp", "127.0.0.1:0")
			must(err)
			master, err := remote.New(store, base, l.Addr().String(), "fixture-build")
			must(err)
			defer master.Close()
			go master.ServeOn(l)
			code, _, err := master.Pairing("synthetic")
			must(err)
			bin, err := os.Executable()
			must(err)
			fake := filepath.Join(home, name)
			must(os.WriteFile(fake, []byte(`#!/bin/sh
set -eu
data="$(dirname "$0")/.terrace-runner"
case "$0" in
  */codex)
    test "$CODEX_HOME" = "$data/codex"
    test "$HOME" = "$CODEX_HOME"
    if [ "$*" = "login status" ]; then test "$PWD" = "$CODEX_HOME"; exit 0; fi
    case " $* " in *" --strict-config "*"features.hooks=false "*) ;; *) exit 43;; esac ;;
  */claude)
    test "$HOME" = "$(dirname "$0")"
    case " $* " in *" --restricted --strict-mcp-config "*) ;; *) exit 44;; esac ;;
esac
case "$PWD" in "$data"/worktrees/*) ;; *) exit 42;; esac
echo synthetic > result.txt
git add result.txt
git -c user.name=Fixture -c user.email=test@example.invalid commit -qm result
`+map[string]string{"codex": fakeCodex, "claude": fakeClaude}[name]), 0700))
			child := func(args ...string) *exec.Cmd {
				cmd := exec.Command(bin, append([]string{"runner"}, args...)...)
				cmd.Dir = home
				cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "TERRACE_TEST_RUNNER_CHILD=1", strings.ToUpper(name) + "_BIN=" + fake}
				return cmd
			}
			pair := child("--pair")
			pair.Stdin = strings.NewReader(code)
			must(pair.Run())
			probe, err := child("--check", "--data-dir", filepath.Join(home, ".terrace-runner")).Output()
			must(err)
			if !strings.Contains(string(probe), "Connected to ") || !strings.Contains(string(probe), name) {
				t.Fatal("check did not report the connection and available CLI")
			}
			key, err := os.Stat(filepath.Join(home, ".terrace-runner", "identity.pem"))
			must(err)
			if key.Mode().Perm() != 0600 {
				t.Fatal("insecure key")
			}
			if _, err := remote.Pair(t.Context(), t.TempDir(), code, "fixture-build"); err == nil {
				t.Fatal("pairing replay accepted")
			}
			names, err := store.Runners()
			must(err)
			var id string
			for k := range names {
				id = k
			}
			if id == "" {
				t.Fatal("not paired")
			}
			mgr, err := runner.New(base, bin, "fixture", time.Minute)
			must(err)
			bus := orchestrator.NewEventBus()
			orch := orchestrator.New(orchestrator.Options{Store: store, Worktrees: &worktree.Manager{}, TurnRunner: mgr, Bus: bus, Remote: master, DataDirs: orchestrator.DataDirs{HubSockPath: filepath.Join(base, "master.sock"), NotesDir: filepath.Join(base, "notes")}})
			must(orch.StartHubServer())
			defer orch.StopHubServer(context.Background())
			t.Setenv("TERRACE_SVP_THREAD", coord.ID)
			if orch.PlaceRunner(t.Context(), coord.ID, id, "", false) == nil {
				t.Fatal("coordinator placed remotely")
			}
			must(orch.PlaceRunner(t.Context(), worker.ID, id, "", false))
			disabled := orchestrator.New(orchestrator.Options{Store: store, Bus: bus, TurnRunner: mgr})
			if _, err := disabled.SubmitUserMessage(t.Context(), worker.ID, "stay remote", "Fixture", nil, "", "", "auto"); err == nil || !strings.Contains(err.Error(), "assigned runner disabled") {
				t.Fatalf("disabled listener did not fail closed: %v", err)
			}
			// With the listener off, the only placement change is back to Local.
			offline := orchestrator.New(orchestrator.Options{Store: store, Bus: bus, TurnRunner: mgr, Worktrees: &worktree.Manager{}})
			if offline.PlaceRunner(t.Context(), worker.ID, id, id, false) == nil {
				t.Fatal("disabled listener accepted a remote placement")
			}
			must(offline.PlaceRunner(t.Context(), worker.ID, "", id, false))
			if placed, _, err := store.RunnerPlacement(worker.ID); err != nil || placed != "" {
				t.Fatalf("worker still assigned after moving to Local: %q %v", placed, err)
			}
			must(orch.PlaceRunner(t.Context(), worker.ID, id, "", false))
			events, unsubscribe := bus.Subscribe()
			defer unsubscribe()
			_, err = orch.SubmitUserMessage(t.Context(), worker.ID, "commit a synthetic change", "Fixture", nil, "", "", "auto")
			must(err)
			daemon := child()
			must(daemon.Start())
			defer func() { _ = daemon.Process.Kill(); _ = daemon.Wait() }()
			timeout := time.After(18 * time.Second)
			delta := false
			for {
				select {
				case ev := <-events:
					if ev.Type == "message.delta" || ev.Type == "message.replace" {
						delta = true
					}
					if ev.Type != "message.done" {
						continue
					}
					msg := ev.Data["message"].(model.Message)
					saved, err := store.GetThreadMessage(worker.ID, msg.ID)
					must(err)
					if !delta || saved == nil || !strings.Contains(saved.Content, "remote reply") || saved.Status == "error" {
						t.Fatalf("remote reply missing or failed: delta=%t status=%s", delta, msg.Status)
					}
					head := runGit(shadow, "rev-parse", "HEAD")
					refs := runGit(repo, "for-each-ref", "--format=%(objectname)", "refs/terrace/runners/"+id+"/"+worker.ID+"/")
					if head == original || refs != head || runGit(repo, "rev-parse", "main") != original {
						t.Fatal("unexpected shadow, base or runner ref")
					}
					if _, err := os.Stat(filepath.Join(shadow, "result.txt")); err != nil {
						t.Fatal(err)
					}
					return
				case <-timeout:
					t.Fatal("remote turn stalled")
				}
			}
		})
	}
}

// `terrace runner --help` is the first thing a new runner host tries.
func TestRunnerHelpSucceeds(t *testing.T) {
	bin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"runner", "--help"}, {"runner", "login", "codex", "--help"}, {"runner", "status", "codex", "-h"}} {
		cmd := exec.Command(bin, args...)
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir(), "TERRACE_TEST_RUNNER_CHILD=1"}
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("runner --help failed: %v\n%s", err, out)
		}
		for _, want := range []string{"--pair", "--check", "--data-dir", "login codex", "status codex", "no inbound port or SSH"} {
			if !strings.Contains(string(out), want) {
				t.Fatalf("help lacks %q:\n%s", want, out)
			}
		}
	}
}
