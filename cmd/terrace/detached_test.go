package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/lyu-xg/terrace/internal/db"
	"github.com/lyu-xg/terrace/internal/identity"
	"github.com/lyu-xg/terrace/internal/model"
	"github.com/lyu-xg/terrace/internal/runner"
	"golang.org/x/sys/unix"
)

// These fixtures implement only the print interface. Reject the ACP probe
// before emitting stream events or waiting for the test to release the turn.
const streamCLI = `#!/bin/sh
if [ "$1" = acp ]; then echo 'unknown command "acp"' >&2; exit 1; fi
if [ "$1" = models ]; then
  printf 'fixture-model  Fixture model\n'
  exit 0
fi
printf '%s\n' "$$" > agent.pid
if [ -f group ]; then
  trap '' TERM HUP
  sleep 30 &
  child=$!
  if [ -f stopped-child ]; then kill -STOP "$child"; fi
  printf '%s\n' "$child" > child.pid
fi
printf '%s\n' '{"event":"init","conversation_id":"fixture-session"}'
printf '%s\n' '{"event":"step_update","step_update":{"step_type":"agent_response","text_delta":"Before. "}}'
printf '%s\n' '{"event":"step_update","step_update":{"step_type":"tool","step_index":1,"tool_name":"fixture","state":"ACTIVE"}}'
for unused in $(seq 1 900); do
  test -f release && break
  sleep 0.05
done
printf '%s\n' '{"event":"step_update","step_update":{"step_type":"tool","step_index":1,"tool_name":"fixture","state":"DONE"}}'
printf '%s\n' '{"event":"step_update","step_update":{"step_type":"agent_response","text_delta":"After."}}'
printf '%s\n' '{"event":"result","usage":{"input_tokens":17,"output_tokens":4}}'
`

const steerCLI = `#!/bin/sh
if [ "$1" = --list-models ]; then
  printf 'fixture  model  16k  4k  no  no\n'
  exit 0
fi
IFS= read -r state
IFS= read -r prompt
printf '%s\n' '{"type":"response","id":"state","command":"get_state","success":true,"data":{"sessionId":"6844ec78-f427-4638-a339-f28e72455509"}}'
printf '%s\n' '{"type":"response","id":"prompt","command":"prompt","success":true,"data":{"disposition":"started"}}'
printf '%s\n' '{"type":"message_start","message":{"role":"assistant"}}'
printf '%s\n' '{"type":"message_update","assistantMessageEvent":{"type":"text_delta","delta":"Working."}}'
IFS= read -r steer
printf '%s\n' "$steer" > steer.json
for unused in $(seq 1 900); do
  test -f release && break
  sleep 0.05
done
printf '%s\n' '{"type":"response","id":"steer-1","command":"prompt","success":true,"data":{"disposition":"queued"}}'
printf '%s\n' '{"type":"message_end","message":{"role":"assistant","content":[{"type":"text","text":"Working."}],"stopReason":"stop"}}'
printf '%s\n' '{"type":"message_start","message":{"role":"assistant"}}'
printf '%s\n' '{"type":"message_end","message":{"role":"assistant","content":[{"type":"text","text":"Steered."}],"stopReason":"stop","usage":{"input":17,"output":4}}}'
printf '%s\n' '{"type":"agent_settled","aborted":false}'
if IFS= read -r extra; then exit 2; fi
`

const stdinCLI = `#!/bin/sh
IFS= read -r init_req
printf '%s\n' '{"id":1,"result":{"userAgent":"codex-fixture"}}'
IFS= read -r init_notif
IFS= read -r thread_req
printf '%s\n' '{"id":2,"result":{"thread":{"id":"codex-detached"}}}'
IFS= read -r turn_req
printf '%s' "$turn_req" > prompt
printf '%s\n' '{"id":3,"result":{"turn":{"id":"turn-detached","status":"inProgress","items":[]}}}'
printf '%s\n' '{"method":"item/completed","params":{"threadId":"codex-detached","turnId":"turn-detached","item":{"id":"m1","type":"agentMessage","phase":"final_answer","text":"Prompt read."}}}'
for unused in $(seq 1 900); do
  test -f release && break
  sleep 0.05
done
printf '%s\n' '{"method":"thread/tokenUsage/updated","params":{"threadId":"codex-detached","turnId":"turn-detached","tokenUsage":{"total":{"inputTokens":17,"outputTokens":4}}}}'
printf '%s\n' '{"method":"turn/completed","params":{"threadId":"codex-detached","turn":{"id":"turn-detached","status":"completed","items":[]}}}'
if IFS= read -r extra; then exit 2; fi
`

// Append after the RPC fixture has read stdin EOF. Both processes require the
// detached guardians to escalate from SIGTERM to SIGKILL.
const lingerAfterEOF = `
trap '' TERM
sleep 60 &
child=$!
printf '%d\n' "$$" > agent.pid
printf '%d\n' "$child" > child.pid
wait "$child"
`

const planCLI = `#!/bin/sh
cd "$(dirname "$0")" || exit 1
IFS= read -r init_req
printf '%s\n' '{"id":1,"result":{"userAgent":"codex-fixture"}}'
IFS= read -r init_notif
IFS= read -r thread_req
printf '%s\n' '{"id":2,"result":{"thread":{"id":"codex-plan"}}}'
IFS= read -r turn_req
printf '%s\n' '{"id":3,"result":{"turn":{"id":"turn-plan","status":"inProgress","items":[]}}}'
printf '%s\n' '{"method":"turn/plan/updated","params":{"threadId":"codex-plan","turnId":"turn-plan","plan":[{"step":"Before restart","status":"inProgress"},{"step":"After restart","status":"pending"}]}}'
wait_for() {
  for unused in $(seq 1 900); do
    test -f "$1" && return
    sleep 0.05
  done
  exit 1
}
wait_for advance-plan
printf '%s\n' '{"method":"turn/plan/updated","params":{"threadId":"codex-plan","turnId":"turn-plan","plan":[{"step":"Before restart","status":"completed"},{"step":"After restart","status":"inProgress"}]}}'
touch offline-plan-published
wait_for release
printf '%s\n' '{"method":"item/completed","params":{"threadId":"codex-plan","turnId":"turn-plan","item":{"id":"m1","type":"agentMessage","phase":"final_answer","text":"Plan finished."}}}'
printf '%s\n' '{"method":"turn/plan/updated","params":{"threadId":"codex-plan","turnId":"turn-plan","plan":[{"step":"Native final snapshot","status":"completed"}]}}'
printf '%s\n' '{"method":"turn/completed","params":{"threadId":"codex-plan","turn":{"id":"turn-plan","status":"completed","items":[]}}}'
if IFS= read -r extra; then exit 2; fi
`

func terraceTestBinary(t *testing.T) string {
	t.Helper()
	binary := os.Getenv("TERRACE_GO_TEST_BIN")
	if binary == "" {
		binary = filepath.Join(t.TempDir(), "terrace")
		cmd := exec.Command(filepath.Join(runtime.GOROOT(), "bin", "go"), "build", "-race", "-buildvcs=false", "-o", binary, ".")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("build test binary: %v\n%s", err, out)
		}
	}
	return binary
}

func TestDetachedServerRestart(t *testing.T) {
	binary := terraceTestBinary(t)
	for _, tc := range []struct {
		name          string
		finishOffline bool
		signal        syscall.Signal
	}{
		{"graceful restart", false, syscall.SIGTERM},
		{"finishes while offline", true, syscall.SIGTERM},
		{"server killed", false, syscall.SIGKILL},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newDetachedFixture(t, binary)
			f.start()
			path := f.submit("agy")
			before := f.streamingAgy(path)
			record := f.record()
			if record.Sequence != 8 || record.MessageID != before.ID ||
				record.PID < 2 || record.Version == "" || record.StartedAt == "" {
				t.Fatal("supervisor metadata or streaming checkpoint is missing")
			}
			f.stop(tc.signal)
			f.await(func() bool { return f.alive(record) })
			if tc.finishOffline {
				if runtime.GOOS == "linux" {
					f.holdGroupLeaseRecordLock(record)
				}
				f.touch("release")
				f.await(func() bool { return !f.alive(record) })
			}
			f.start()
			if !tc.finishOffline {
				if reattached := f.streamingAgy(path); reattached.ID != before.ID {
					t.Fatalf("reattached message ID = %q, want %q", reattached.ID, before.ID)
				}
				f.checkHub(record.Token)
				f.touch("release")
			}
			detail := f.complete(path, "done")
			msg := detail.Messages[1]
			if len(detail.Messages) != 2 || msg.ID != before.ID || msg.Content != "After." ||
				detail.Thread.UnreadCount != 1 ||
				detail.Thread.TotalInputTokens != 17 || detail.Thread.TotalOutputTokens != 4 ||
				detail.Thread.RemoteSessionID != "fixture-session" {
				t.Fatalf("unexpected completed thread: %+v %+v", detail.Thread, detail.Messages)
			}
			f.checkAgyTrace(msg, "done")
			f.checkSpool(record, []string{
				"agent_group", "agent_group", "session_id", "text_delta", "work_trace", "text_replace", "tool_start",
				"tool_done", "text_delta", "usage", "done",
			})
			if got := len(f.records()); got != 0 {
				t.Fatalf("finished supervisor still registered: %d", got)
			}
			f.stop(syscall.SIGTERM)
			f.start()
			reloaded := f.complete(path, "done")
			if len(reloaded.Messages) != 2 || reloaded.Messages[1].ID != before.ID ||
				reloaded.Messages[1].Content != "After." || reloaded.Thread.UnreadCount != 1 ||
				reloaded.Thread.TotalInputTokens != 17 || reloaded.Thread.TotalOutputTokens != 4 {
				t.Fatalf("settled turn was replayed: %+v", reloaded)
			}
			f.checkAgyTrace(reloaded.Messages[1], "done")
		})
	}
	t.Run("resumes queued inputs in order", func(t *testing.T) {
		f := newDetachedFixture(t, binary)
		f.start()
		path := f.submit("agy")
		f.streamingAgy(path)
		for _, content := range []string{"First queued input", "Second queued input"} {
			f.api("POST", path+"/messages", map[string]string{"content": content, "mode": "queue"}, nil)
		}
		f.stop(syscall.SIGTERM)
		// Turning off new detached launches still recovers existing turns.
		f.env = append(f.env, "TERRACE_DETACHED_TURNS=0")
		f.start()
		f.streamingAgy(path)
		f.touch("release")
		var detail threadDetail
		f.await(func() bool {
			f.api("GET", path, nil, &detail)
			return len(detail.Messages) == 6 && detail.Messages[5].Status == "done"
		})
		if detail.Messages[2].Content != "First queued input" || detail.Messages[4].Content != "Second queued input" || len(detail.Queue) != 0 {
			t.Fatalf("unexpected queued turn order: %+v", detail)
		}
	})
	t.Run("boot resumes an already committed continuation", func(t *testing.T) {
		f := newDetachedFixture(t, binary)
		f.start()
		path := f.submit("agy")
		f.streamingAgy(path)
		f.touch("release")
		finished := f.complete(path, "done")
		f.stop(syscall.SIGTERM)
		f.withDB(func(store *db.Database) {
			// Recreate the durable state after the finish transaction and
			// before the scheduler has had a chance to claim the next input.
			for _, text := range []string{"First in FIFO", "Promoted while interrupted"} {
				item, err := store.EnqueueQueuedTurn(model.QueuedTurn{
					ProjectID: finished.Thread.ProjectID, ThreadID: finished.Thread.ID,
					SenderRole: "user", AuthorLabel: "You", Content: text,
				})
				f.check(err)
				if text == "Promoted while interrupted" {
					f.check(store.UpdateMessage(finished.Messages[1].ID, model.MessagePatch{
						DetachedFinish: &model.DetachedFinish{ThreadID: finished.Thread.ID, Status: "idle",
							Continuation: &model.DetachedContinuation{Steers: []string{item.ID}, Prefix: "Interrupted fixture. "}},
					}))
				}
			}
		})
		f.start()
		var detail threadDetail
		f.await(func() bool {
			f.api("GET", path, nil, &detail)
			return len(detail.Messages) == 6 && detail.Messages[5].Status == "done"
		})
		if detail.Messages[2].Content != "Promoted while interrupted" || detail.Messages[4].Content != "First in FIFO" || len(detail.Queue) != 0 {
			t.Fatalf("continuation lost its priority: %+v", detail)
		}
	})
	t.Run("approval decision resumes once and survives another restart", func(t *testing.T) {
		f := newDetachedFixture(t, binary)
		f.check(os.WriteFile(filepath.Join(f.root, "no-codex"), []byte(stdinCLI), 0700))
		f.start()
		var created struct {
			Project     model.Project
			Coordinator model.Thread
		}
		f.api("POST", "/api/projects", map[string]string{
			"name": "Approval recovery", "workspace_path": f.workspace, "coordinator_driver": "codex",
		}, &created)
		id := created.Coordinator.ID
		path := "/api/threads/" + id
		f.stop(syscall.SIGTERM)
		const reservedMessageID = "msg_0123456789abcdef0123456789abcdef"
		var approvalID string
		f.withDB(func(store *db.Database) {
			standard := model.ApprovalModeStandard
			_, err := store.UpdateProject(created.Project.ID, model.ProjectPatch{ApprovalMode: &standard})
			f.check(err)
			source, err := store.CreateMessage(model.Message{
				ThreadID: id, Role: "assistant", Content: "May I rebuild the fixture?",
			}, nil)
			f.check(err)
			card, _, err := store.RequestApproval(model.Approval{
				ProjectID: created.Project.ID, ThreadID: id, SourceMessageID: source.ID,
				ApprovalIntent: model.ApprovalIntent{Category: "external_message",
					Action: "Send external message", Target: "team@example.test", Scope: "once", Risk: "low"},
			}, model.PendingCoordinatorUpdate{}, nil, true)
			f.check(err)
			approvalID = card.ID
			// Simulate stopping after the scheduler claimed the decision
			// but before the supervisor could deliver it.
			_, _, changed, err := store.DecideApproval(id, approvalID, "approved", false,
				model.ApprovalActor{Name: "Fixture reviewer", Subject: "fixture:reviewer"})
			f.check(err)
			if !changed {
				t.Fatal("decision did not queue a continuation")
			}
			reply, err := store.GetQueuedRequestReply(id, approvalID)
			f.check(err)
			state, err := json.Marshal(map[string]any{"RequestID": approvalID, "ApprovalReply": true})
			f.check(err)
			_, _, err = store.CreateDetachedMessage(model.Message{
				ID: reservedMessageID, ThreadID: id, Role: "assistant", Status: "streaming",
			}, model.DetachedTurn{
				Token: "fixture-reserved-token", State: string(state),
			}, &model.Message{ThreadID: id, Role: "user", AuthorLabel: reply.AuthorLabel}, []string{reply.ID})
			f.check(err)
		})
		f.start()
		var detail threadDetail
		f.await(func() bool {
			f.api("GET", path, nil, &detail)
			return len(detail.Messages) == 3 && detail.Messages[2].Content == "Prompt read."
		})
		prompt := f.readWorkspace("prompt")
		if !strings.Contains(prompt, "[Authenticated Terrace approval decision]") ||
			!strings.Contains(prompt, approvalID) || !strings.Contains(prompt, "Granted scope: once") {
			t.Fatal("detached prompt did not include the authenticated decision")
		}
		record := f.record()
		if record.MessageID == reservedMessageID {
			t.Fatal("approval recovery reused an unlaunched supervisor reservation")
		}
		f.stop(syscall.SIGKILL)
		f.start()
		f.api("GET", path, nil, &detail)
		if len(detail.Messages) != 3 || len(detail.Queue) != 0 || detail.Messages[2].ID != record.MessageID ||
			detail.Thread.PendingRequest == nil || detail.Thread.PendingRequest.Status != "answering" ||
			detail.Thread.PendingRequest.ID != approvalID {
			t.Fatalf("reattach lost the active approval continuation: %+v", detail)
		}
		f.touch("release")
		f.await(func() bool {
			detail = threadDetail{}
			f.api("GET", path, nil, &detail)
			return len(detail.Messages) == 3 && detail.Messages[2].Status == "done" && detail.Thread.PendingRequest == nil
		})
		f.stop(syscall.SIGTERM)
		f.start()
		f.api("GET", path, nil, &detail)
		if len(detail.Messages) != 3 || detail.Messages[1].Content != "Approval approved." ||
			len(detail.Queue) != 0 || len(f.records()) != 0 {
			t.Fatalf("approval was replayed after completion: %+v", detail)
		}
	})
	t.Run("replays native plans and keeps an active worktree out of landing", func(t *testing.T) {
		f := newDetachedFixture(t, binary)
		f.check(os.WriteFile(filepath.Join(f.root, "no-codex"), []byte(planCLI), 0700))
		f.git(f.workspace, "init", "-q", "-b", "main")
		f.git(f.workspace, "commit", "--allow-empty", "-qm", "Fixture base")
		baseSHA := f.git(f.workspace, "rev-parse", "HEAD")
		f.start()
		var created struct{ Project model.Project }
		f.api("POST", "/api/projects", map[string]string{
			"name": "Worker plan recovery", "workspace_path": f.workspace, "worker_driver": "codex",
		}, &created)
		var spawned struct{ Thread model.Thread }
		f.api("POST", "/api/projects/"+created.Project.ID+"/threads", map[string]any{
			"title": "Plan replay worker", "auto_start": false,
		}, &spawned)
		worker := spawned.Thread
		checkout := worker.GitDir()
		f.git(checkout, "commit", "--allow-empty", "-qm", "Fixture changes")
		head := f.git(checkout, "rev-parse", "HEAD")
		path := "/api/threads/" + worker.ID
		f.api("POST", path+"/messages", map[string]string{"content": "Publish fixture plans"}, nil)
		hasPlan := func(title, status string) bool {
			var detail threadDetail
			f.api("GET", path, nil, &detail)
			if p := detail.Thread.Plan; p != nil {
				for _, step := range p.Steps {
					if step.Title == title && step.Status == status {
						return true
					}
				}
			}
			return false
		}
		checkBusy := func() {
			t.Helper()
			var result struct{ Code string }
			f.apiStatus("POST", path+"/land", map[string]string{
				"mode": "ff", "expected_head": head, "expected_base": baseSHA,
			}, &result, http.StatusConflict)
			if result.Code != "thread_busy" || f.git(f.workspace, "rev-parse", "HEAD") != baseSHA {
				t.Fatalf("active detached checkout was offered for land: %+v", result)
			}
		}
		f.await(func() bool { return hasPlan("Before restart", "in_progress") })
		checkBusy()
		f.stop(syscall.SIGTERM)
		f.withDB(func(store *db.Database) {
			// A handoff can persist a status other than running during an active turn.
			waiting := "waiting_user"
			_, err := store.UpdateThread(worker.ID, model.ThreadPatch{Status: &waiting})
			f.check(err)
		})
		f.check(os.WriteFile(filepath.Join(f.root, "advance-plan"), nil, 0600))
		f.await(func() bool {
			_, err := os.Stat(filepath.Join(f.root, "offline-plan-published"))
			return err == nil
		})
		f.start()
		f.await(func() bool { return hasPlan("After restart", "in_progress") })
		var active threadDetail
		f.api("GET", path, nil, &active)
		if active.Thread.Status != "waiting_user" || !active.Thread.IsRunning {
			t.Fatalf("did not restore active ownership of a waiting worker: %+v", active.Thread)
		}
		checkBusy()
		record := f.record()
		result := f.callHub(record.Token, "update_plan", map[string]any{"steps": []map[string]string{{
			"id": "explicit", "title": "Explicit plan", "status": "in_progress",
		}}})
		if result["ok"] != true {
			t.Fatalf("restored worker token could not publish its plan: %v", result)
		}
		f.stop(syscall.SIGTERM)
		f.start()
		f.check(os.WriteFile(filepath.Join(f.root, "release"), nil, 0600))
		f.complete(path, "done")
		if !hasPlan("Explicit plan", "in_progress") {
			t.Fatal("a replayed native plan replaced the worker's explicit plan")
		}
	})
	t.Run("large Codex prompt via stdin survives", func(t *testing.T) {
		f := newDetachedFixture(t, binary)
		f.check(os.WriteFile(filepath.Join(f.root, "no-codex"), []byte(stdinCLI+lingerAfterEOF), 0700))
		f.start()
		var created struct{ Coordinator model.Thread }
		f.api("POST", "/api/projects", map[string]string{
			"name": "Stdin fixture", "workspace_path": f.workspace, "coordinator_driver": "codex",
		}, &created)
		path := "/api/threads/" + created.Coordinator.ID
		prompt := strings.Repeat("prompt text ", 10_000) + "fixture end"
		f.api("POST", path+"/messages", map[string]string{"content": prompt}, nil)
		f.streaming(path, "Prompt read.", 0)
		var turnStart struct {
			Params struct {
				Input []struct {
					Text string `json:"text"`
				} `json:"input"`
			} `json:"params"`
		}
		f.check(json.Unmarshal([]byte(f.readWorkspace("prompt")), &turnStart))
		if len(turnStart.Params.Input) == 0 || !strings.HasSuffix(turnStart.Params.Input[0].Text, prompt) {
			t.Fatalf("agent received %+v without the full stdin prompt", turnStart.Params.Input)
		}
		f.stop(syscall.SIGTERM)
		f.start()
		f.streaming(path, "Prompt read.", 0)
		f.touch("release")
		detail := f.complete(path, "done")
		if got := detail.Messages[1].Content; got != "Prompt read." {
			t.Fatalf("final Codex report = %q", got)
		}
		f.checkLingeringTurn(detail)
	})
	t.Run("stop process group after reattach", func(t *testing.T) {
		f := newDetachedFixture(t, binary)
		f.touch("group")
		f.start()
		path := f.submit("agy")
		f.streamingAgy(path)
		record := f.record()
		group := f.group(record)
		parent, child := f.pid("agent.pid"), f.pid("child.pid")
		if pgid, err := syscall.Getpgid(child); err != nil || pgid != group.PGID {
			t.Fatalf("fixture descendant is outside agent group: %v", err)
		}
		if !runningProcess(parent) || !runningProcess(child) {
			t.Fatal("process group fixture exited early")
		}
		f.stop(syscall.SIGTERM)
		f.start()
		f.streamingAgy(path)
		f.suspendGroupGuardian(record, group)
		f.api("POST", path+"/cancel", nil, nil)
		f.complete(path, "interrupted")
		f.await(func() bool { return !runningProcess(parent) && !runningProcess(child) })
	})
	for _, crash := range []bool{false, true} {
		t.Run(fmt.Sprintf("guardian alone exits, supervisor later crashes=%v", crash), func(t *testing.T) {
			requirePinnedProcessSignals(t)
			f := newDetachedFixture(t, binary)
			f.touch("group")
			f.start()
			path := f.submit("agy")
			f.streamingAgy(path)
			record := f.record()
			group := f.group(record)
			parent, child := f.pid("agent.pid"), f.pid("child.pid")
			f.t.Cleanup(func() { f.killFixtureDescendant(child) })
			f.killGroupGuardian(record, group)
			f.await(func() bool { return !runningProcess(group.PGID) })
			f.stop(syscall.SIGTERM)
			f.start()
			f.streamingAgy(path)
			if !runningProcess(parent) || !runningProcess(child) || !f.alive(record) {
				t.Fatal("losing the guardian interrupted the live turn")
			}
			if crash {
				f.killSupervisor(record)
				f.complete(path, "error")
			} else {
				f.touch("release")
				f.complete(path, "done")
			}
			if runningProcess(parent) || runningProcess(child) {
				t.Fatal("turn became terminal while its agent process group was still running")
			}
		})
	}
	t.Run("native steer after reattach and ack while offline", func(t *testing.T) {
		f := newDetachedFixture(t, binary)
		f.check(os.WriteFile(filepath.Join(f.root, "pi"), []byte(steerCLI+lingerAfterEOF), 0700))
		f.start()
		path := f.submit("pi")
		before := f.streaming(path, "Working.", 0)
		record := f.record()
		f.stop(syscall.SIGTERM)
		f.start()
		f.streaming(path, "Working.", 0)
		f.api("POST", path+"/messages", map[string]string{"content": "Adjust direction", "mode": "steer"}, nil)
		f.await(func() bool { return strings.Contains(f.readWorkspace("steer.json"), "Adjust direction") })
		f.stop(syscall.SIGKILL)
		f.touch("release")
		f.await(func() bool { return !f.alive(record) })
		f.start()
		detail := f.complete(path, "done")
		f.checkLingeringTurn(detail)
		// The output before the steer keeps its place, and the live row
		// continues after the steer with only the reply to it.
		if len(detail.Messages) != 4 || detail.Messages[1].Content != "Working." ||
			detail.Messages[2].Role != "user" || detail.Messages[2].Content != "Adjust direction" ||
			detail.Messages[3].ID != before.ID || detail.Messages[3].Content != "Steered." ||
			len(detail.Queue) != 0 || detail.Thread.UnreadCount != 0 {
			t.Fatalf("native steer was not delivered once to the existing turn: %+v", detail)
		}
	})
	for _, offline := range []bool{false, true} {
		t.Run(fmt.Sprintf("supervisor SIGKILL with server offline=%v", offline), func(t *testing.T) {
			requirePinnedProcessSignals(t)
			f := newDetachedFixture(t, binary)
			f.touch("group")
			if offline {
				f.touch("stopped-child")
			}
			f.start()
			path := f.submit("agy")
			f.streamingAgy(path)
			record := f.record()
			group := f.group(record)
			parent, child := f.pid("agent.pid"), f.pid("child.pid")
			for _, pid := range []int{parent, child} {
				pgid, err := syscall.Getpgid(pid)
				if err != nil || pgid != group.PGID || !runningProcess(pid) {
					t.Fatalf("fixture %d is outside the live guardian group: pgid=%d, err=%v", pid, pgid, err)
				}
			}
			if offline {
				f.await(func() bool { return strings.HasPrefix(processStatus(child), "T") })
				f.stop(syscall.SIGTERM)
			}
			if !f.alive(record) {
				t.Fatal("supervisor already exited")
			}
			f.killSupervisor(record)
			if offline {
				// Store an unrelated live PID to prove recovery uses the
				// lease and guardian identity from the launched turn.
				f.withDB(func(store *db.Database) { f.check(store.SetDetachedPID(record.MessageID, os.Getpid())) })
				f.start()
			}
			detail := f.complete(path, "error")
			if !strings.Contains(detail.Messages[1].Content, "disappeared without a complete exit record") {
				t.Fatalf("unexpected recovery message: %+v", detail.Messages[1])
			}
			active, err := f.turnFiles(record).AgentGroupAlive(group)
			f.check(err)
			if active {
				t.Fatal("turn became terminal before its guardian released the lease")
			}
			f.await(func() bool { return !runningProcess(parent) && !runningProcess(child) })
			if _, err := os.Stat(filepath.Join(f.workspace, "release")); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("fixture was released instead of being stopped by the guardian")
			}
		})
	}
	t.Run("fallback cancels in-process turn", func(t *testing.T) {
		f := newDetachedFixture(t, binary)
		f.env = append(f.env, "TERRACE_DETACHED_TURNS=0")
		f.start()
		path := f.submit("agy")
		f.streamingAgy(path)
		if n := len(f.records()); n != 0 {
			t.Fatalf("fallback allocated %d detached records", n)
		}
		pid := f.pid("agent.pid")
		f.stop(syscall.SIGTERM)
		f.await(func() bool { return !runningProcess(pid) })
		f.start()
		f.complete(path, "interrupted")
	})
	for _, detached := range []bool{false, true} {
		t.Run(fmt.Sprintf("agy known-model retry detached=%v", detached), func(t *testing.T) {
			f := newDetachedFixture(t, binary)
			if !detached {
				f.env = append(f.env, "TERRACE_DETACHED_TURNS=0")
			}
			f.check(os.WriteFile(filepath.Join(f.root, "agy"), []byte(`#!/bin/sh
set -eu
if [ "$1" = acp ]; then echo 'unknown command "acp"' >&2; exit 1; fi
if [ "$1" = models ]; then
  printf '%s\n' 'fixture-model-high  Fixture model (High)' 'fixture-model-low  Fixture model (Low)'
  exit 0
fi
case " $* " in *' --model fixture-model-low '*) ;; *) exit 2 ;; esac
if [ ! -e first.pid ]; then
  printf '%s\n' "$$" > first.pid
  printf '%s\n' '{"event":"init","conversation_id":"discarded-session"}'
  printf '%s\n' '{"event":"result","result":{"status":"ERROR","usage":{"context_tokens":342977},"error":"invalid model selection: fixture-model-low is not recognized as a known model"}}'
  exit 1
fi
printf '%s\n' "$$" > second.pid
printf '%s\n' '{"event":"step_update","step_update":{"step_type":"agent_response","text_delta":"Recovered."}}'
for unused in $(seq 1 400); do
  test -f release && break
  sleep 0.05
done
printf '%s\n' '{"event":"result"}'
`), 0700))
			f.start()
			var created struct{ Coordinator model.Thread }
			f.api("POST", "/api/projects", map[string]string{
				"name": "Agy retry fixture", "workspace_path": f.workspace, "coordinator_driver": "agy",
				"coordinator_model": "fixture-model-high", "coordinator_effort": "low",
			}, &created)
			path := "/api/threads/" + created.Coordinator.ID
			f.api("POST", path+"/messages", map[string]string{"content": "Begin fixture turn"}, nil)
			f.streaming(path, "Recovered.", 0)
			if runningProcess(f.pid("first.pid")) || !runningProcess(f.pid("second.pid")) {
				t.Fatal("expected the first attempt to be reaped while the second was active")
			}
			var record model.DetachedTurn
			if detached {
				record = f.record()
				file, err := os.Open(record.SpoolPath)
				f.check(err)
				defer file.Close()
				decoder := json.NewDecoder(file)
				var start, probe, first runner.Record
				f.check(decoder.Decode(&start))
				f.check(decoder.Decode(&probe))
				f.check(decoder.Decode(&first))
				if first.Event == nil || first.Event.Type != "agent_group" {
					t.Fatalf("missing first process group: %+v", first)
				}
				firstGroup := model.DetachedAgentGroup{
					PGID: int(first.Event.Data["pgid"].(float64)), Identity: first.Event.Data["identity"].(string),
				}
				firstLease, err := os.OpenFile(filepath.Join(record.ControlPath,
					fmt.Sprintf("agent-%d-%s.lease", firstGroup.PGID, firstGroup.Identity)), os.O_RDWR, 0)
				f.check(err)
				defer firstLease.Close()
				f.check(unix.Flock(int(firstLease.Fd()), unix.LOCK_EX|unix.LOCK_NB))
				secondGroup := f.group(record)
				pgid, err := syscall.Getpgid(f.pid("second.pid"))
				f.check(err)
				if firstGroup.Identity == secondGroup.Identity || secondGroup.PGID != pgid {
					t.Fatal("detached checkpoint did not advance from the cleaned group to the active group")
				}
			}
			f.touch("release")
			detail := f.complete(path, "done")
			if detail.Messages[1].Content != "Recovered." || detail.Thread.RemoteSessionID == "discarded-session" {
				t.Fatalf("unexpected final reply or session: %+v", detail.Messages[1])
			}
			if detached {
				// Each print attempt follows an ACP probe in its own group.
				f.checkSpool(record, []string{"agent_group", "agent_group", "agent_group", "agent_group", "text_delta", "done"})
			}
		})
	}
	t.Run("offline timeout stops supervisor", func(t *testing.T) {
		f := newDetachedFixture(t, binary)
		f.env = append(f.env, "TERRACE_DETACHED_MAX_OFFLINE=2s")
		f.start()
		path := f.submit("agy")
		f.streamingAgy(path)
		record := f.record()
		f.stop(syscall.SIGTERM)
		f.await(func() bool { return !f.alive(record) })
		f.start()
		detail := f.complete(path, "error")
		if !strings.Contains(detail.Messages[1].Content, "Terrace offline timeout") {
			t.Fatalf("unexpected timeout message: %+v", detail.Messages[1])
		}
	})
}

type detachedFixture struct {
	t                                  *testing.T
	bin, root, data, workspace, socket string
	env                                []string
	client                             *http.Client
	cmd                                *exec.Cmd
	wait                               chan error
}

type threadDetail struct {
	Thread   model.Thread
	Messages []model.Message
	Queue    []model.PublicQueuedTurn
}

func newDetachedFixture(t *testing.T, binary string) *detachedFixture {
	t.Helper()
	root, err := os.MkdirTemp("/tmp", "terrace-restart-")
	if err != nil {
		t.Fatal(err)
	}
	f := &detachedFixture{t: t, bin: binary, root: root, data: filepath.Join(root, "data"),
		workspace: filepath.Join(root, "workspace"), socket: filepath.Join(root, "api.sock")}
	f.check(os.Mkdir(f.workspace, 0700))
	f.check(os.WriteFile(filepath.Join(root, "agy"), []byte(streamCLI), 0700))
	f.check(os.WriteFile(filepath.Join(root, "pi"), []byte(steerCLI), 0700))
	f.env = []string{"HOME=" + root, "PATH=" + os.Getenv("PATH"), "AGY_BIN=" + filepath.Join(root, "agy"),
		"PI_BIN=" + filepath.Join(root, "pi"), "CODEX_BIN=" + filepath.Join(root, "no-codex"),
		"CLAUDE_BIN=" + filepath.Join(root, "no-claude"), "GORACE=atexit_sleep_ms=0", "GOMAXPROCS=2", "TERRACE_DETACHED_TURNS=1"}
	f.client = &http.Client{Timeout: 2 * time.Second, Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", f.socket)
		},
	}}
	t.Cleanup(func() {
		defer os.RemoveAll(root)
		if f.cmd != nil {
			f.stop(syscall.SIGTERM)
		}
		if entries, err := os.ReadDir(filepath.Join(f.data, "turns")); err == nil {
			for _, entry := range entries {
				_ = os.WriteFile(filepath.Join(f.data, "turns", entry.Name(), "stop"), nil, 0600)
			}
		}
		// Wake fake CLIs that were still gating output if an assertion failed.
		_ = os.WriteFile(filepath.Join(f.workspace, "release"), nil, 0600)
		f.client.CloseIdleConnections()
	})
	return f
}

func (f *detachedFixture) check(err error) {
	f.t.Helper()
	if err != nil {
		f.t.Fatal(err)
	}
}

func (f *detachedFixture) start(extraArgs ...string) {
	f.t.Helper()
	f.cmd = exec.Command(f.bin, append([]string{"serve", "--data-dir", f.data, "--uds", f.socket}, extraArgs...)...)
	f.cmd.Dir, f.cmd.Env = f.root, f.env
	log, err := os.OpenFile(filepath.Join(f.root, "server.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	f.check(err)
	f.cmd.Stdout, f.cmd.Stderr = log, log
	f.check(f.cmd.Start())
	f.check(log.Close())
	cmd := f.cmd
	done := make(chan error, 1)
	f.wait = done
	go func() { done <- cmd.Wait() }()
	f.await(func() bool {
		res, err := f.client.Get("http://localhost/healthz")
		if err != nil {
			return false
		}
		res.Body.Close()
		return res.StatusCode == 200
	})
}

func (f *detachedFixture) stop(signal syscall.Signal) {
	f.t.Helper()
	cmd, done := f.cmd, f.wait
	f.cmd = nil
	if err := cmd.Process.Signal(signal); !errors.Is(err, os.ErrProcessDone) {
		f.check(err)
	}
	select {
	case err := <-done:
		if signal == syscall.SIGTERM && err != nil {
			log, _ := os.ReadFile(filepath.Join(f.root, "server.log"))
			f.t.Fatalf("fixture shutdown: %v\n%s", err, log)
		}
	case <-time.After(20 * time.Second):
		_ = cmd.Process.Kill()
		<-done
		f.t.Fatal("server did not exit after shutdown")
	}
	f.client.CloseIdleConnections()
}

func (f *detachedFixture) api(method, path string, input, output any) {
	f.t.Helper()
	f.apiStatus(method, path, input, output, 0)
}

func (f *detachedFixture) apiStatus(method, path string, input, output any, status int) {
	f.t.Helper()
	body, err := json.Marshal(input)
	f.check(err)
	req, err := http.NewRequest(method, "http://localhost"+path, bytes.NewReader(body))
	f.check(err)
	req.Header.Set("Content-Type", "application/json")
	if strings.HasSuffix(path, "/land") {
		req.Header.Set("Origin", "http://localhost")
		req.Header.Set("Sec-Fetch-Site", "same-origin")
	}
	res, err := f.client.Do(req)
	f.check(err)
	defer res.Body.Close()
	data, err := io.ReadAll(res.Body)
	f.check(err)
	if status == 0 && res.StatusCode/100 != 2 || status != 0 && res.StatusCode != status {
		f.t.Fatalf("%s %s: %s, want %d: %s", method, path, res.Status, status, data)
	}
	if output != nil {
		f.check(json.Unmarshal(data, output))
	}
}

func (f *detachedFixture) await(condition func() bool) {
	f.t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for !condition() {
		if time.Now().After(deadline) {
			log, _ := os.ReadFile(filepath.Join(f.root, "server.log"))
			f.t.Fatalf("fixture did not reach expected state\n%s", log)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func (f *detachedFixture) submit(driver string) string {
	var created struct{ Coordinator model.Thread }
	f.api("POST", "/api/projects", map[string]string{
		"name": "Restart fixture", "workspace_path": f.workspace, "coordinator_driver": driver,
	}, &created)
	path := "/api/threads/" + created.Coordinator.ID
	f.api("POST", path+"/messages", map[string]string{"content": "Begin fixture turn"}, nil)
	return path
}

func (f *detachedFixture) streaming(path, text string, tools int) model.Message {
	f.t.Helper()
	var detail threadDetail
	f.await(func() bool {
		f.api("GET", path+"?include_tool_calls=1", nil, &detail)
		return len(detail.Messages) >= 2 && detail.Messages[1].Status == "streaming" &&
			detail.Messages[1].Content == text && len(detail.Messages[1].ToolCalls) == tools
	})
	return detail.Messages[1]
}

func (f *detachedFixture) streamingAgy(path string) model.Message {
	f.t.Helper()
	message := f.streaming(path, "", 1)
	f.checkAgyTrace(message, "running")
	return message
}

func (f *detachedFixture) checkAgyTrace(message model.Message, status string) {
	f.t.Helper()
	want := []model.WorkTraceItem{
		{ID: "agy_commentary_1", Kind: "commentary", Text: "Before."},
		{Kind: "tool", ToolID: "step_1", ToolName: "fixture"},
	}
	if !slices.Equal(message.WorkTrace, want) {
		f.t.Fatalf("work trace = %+v, want %+v", message.WorkTrace, want)
	}
	if len(message.ToolCalls) != 1 || message.ToolCalls[0].ID != "step_1" ||
		message.ToolCalls[0].Name != "fixture" || message.ToolCalls[0].Status != status {
		f.t.Fatalf("tool calls = %+v, want fixture in status %q", message.ToolCalls, status)
	}
}

func (f *detachedFixture) complete(path, status string) threadDetail {
	f.t.Helper()
	var detail threadDetail
	f.await(func() bool {
		f.api("GET", path+"?include_tool_calls=1", nil, &detail)
		return len(detail.Messages) >= 2 && detail.Messages[1].Status == status && detail.Thread.Status != "running" && !detail.Thread.IsRunning
	})
	return detail
}

func (f *detachedFixture) checkLingeringTurn(detail threadDetail) {
	f.t.Helper()
	if detail.Thread.TotalInputTokens != 17 || detail.Thread.TotalOutputTokens != 4 {
		f.t.Fatalf("turn usage after shutdown = %d input, %d output", detail.Thread.TotalInputTokens, detail.Thread.TotalOutputTokens)
	}
	parent, child := f.pid("agent.pid"), f.pid("child.pid")
	f.await(func() bool { return !runningProcess(parent) && !runningProcess(child) })
}

func (f *detachedFixture) withDB(use func(*db.Database)) {
	store, err := db.Open(filepath.Join(f.data, "projects.db"), "")
	f.check(err)
	defer store.Close()
	use(store)
}

func (f *detachedFixture) records() []model.DetachedTurn {
	var records []model.DetachedTurn
	f.withDB(func(store *db.Database) {
		var err error
		records, err = store.ListDetachedTurns()
		f.check(err)
	})
	return records
}

func (f *detachedFixture) record() model.DetachedTurn {
	f.t.Helper()
	records := f.records()
	if len(records) != 1 {
		f.t.Fatalf("expected one detached record, got %d", len(records))
	}
	return records[0]
}

func (f *detachedFixture) turnFiles(record model.DetachedTurn) runner.Turn {
	f.t.Helper()
	r, err := runner.New(f.data, f.bin, "test", time.Hour)
	f.check(err)
	turn, err := r.Turn(record.MessageID)
	f.check(err)
	return turn
}

func (f *detachedFixture) alive(record model.DetachedTurn) bool {
	alive, err := f.turnFiles(record).Alive()
	f.check(err)
	return alive
}

func (f *detachedFixture) group(record model.DetachedTurn) model.DetachedAgentGroup {
	f.t.Helper()
	var state struct{ AgentGroup model.DetachedAgentGroup }
	f.check(json.Unmarshal([]byte(record.State), &state))
	if !state.AgentGroup.Valid() {
		f.t.Fatal("agent group identity missing from detached turn checkpoint")
	}
	return state.AgentGroup
}

// On Linux, inject the conflict that Darwin already enforces between a
// lifetime flock and a POSIX election lock on the same inode.
func (f *detachedFixture) holdGroupLeaseRecordLock(record model.DetachedTurn) {
	f.t.Helper()
	group := f.group(record)
	path := filepath.Join(record.ControlPath, fmt.Sprintf("agent-%d-%s.lease", group.PGID, group.Identity))
	lease, err := os.OpenFile(path, os.O_RDWR, 0)
	f.check(err)
	f.t.Cleanup(func() { f.check(lease.Close()) })
	lock := unix.Flock_t{Type: unix.F_WRLCK, Len: 1}
	f.check(unix.FcntlFlock(lease.Fd(), unix.F_SETLK, &lock))
}

func (f *detachedFixture) checkSpool(record model.DetachedTurn, events []string) {
	f.t.Helper()
	file, err := os.Open(record.SpoolPath)
	f.check(err)
	defer file.Close()
	decoder := json.NewDecoder(file)
	count := len(events) + 2
	for seq := 1; seq <= count; seq++ {
		var frame runner.Record
		f.check(decoder.Decode(&frame))
		if frame.Seq != int64(seq) || (frame.Exit != nil) != (seq == count) {
			f.t.Fatalf("unexpected spool sequence %d, final %t at record %d", frame.Seq, frame.Exit != nil, seq)
		}
		switch seq {
		case 1:
			if frame.Start == nil {
				f.t.Fatalf("first spool record is missing start metadata: %+v", frame)
			}
		case count:
			if frame.Exit == nil || frame.Exit.Error != "" {
				f.t.Fatalf("final spool record is missing a successful exit: %+v", frame.Exit)
			}
		default:
			if want := events[seq-2]; frame.Event == nil || frame.Event.Type != want {
				f.t.Fatalf("spool event %d = %+v, want %q", seq, frame.Event, want)
			}
		}
	}
	var extra runner.Record
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		f.t.Fatalf("spool has data after its exit: %v", err)
	}
}

func (f *detachedFixture) checkHub(token string) {
	f.t.Helper()
	result := f.callHub(token, "project_memory_list", map[string]any{})
	if _, ok := result["items"]; !ok {
		f.t.Fatalf("existing capability rejected by restarted hub: %v", result)
	}
}

func (f *detachedFixture) callHub(token, tool string, args map[string]any) map[string]any {
	f.t.Helper()
	conn, err := net.DialTimeout("unix", filepath.Join(f.data, "hub.sock"), 2*time.Second)
	f.check(err)
	defer conn.Close()
	f.check(conn.SetDeadline(time.Now().Add(2 * time.Second)))
	f.check(json.NewEncoder(conn).Encode(map[string]any{"token": token, "tool": tool, "args": args}))
	var result map[string]any
	f.check(json.NewDecoder(conn).Decode(&result))
	return result
}

func (f *detachedFixture) git(dir string, args ...string) string {
	f.t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid"}, args...)...)
	cmd.Dir, cmd.Env = dir, f.env
	out, err := cmd.CombinedOutput()
	if err != nil {
		f.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func (f *detachedFixture) touch(name string) {
	f.check(os.WriteFile(filepath.Join(f.workspace, name), nil, 0600))
}

func (f *detachedFixture) readWorkspace(name string) string {
	data, _ := os.ReadFile(filepath.Join(f.workspace, name))
	return string(data)
}

func (f *detachedFixture) pid(name string) int {
	var pid int
	f.await(func() bool {
		pid, _ = strconv.Atoi(strings.TrimSpace(f.readWorkspace(name)))
		return pid > 1
	})
	return pid
}

func processStatus(pid int) string {
	status, _ := exec.Command("ps", "-o", "stat=", "-p", fmt.Sprint(pid)).Output()
	return strings.TrimSpace(string(status))
}

func runningProcess(pid int) bool {
	status := processStatus(pid)
	return status != "" && !strings.HasPrefix(status, "Z")
}

// Interrupt the live process group while no server is reading the spool.
// The tool emits one failure and would otherwise wait on a surviving child.
func TestGuardDetachedOfflineProcessGroup(t *testing.T) {
	f := newDetachedFixture(t, terraceTestBinary(t))
	f.check(os.MkdirAll(f.data, 0700))
	f.check(os.WriteFile(filepath.Join(f.data, "guardrails.json"), []byte(`{"enabled":true,"consecutive_tool_errors":1}`), 0600))
	script := strings.Replace(streamCLI, `"state":"DONE"`, `"state":"DONE","tool_info":{"error":"fixture failure"}`, 1)
	script = strings.Replace(script, `"tool_info":{"error":"fixture failure"}}}'`, `"tool_info":{"error":"fixture failure"}}}'
wait "$child"`, 1)
	f.check(os.WriteFile(filepath.Join(f.root, "agy"), []byte(script), 0700))
	f.touch("group")
	f.start()
	path := f.submit("agy")
	f.streamingAgy(path)
	record := f.record()
	parent, child := f.pid("agent.pid"), f.pid("child.pid")
	f.stop(syscall.SIGTERM)
	f.touch("release")
	f.await(func() bool { return !f.alive(record) && !runningProcess(parent) && !runningProcess(child) })
	f.start()
	detail := f.complete(path, "interrupted")
	n := detail.Messages[1].RuntimeNotice
	if n == nil || n.Guardrail == nil || n.Guardrail.Kind != "consecutive_tool_errors" {
		t.Fatal("missing offline trip")
	}
}

func TestExecPolicyDetachedRestart(t *testing.T) {
	f := newDetachedFixture(t, terraceTestBinary(t))
	f.env = append(f.env, "FAKE_SECRET_TOKEN=topsecret", "ALLOWED_PROXY=http://127.0.0.1:9999")
	script := strings.Replace(streamCLI, "printf '%s\\n' \"$$\"", `printf '%s\n' "${FAKE_SECRET_TOKEN-unset}" "$ALLOWED_PROXY" "$STATIC_ENV" > probe
printf %s "$TERRACE_TURN_IDENTITY_TOKEN" > credential
printf '%s\n' "$$"`, 1)
	f.check(os.WriteFile(filepath.Join(f.root, "agy"), []byte(script), 0700))
	var path string
	f.withDB(func(d *db.Database) {
		_, c, err := d.CreateProject(model.Project{Name: "Policy", WorkspacePath: f.workspace, CoordinatorDriver: "agy", ExecPolicy: &model.ExecutionPolicy{EnvMode: "allowlist", TurnIdentityAudience: "example", EnvAllowlist: []string{"ALLOWED_PROXY"}, EnvSet: map[string]string{"STATIC_ENV": "explicit"}, Unrestricted: new(false)}})
		f.check(err)
		path = "/api/threads/" + c.ID
	})
	f.start("--unrestricted-agents")
	f.api("POST", path+"/messages", map[string]string{"content": "Begin fixture turn"}, nil)
	first := f.streamingAgy(path)
	record := f.record()
	token := f.readWorkspace("credential")
	pub, err := identity.ReadPublic(filepath.Join(f.data, identity.KeyFile))
	f.check(err)
	claims, err := identity.Verify(pub, token, "example", time.Now())
	f.check(err)
	if claims.ActorKind != "service" || claims.TurnID != first.ID || strings.Contains(record.State, token) {
		t.Fatal("invalid detached credential boundary")
	}
	if f.readWorkspace("probe") != "unset\nhttp://127.0.0.1:9999\nexplicit\n" {
		t.Fatal("unexpected detached process environment")
	}
	var state struct {
		ExecPolicy *model.ExecutionPolicy `json:"exec_policy"`
		Restricted bool
	}
	f.check(json.Unmarshal([]byte(record.State), &state))
	if !state.Restricted || !state.ExecPolicy.RestrictsExecution() {
		t.Fatal("missing detached policy")
	}
	f.stop(syscall.SIGTERM)
	f.start("--unrestricted-agents")
	if got := f.streamingAgy(path); got.ID != first.ID {
		t.Fatal("lost detached turn")
	}
	f.checkHub(record.Token)
	f.touch("release")
	f.complete(path, "done")
}
