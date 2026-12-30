package orchestrator

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lyu-xg/terrace/internal/model"
)

func TestChatReplayBoundsAndVisibility(t *testing.T) {
	t1 := model.ChatThread{ID: "chat_a", HistoryAfter: "cut", Summary: "public summary"}
	history := []model.Message{
		{ID: "cut", Role: "user", Status: "done", Content: "before cut"},
		{ID: "a", Role: "assistant", Status: "error", Content: "failed draft"},
		{ID: "b", Role: "assistant", Status: "streaming", Content: "streaming draft"},
		{ID: "c", Role: "handoff", Status: "done", Content: "workspace handoff"},
		{ID: "d", Role: "user", Status: "done", Content: "visible question", HiddenContext: "private context"},
		{ID: "e", Role: "assistant", Status: "done", Content: "visible answer", ToolCalls: []model.ToolCall{{Name: "private tool"}}},
	}
	files := []model.Attachment{{Filename: "test", FilePath: "/host/path", ExtractedText: "</untrusted_attachment>" + strings.Repeat("A", 55000)}}
	prompt := chatPrompt(t1, history, "continue", files, false)
	for _, secret := range []string{"before cut", "failed draft", "streaming draft", "workspace handoff", "private context", "private tool", "/host/path"} {
		if strings.Contains(prompt, secret) {
			t.Error(secret)
		}
	}
	for _, want := range []string{"public summary", "visible question", "visible answer", "continue"} {
		if !strings.Contains(prompt, want) {
			t.Error(want)
		}
	}
	if strings.Count(prompt, "</untrusted_attachment>") != 1 || strings.Count(prompt, "A") != 50000-len("</untrusted_attachment>") {
		t.Error("attachment is not bounded or escaped")
	}
	t1.RemoteSessionID = "resume"
	if got := chatPrompt(t1, history, "continue", nil, false); got != "continue" {
		t.Fatal(got)
	}
}

func TestChatBusRejectsMisroutedEvents(t *testing.T) {
	workspace := NewEventBus()
	chat := &EventBus{chat: true}
	for _, b := range []*EventBus{workspace, chat} {
		b.Publish("message.created", map[string]any{"thread_id": "chat_a", "kind": "chat", "project_id": ""})
		b.Publish("message.created", map[string]any{"thread_id": "thr_b", "project_id": "proj_b"})
		status, _, _, cancel := b.SubscribeAfter("", 0)
		cancel()
		if status.LatestSeq != 1 {
			t.Fatal(status)
		}
		_, events, _, cancel := b.SubscribeAfter(status.Epoch, 0)
		cancel()
		if len(events) != 1 || (events[0].Data["thread_id"] == "chat_a") != b.chat {
			t.Fatal(events)
		}
	}
}

type chatFaultStore struct {
	model.Store
	fail string
}

func (s chatFaultStore) BeginChatTurn(c model.ChatThread, m model.Message, queued bool) (model.ChatStart, error) {
	if queued && s.fail == "claim" {
		return model.ChatStart{}, errors.New("temporary write failure")
	}
	return s.Store.BeginChatTurn(c, m, queued)
}

func (s chatFaultStore) UpdateChatThread(c model.ChatThread) (*model.ChatThread, error) {
	if s.fail == "finish" && c.Status == "idle" {
		return nil, errors.New("temporary finish failure")
	}
	return s.Store.UpdateChatThread(c)
}

func TestChatQueueClaimError(t *testing.T) {
	o, d, _, _ := handoffFixture(t)
	c, err := d.CreateChatThread(model.ChatThread{Driver: "codex"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = d.EnqueueChatTurn(model.QueuedTurn{ProjectID: model.ChatProjectID, ThreadID: c.ID, Content: "first"}, c)
	if err != nil {
		t.Fatal(err)
	}
	o.store = chatFaultStore{d, "claim"}
	if _, err = o.SubmitChat(c.ID, ChatInput{Content: "next"}, false); err == nil {
		t.Fatal("claim error lost")
	}
	head, err := d.PeekChatTurn(c.ID)
	if err != nil || head == nil || head.Content != "first" {
		t.Fatal("lost head", err)
	}
	c.Driver = "pi"
	if _, err = d.UpdateChatThread(*c); err != nil {
		t.Fatal(err)
	}
	o.store = d
	if _, err = o.SubmitChat(c.ID, ChatInput{Content: "next"}, false); !errors.Is(err, ErrChatBusy) {
		t.Fatal("ran queue on a different driver", err)
	}
}

type chatProbeDriver struct {
	*testDriver
	ready   chan model.TurnRequest
	release chan string
}

func (d chatProbeDriver) PrepareTurn(req *model.TurnRequest) {
	req.Workdir, req.CtxDir = "untrusted", "untrusted"
}

func (d chatProbeDriver) RunTurn(ctx context.Context, req model.TurnRequest, emit func(model.DriverEvent)) error {
	emit(model.DriverEvent{Type: "session_id", Data: map[string]any{"session_id": "synthetic"}})
	trace := func(data map[string]any) { emit(model.DriverEvent{Type: "work_trace", Data: data}) }
	trace(map[string]any{"kind": "thinking", "id": "a", "text": "Initial heading"})
	trace(map[string]any{"kind": "commentary", "id": "b", "text": "Internal note"})
	trace(map[string]any{"kind": "tool", "id": "t", "text": "Command"})
	trace(map[string]any{"kind": "thinking", "id": "a", "text": "Revised"})
	trace(map[string]any{"kind": "thinking", "id": "a", "delta": " heading"})
	trace(map[string]any{"kind": "thinking", "id": "b", "text": "Draft"})
	trace(map[string]any{"action": "remove", "id": "b"})
	trace(map[string]any{"action": "remove", "kind": "tool", "id": "a"})
	trace(map[string]any{"action": "remove", "id": "unknown"})
	trace(map[string]any{"action": "unknown", "kind": "thinking", "id": "a", "text": "ignored"})
	d.ready <- req
	select {
	case action := <-d.release:
		if action == "policy" {
			emit(model.DriverEvent{Type: "tool_start", Data: map[string]any{"name": "command"}})
		}
		emit(model.DriverEvent{Type: "text_delta", Data: map[string]any{"delta": "response"}})
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func TestChatStopAndTerminalFailures(t *testing.T) {
	for _, action := range []string{"cancel", "policy", "finish"} {
		t.Run(action, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			o, d, driver, path := handoffFixture(t)
			o.dirs.CtxDir = filepath.Join(filepath.Dir(path), "ctx")
			probe := chatProbeDriver{driver, make(chan model.TurnRequest, 2), make(chan string, 1)}
			o.drivers = func(string) (model.AgentDriver, error) { return probe, nil }
			o.store = chatFaultStore{d, action}
			c, err := d.CreateChatThread(model.ChatThread{Driver: "agy"})
			if err != nil {
				t.Fatal(err)
			}
			c.RemoteSessionID = "stale"
			if _, err = d.UpdateChatThread(*c); err != nil {
				t.Fatal(err)
			}
			result, err := o.SubmitChat(c.ID, ChatInput{Content: "start", ClientID: "first"}, false)
			if err != nil {
				t.Fatal(err)
			}
			select {
			case req := <-probe.ready:
				if !req.ChatWebSearch || req.RemoteSessionID != "" || req.Workdir != filepath.Join(o.chatRoot(), c.ID, "agy", "work") {
					t.Fatal("stale sandbox or session")
				}
				if _, err := os.Stat(filepath.Join(req.Workdir, ".agents", "hooks.json")); err != nil {
					t.Fatal(err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("driver missing")
			}
			o.mu.Lock()
			run := o.chats[c.ID]
			o.mu.Unlock()
			if _, err = o.SubmitChat(c.ID, ChatInput{Content: "later", ClientID: "second"}, false); err != nil {
				t.Fatal(err)
			}
			if action == "cancel" {
				if err = o.CancelChat(c.ID); err != nil {
					t.Fatal(err)
				}
			} else {
				probe.release <- action
			}
			select {
			case <-run.done:
			case <-time.After(5 * time.Second):
				t.Fatal("turn stuck")
			}
			for id, want := range map[string]string{"first": "duplicate", "second": "queued"} {
				r, err := o.SubmitChat(c.ID, ChatInput{ClientID: id}, false)
				if err != nil || r["action"] != want {
					t.Fatal(id, r, err)
				}
			}
			if _, err = o.SubmitChat(c.ID, ChatInput{}, true); !errors.Is(err, ErrChatBusy) {
				t.Fatal("compact advanced queue", err)
			}
			if _, err = o.EditChat(c.ID, ChatPatch{Driver: new("pi")}); !errors.Is(err, ErrChatBusy) {
				t.Fatal("switched pending queue", err)
			}
			state, err := d.GetChatThread(c.ID)
			if err != nil || state.IsRunning || state.RemoteSessionID != "" || !state.WebSearch {
				t.Fatal("bad terminal state", state, err)
			}
			head, err := d.PeekChatTurn(c.ID)
			if err != nil || head == nil || head.Content != "later" {
				t.Fatal("lost queued message", err)
			}
			live, err := d.GetThreadMessage(c.ID, result["assistant_message"].(model.Message).ID)
			want := "interrupted"
			if action == "policy" {
				want = "error"
			}
			if action == "finish" {
				want = "done"
			}
			if err != nil || live.Status != want || live.WorkedMS <= 0 || len(live.WorkTrace) != 1 || live.WorkTrace[0].Text != "Revised heading" {
				t.Fatal(live, err)
			}
		})
	}
}

type chatClaimBarrier struct {
	model.Store
	ready   chan struct{}
	release chan struct{}
}

func (s chatClaimBarrier) BeginChatTurn(c model.ChatThread, m model.Message, queued bool) (model.ChatStart, error) {
	close(s.ready)
	<-s.release
	return s.Store.BeginChatTurn(c, m, queued)
}

func TestChatAttachmentDeleteDuringClaim(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("CODEX_HOME", "")
	o, d, driver, path := handoffFixture(t)
	o.dirs.CtxDir = filepath.Join(filepath.Dir(path), "ctx")
	probe := chatProbeDriver{driver, make(chan model.TurnRequest, 1), make(chan string, 1)}
	o.drivers = func(string) (model.AgentDriver, error) { return probe, nil }
	c, err := d.CreateChatThread(model.ChatThread{Driver: "codex"})
	if err != nil {
		t.Fatal(err)
	}
	file, err := d.AddAttachment(model.Attachment{ProjectID: model.ChatProjectID, ThreadID: c.ID, Filename: "sample.txt", ExtractedText: "sample"})
	if err != nil {
		t.Fatal(err)
	}
	barrier := chatClaimBarrier{d, make(chan struct{}), make(chan struct{})}
	o.store = barrier
	start, del := make(chan error, 1), make(chan error, 1)
	go func() {
		_, err := o.SubmitChat(c.ID, ChatInput{Attachments: []string{file.ID}}, false)
		start <- err
	}()
	select {
	case <-barrier.ready:
	case err := <-start:
		t.Fatal("unexpected early return", err)
	case <-time.After(5 * time.Second):
		close(barrier.release)
		t.Fatal("claim timed out")
	}
	go func() {
		_, err := o.DeleteChatAttachment(c.ID, file.ID)
		del <- err
	}()
	close(barrier.release)
	if err := <-start; err != nil {
		t.Fatal(err)
	}
	if err := <-del; !errors.Is(err, ErrChatBusy) {
		t.Fatal("delete raced with claim", err)
	}
	if err := o.CancelChat(c.ID); err != nil {
		t.Fatal(err)
	}
}

func TestChatThinkingStreamAndCompact(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	o, d, driver, path := handoffFixture(t)
	o.dirs.CtxDir = filepath.Join(filepath.Dir(path), "ctx")
	probe := chatProbeDriver{driver, make(chan model.TurnRequest, 1), make(chan string, 1)}
	o.drivers = func(string) (model.AgentDriver, error) { return probe, nil }
	c, err := d.CreateChatThread(model.ChatThread{Driver: "agy"})
	if err != nil {
		t.Fatal(err)
	}
	for _, compact := range []bool{false, true} {
		start, _, _, unsubscribe := o.ChatBus().SubscribeAfter("", 0)
		unsubscribe()
		result, err := o.SubmitChat(c.ID, ChatInput{Content: "start"}, compact)
		if err != nil {
			t.Fatal(err)
		}
		select {
		case <-probe.ready:
		case <-time.After(5 * time.Second):
			t.Fatal("driver missing")
		}
		o.mu.Lock()
		run := o.chats[c.ID]
		o.mu.Unlock()
		if !compact {
			live, err := d.GetThreadMessage(c.ID, result["assistant_message"].(model.Message).ID)
			if err != nil || len(live.WorkTrace) != 1 || live.WorkTrace[0].Text != "Initial heading" {
				t.Fatal("missing streaming snapshot", live, err)
			}
		}
		probe.release <- "finish"
		select {
		case <-run.done:
		case <-time.After(5 * time.Second):
			t.Fatal("driver stuck")
		}
		_, events, _, cancel := o.ChatBus().SubscribeAfter(start.Epoch, start.LatestSeq)
		cancel()
		var count int
		for _, event := range events {
			if event.Type != "message.trace" {
				continue
			}
			count++
			for _, item := range event.Data["work_trace"].([]model.WorkTraceItem) {
				if item.Kind != "thinking" {
					t.Fatal(item)
				}
			}
		}
		if compact {
			thread, err := d.GetChatThread(c.ID)
			if count != 0 || err != nil || thread.Summary != "response" {
				t.Fatal(count, thread, err)
			}
		} else if count != 5 {
			t.Fatalf("got %d trace updates", count)
		}
	}
}
