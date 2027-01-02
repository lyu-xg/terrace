package orchestrator

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lyu-xg/terrace/internal/db"
	"github.com/lyu-xg/terrace/internal/mcp"
	"github.com/lyu-xg/terrace/internal/model"
)

func peerFixture(t *testing.T) (*Orchestrator, *db.Database, *testDriver, *model.Thread, *model.Thread, string) {
	t.Helper()
	o, store, driver, path := handoffFixture(t)
	a, err := store.GetCoordinatorThread(testProject)
	if err != nil {
		t.Fatal(err)
	}
	_, b, err := store.CreateProject(model.Project{Name: "Birch", WorkspacePath: filepath.Dir(path), Description: "Testing"})
	if err != nil {
		t.Fatal(err)
	}
	return o, store, driver, a, b, path
}

func peerTool(o *Orchestrator, t *model.Thread, name string, args map[string]any) (any, error) {
	return o.DispatchMCPTool(context.Background(), mcp.Identity{ProjectID: t.ProjectID, ThreadID: t.ID, Role: t.Role}, name, args)
}

func sendQuestion(o *Orchestrator, a, b *model.Thread) (any, error) {
	// Unit tests can invoke the dispatcher without a driver. Supply its trusted
	// active root for those calls, just as the real bridge does during a turn.
	o.mu.Lock()
	state := o.stateLocked(a.ID)
	idle := state.active == nil
	if idle {
		state.active = &activeTurn{input: turnInput{cause: &model.RoutingCause{RootID: "test-" + a.ID}}}
	}
	o.mu.Unlock()
	if idle {
		defer func() { o.mu.Lock(); state.active = nil; o.mu.Unlock() }()
	}
	return peerTool(o, a, "message_coordinator", map[string]any{"to": b.ProjectID, "message": "Which version ships?"})
}

func TestPeerBusyRoundTrip(t *testing.T) {
	o, store, d, a, b, _ := peerFixture(t)
	userSend(t, o, b.ID, "Finish local work", "auto", "started")
	local := receive(t, d.runs)
	result, err := sendQuestion(o, a, b)
	if err != nil {
		t.Fatal(err)
	}
	sentID := result.(map[string]any)["message_id"].(string)
	rows, err := store.PeerDeliveries(b.ID)
	if err != nil || len(rows) != 1 || rows[0].Started {
		t.Fatalf("busy delivery: %+v, %v", rows, err)
	}
	local.finish <- "private local work"
	request := receive(t, d.runs)
	if request.request.ThreadID != b.ID || !strings.Contains(request.request.TurnContext, "turn origin: message from another project]") ||
		!strings.Contains(request.request.Prompt, "Handoffs") || !strings.Contains(request.request.SystemContext, "Terrace applies this project's Approval mode.") {
		t.Fatal("incoming request missing destination, peer context or local approval guidance")
	}
	request.finish <- "Version 2"
	reply := receive(t, d.runs)
	if reply.request.ThreadID != a.ID || !strings.Contains(reply.request.Prompt, "Version 2") ||
		strings.Contains(reply.request.Prompt, "private local work") || !strings.Contains(reply.request.TurnContext, "turn origin: reply from another project]") {
		t.Fatal("invalid peer reply destination, context or content")
	}
	reply.finish <- "It ships version 2."
	waitIdle(t, o, a.ID)
	m, err := store.GetThreadMessage(a.ID, sentID+"_reply")
	if err != nil || m == nil || m.Content != "Version 2" || m.AuthorLabel != "Birch" || m.Peer.State != "answered" || m.Peer.ThreadID != b.ID || m.ReplyTo.MessageID != sentID {
		t.Fatalf("receipt: %+v, %v", m, err)
	}
	sent, err := store.GetThreadMessage(a.ID, sentID)
	if err != nil || sent.Peer.State != "answered" || sent.Peer.MessageID == m.Peer.MessageID {
		t.Fatalf("sent receipt: %+v %v", sent, err)
	}
	final, err := store.GetThreadMessage(b.ID, m.Peer.MessageID)
	if err != nil || final == nil || final.Role != "assistant" {
		t.Fatalf("exchange link: %+v %v", final, err)
	}
	if n, err := store.PendingPeerCount(a.ID, ""); err != nil || n != 0 {
		t.Fatalf("pending %d %v", n, err)
	}
}

func TestPeerTerminalResults(t *testing.T) {
	for _, reason := range []string{"failed", "interrupted", "deleted"} {
		t.Run(reason, func(t *testing.T) {
			o, _, d, a, b, _ := peerFixture(t)
			if reason == "deleted" {
				userSend(t, o, b.ID, "busy", "auto", "started")
				receive(t, d.runs)
			}
			if _, err := sendQuestion(o, a, b); err != nil {
				t.Fatal(err)
			}
			switch reason {
			case "deleted":
				if ok, err := o.DeleteProject(context.Background(), b.ProjectID); !ok || err != nil {
					t.Fatalf("%v %v", ok, err)
				}
			case "interrupted":
				receive(t, d.runs)
				if ok, err := o.CancelThread(context.Background(), b.ID); !ok || err != nil {
					t.Fatalf("%v %v", ok, err)
				}
			case "failed":
				run := receive(t, d.runs)
				run.emit(model.DriverEvent{Type: "error", Data: map[string]any{"error": "private driver error"}})
				run.finish <- "partial"
			}
			reply := receive(t, d.runs)
			if reason == "interrupted" && !strings.Contains(reply.request.Prompt, peerInterrupted) {
				t.Fatal(reply.request.Prompt)
			}
			if reply.request.ThreadID != a.ID || !strings.Contains(reply.request.Prompt, reason) || strings.Contains(reply.request.Prompt, "private driver error") {
				t.Fatalf("bad receipt %s", reply.request.Prompt)
			}
			reply.finish <- "Received."
		})
	}
}

func TestPeerRestart(t *testing.T) {
	for _, started := range []bool{false, true} {
		name := "queued"
		if started {
			name = "claimed"
		}
		t.Run(name, func(t *testing.T) {
			o, store, _, a, b, path := peerFixture(t)
			stopHandoffRunner(t, o)
			if _, err := store.SendPeerMessage(*a, model.PeerSend{To: b.ID, TargetID: b.ID, Body: "Which version?", Cause: model.NewRoutingCause()}); err != nil {
				t.Fatal(err)
			}
			rows, err := store.PeerDeliveries(b.ID)
			if err != nil {
				t.Fatal(err)
			}
			if started {
				if err := store.StartPeerDelivery(rows[0]); err != nil {
					t.Fatal(err)
				}
			}
			other, err := db.Open(path, "")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { other.Close() })
			next, d := handoffRunner(t, other)
			if err := next.StartHubServer(); err != nil {
				t.Fatal(err)
			}
			if !started {
				req := receive(t, d.runs)
				if req.request.ThreadID != b.ID {
					t.Fatal("wrong receiver")
				}
				req.finish <- "Version 2"
			}
			answer := receive(t, d.runs)
			want := "Version 2"
			if started {
				want = "server restarted"
			}
			if answer.request.ThreadID != a.ID || !strings.Contains(answer.request.Prompt, want) {
				t.Fatalf("recovered %s", answer.request.Prompt)
			}
			answer.finish <- "Received."
			waitIdle(t, next, a.ID)
		})
	}
}

func TestPeerScopeAndLoopBound(t *testing.T) {
	o, store, d, a, b, _ := peerFixture(t)
	result, err := peerTool(o, a, "list_peer_projects", nil)
	if err != nil {
		t.Fatal(err)
	}
	list := result.(map[string]any)["projects"].([]map[string]string)
	if len(list) != 1 || len(list[0]) != 3 || list[0]["id"] != b.ProjectID || list[0]["description"] != "Testing" {
		t.Fatal(list)
	}
	worker, err := store.GetThread(testWorker)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range []string{"list_peer_projects", "message_coordinator"} {
		if _, err := peerTool(o, worker, tool, nil); err == nil {
			t.Fatal("worker allowed", tool)
		}
	}
	if _, err := peerTool(o, b, "read_worker_thread", map[string]any{"thread_id": worker.ID}); err == nil {
		t.Fatal("foreign worker readable")
	}
	// Keep each sending turn active until its last tool call.
	ask := func(from *model.Thread, to string) error {
		t.Helper()
		result, err := peerTool(o, from, "message_coordinator", map[string]any{"to": to, "message": "Which version ships?"})
		if err == nil && result.(map[string]any)["status"] != "queued" {
			t.Fatalf("question to %s was not queued: %v", to, result)
		}
		return err
	}
	userSend(t, o, a.ID, "Plan the release", "auto", "started")
	root := receive(t, d.runs)
	if err := ask(a, "gone"); err == nil {
		t.Fatal("missing destination accepted")
	}
	// Use a second sender in the same project to verify that credits and
	// reply routing follow the thread that actually asked the question.
	extra, err := store.CreateThread(model.Thread{ProjectID: a.ProjectID, Role: "coordinator", Title: "Planning", Workdir: a.Workdir})
	if err != nil {
		t.Fatal(err)
	}
	userSend(t, o, b.ID, "local turn", "auto", "started")
	local := receive(t, d.runs)
	if err := ask(a, extra.ID); err != nil {
		t.Fatal(err)
	}
	planning := receive(t, d.runs)
	if err := ask(extra, b.ProjectID); err != nil {
		t.Fatal(err)
	}
	planning.finish <- "Waiting for the version."
	waitIdle(t, o, extra.ID)
	local.finish <- "done"
	first := receive(t, d.runs)
	first.finish <- "hello"
	back := receive(t, d.runs)
	if back.request.ThreadID != extra.ID {
		t.Fatal("receipt went to the default Coordinator")
	}
	o.mu.Lock()
	rootCause, replyCause := o.activeCauseLocked(a.ID), o.activeCauseLocked(extra.ID)
	o.mu.Unlock()
	if !rootCause.AtSender(a.ID).ToReceiver(extra.ID).SameCause(replyCause) {
		t.Fatalf("reply did not resume the requesting root: root=%+v reply=%+v", rootCause, replyCause)
	}
	// The request to Planning used the first of the four legs on this root.
	for i := 1; i < 4; i++ {
		if err := ask(a, b.ProjectID); err != nil {
			t.Fatal(err)
		}
	}
	if err := ask(a, b.ProjectID); err == nil || !strings.Contains(err.Error(), "four peer legs") {
		t.Fatal(err)
	}
	if err := ask(extra, b.ProjectID); err != nil {
		t.Fatal("sender limits shared", err)
	}
	back.finish <- "done"
	root.finish <- "done"
	waitIdle(t, o, a.ID)
	userSend(t, o, a.ID, "new instruction", "queue", "started")
	if err := ask(a, b.ProjectID); err != nil {
		t.Fatalf("direct user message did not reset budget: %v", err)
	}
}

func TestPeerConsultAnotherProject(t *testing.T) {
	o, store, d, a, b, _ := peerFixture(t)
	_, c, err := store.CreateProject(model.Project{Name: "Calendar", WorkspacePath: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sendQuestion(o, a, b); err != nil {
		t.Fatal(err)
	}
	askB := receive(t, d.runs)
	if _, err := sendQuestion(o, b, c); err != nil {
		t.Fatal(err)
	}
	askC := receive(t, d.runs)
	askB.finish <- "Checking the calendar."
	waitIdle(t, o, b.ID)
	rows, err := store.PeerDeliveries(a.ID)
	if err != nil || len(rows) != 0 {
		t.Fatalf("interim answer delivered: %v %v", rows, err)
	}
	askC.finish <- "Friday."
	bReply := receive(t, d.runs)
	if bReply.request.ThreadID != b.ID || !strings.Contains(bReply.request.Prompt, "Friday.") {
		t.Fatal(bReply.request.Prompt)
	}
	bReply.finish <- "We ship Friday."
	aReply := receive(t, d.runs)
	if aReply.request.ThreadID != a.ID || !strings.Contains(aReply.request.Prompt, "We ship Friday.") {
		t.Fatal(aReply.request.Prompt)
	}
	aReply.finish <- "Understood."
}

func TestPeerRequestUsesReceivingProjectApprovalAndStores(t *testing.T) {
	o, store, d, a, b, _ := peerFixture(t)
	if _, err := store.UpsertMemory(a.ProjectID, "notes", "Private", "private source", a.ID, model.MemoryPatch{}); err != nil {
		t.Fatal(err)
	}
	item, err := store.AddLibraryItem(model.LibraryItem{ProjectID: a.ProjectID, Title: "Source note", ContentText: "private source", AuthorThreadID: a.ID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sendQuestion(o, a, b); err != nil {
		t.Fatal(err)
	}
	recv := receive(t, d.runs)
	args := map[string]any{"project_id": a.ProjectID, "category": "notes"}
	got, err := peerTool(o, b, "project_memory_list", args)
	if err != nil || len(got.(map[string]any)["items"].([]model.MemoryItem)) != 0 {
		t.Fatalf("scope: %v %v", got, err)
	}
	if _, err = peerTool(o, b, "project_library_read", map[string]any{"project_id": a.ProjectID, "item_id": item.ID}); err == nil {
		t.Fatal("foreign library item readable")
	}
	approval, err := peerTool(o, b, "request_approval", map[string]any{"category": "git_push", "action": "Push branch", "target": "origin/main", "scope": "once", "risk": "medium"})
	if err != nil || approval.(map[string]any)["status"] != "pending" {
		t.Fatalf("peer authorized push: %v %v", approval, err)
	}
	ask, err := store.ListThreadApprovals(b.ID)
	if err != nil || len(ask) != 1 || ask[0].ProjectID != b.ProjectID {
		t.Fatalf("wrong approval owner: %v %v", ask, err)
	}
	recv.finish <- "This needs local approval."
	reply := receive(t, d.runs)
	if !strings.Contains(reply.request.Prompt, "This needs local approval.") || strings.Contains(reply.request.Prompt, "user-quoted") {
		t.Fatal(reply.request.Prompt)
	}
	reply.finish <- "Waiting for approval."
}

const peerInterrupted = "The receiving turn was interrupted before it could answer."

func TestPeerOwnerSteer(t *testing.T) {
	o, store, d, a, b, _ := peerFixture(t)
	result, err := sendQuestion(o, a, b)
	if err != nil {
		t.Fatal(err)
	}
	id := result.(map[string]any)["message_id"].(string)
	receive(t, d.runs)
	cause := o.LiveMessage(b.ID).Cause
	userSend(t, o, b.ID, "sure", "steer", "steered")
	owner := receive(t, d.runs)
	if owner.request.ThreadID != b.ID || owner.request.Prompt != "[User Steered Mid-Turn]\nsure" ||
		o.LiveMessage(b.ID).Cause.RootID == cause.RootID {
		t.Fatalf("unexpected owner turn: %s %q", owner.request.ThreadID, owner.request.Prompt)
	}
	rows, err := store.PeerDeliveries(b.ID)
	if err != nil || len(rows) != 1 || rows[0].ID != id || rows[0].Started || rows[0].ReplyID != "" {
		t.Fatalf("expected unclaimed request: %+v %v", rows, err)
	}
	owner.finish <- "Owner only"
	retry := receive(t, d.runs)
	if retry.request.ThreadID != b.ID || !cause.SameCause(o.LiveMessage(b.ID).Cause) ||
		!strings.Contains(retry.request.Prompt, "Which version ships?") || strings.Contains(retry.request.Prompt, "Owner only") {
		t.Fatalf("unexpected retry: %s %q", retry.request.ThreadID, retry.request.Prompt)
	}
	retry.finish <- "Version 2"
	reply := receive(t, d.runs)
	m, err := store.GetThreadMessage(a.ID, id+"_reply")
	if err != nil || reply.request.ThreadID != a.ID || m == nil || m.Content != "Version 2" || m.Peer.State != "answered" {
		t.Fatalf("unexpected receipt: %+v %v", m, err)
	}
	reply.finish <- "Received."
	waitIdle(t, o, a.ID)
}

func TestPeerSteerRetryLimit(t *testing.T) {
	o, _, d, a, b, _ := peerFixture(t)
	if _, err := sendQuestion(o, a, b); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		if run := receive(t, d.runs); run.request.ThreadID != b.ID || !strings.Contains(run.request.Prompt, "Which version ships?") {
			t.Fatal(run.request.Prompt)
		}
		userSend(t, o, b.ID, "owner", "steer", "steered")
		receive(t, d.runs).finish <- "Done"
	}
	receive(t, d.runs)
	userSend(t, o, b.ID, "owner", "steer", "steered")
	// The owner and the failure receipt run on independent threads.
	seen := map[string]string{}
	for range 2 {
		run := receive(t, d.runs)
		seen[run.request.ThreadID] = run.request.Prompt
		run.finish <- "Done"
	}
	if !strings.Contains(seen[a.ID], peerInterrupted) || !strings.Contains(seen[b.ID], "owner") {
		t.Fatal(seen)
	}
	waitIdle(t, o, a.ID)
	waitIdle(t, o, b.ID)
}

func TestPeerDetachedSteerRecovery(t *testing.T) {
	o, store, d, a, b, _ := peerFixture(t)
	if _, err := store.SendPeerMessage(*a, model.PeerSend{To: b.ID, TargetID: b.ID, Body: "Which version?", Cause: model.NewRoutingCause()}); err != nil {
		t.Fatal(err)
	}
	rows, err := store.PeerDeliveries(b.ID)
	if err != nil || len(rows) != 1 {
		t.Fatal(rows, err)
	}
	p := rows[0]
	if err := store.StartPeerDelivery(p); err != nil {
		t.Fatal(err)
	}
	file, err := store.AddAttachment(model.Attachment{ProjectID: b.ProjectID, ThreadID: b.ID, Filename: "notes.txt", FilePath: "/notes.txt"})
	if err != nil {
		t.Fatal(err)
	}
	steer, err := store.EnqueueQueuedTurn(model.QueuedTurn{ThreadID: b.ID, ProjectID: b.ProjectID, SenderRole: "user", Content: "Review", AttachmentIDs: []string{file.ID}, Mode: "steer", Cause: model.NewRoutingCause()})
	if err != nil {
		t.Fatal(err)
	}
	manager, id, files := detachedFixtureFiles(t)
	if err := os.WriteFile(files.SpoolPath(), []byte("{\"seq\":1,\"start\":{\"pid\":1,\"version\":\"fixture\"}}\n{\"seq\":2,\"exit\":{}}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	snapshot, err := json.Marshal(detachedState{Peer: &p, Cause: p.TurnCause(), Prompt: "Which version?", SenderRole: "peer_request", Reason: "steer", Steers: []string{steer.ID}})
	if err != nil {
		t.Fatal(err)
	}
	record := model.DetachedTurn{MessageID: id, ThreadID: b.ID, ControlPath: files.ControlPath(), SpoolPath: files.SpoolPath(), State: string(snapshot)}
	if _, _, err := store.CreateDetachedMessage(model.Message{ID: id, ThreadID: b.ID, Role: "assistant", Status: "streaming", Cause: p.TurnCause()}, record, nil, nil); err != nil {
		t.Fatal(err)
	}
	o.mu.Lock()
	o.runner = manager
	err = o.reattachTurnLocked(record)
	if err == nil {
		err = o.recoverPeerDeliveriesLocked()
	}
	o.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	owner := receive(t, d.runs)
	if owner.request.ThreadID != b.ID || !strings.HasPrefix(owner.request.Prompt, "[User Steered Mid-Turn]\n[User Attached Files") {
		t.Fatal(owner.request.Prompt)
	}
	owner.finish <- "Reviewed"
	retry := receive(t, d.runs)
	if retry.request.ThreadID != b.ID || !p.TurnCause().SameCause(o.LiveMessage(b.ID).Cause) {
		t.Fatal(retry.request.Prompt)
	}
	retry.finish <- "Version 2"
	reply := receive(t, d.runs)
	if reply.request.ThreadID != a.ID || !strings.Contains(reply.request.Prompt, "Version 2") {
		t.Fatal(reply.request.Prompt)
	}
	reply.finish <- "Received"
	waitIdle(t, o, a.ID)
}

func TestPeerApprovalMode(t *testing.T) {
	for _, tc := range []struct {
		name, source              string
		worker, standard, pending bool
	}{
		{"direct", "", false, false, false},
		{"worker", "", true, false, false},
		{"receiver standard", "", false, true, true},
		{"scheduled", "scheduled", false, false, true},
		{"channel member", "member", false, false, true},
		{"channel owner", "owner", false, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o, store, d, a, b, _ := peerFixture(t)
			o.approvalCards = true
			target := b.ProjectID
			if tc.standard {
				target = a.ProjectID
			}
			if _, err := o.UpdateProjectSettings(target, model.ProjectPatch{ApprovalMode: new(model.ApprovalModeAutoAll)}); err != nil {
				t.Fatal(err)
			}
			switch tc.source {
			case "scheduled":
				if _, err := o.submit(t.Context(), a.ID, turnInput{senderRole: "user", prompt: "Release", cause: model.NewRoutingCause().WithApprovalFloor(model.ApprovalFloorScheduled)}, "queue"); err != nil {
					t.Fatal(err)
				}
			case "owner", "member":
				bindTestChannel(t, o, a, "queue")
				event := chatEvent(a, "release")
				event.Sender.ID, event.Sender.Tenant = tc.source, "internal"
				if _, err := o.ReceiveChannelEvent(t.Context(), "mock", event); err != nil {
					t.Fatal(err)
				}
			default:
				userSend(t, o, a.ID, "Release", "auto", "started")
			}
			receive(t, d.runs)
			if _, err := sendQuestion(o, a, b); err != nil {
				t.Fatal(err)
			}
			receive(t, d.runs)
			receiver := b
			if tc.worker {
				if _, err := peerTool(o, b, "spawn_worker_thread", map[string]any{"title": "Release", "brief": "Prepare", "workspace_mode": "shared"}); err != nil {
					t.Fatal(err)
				}
				worker, err := store.GetThread(receive(t, d.runs).request.ThreadID)
				if err != nil {
					t.Fatal(err)
				}
				receiver = worker
			}
			response, err := peerTool(o, receiver, "request_approval", map[string]any{"category": "external_message", "target": "release channel", "action": "Publish notes", "risk": "medium"})
			if err != nil {
				t.Fatal(err)
			}
			result := response.(map[string]any)
			rows, err := store.ListThreadApprovals(receiver.ID)
			if err != nil || len(rows) != 1 || rows[0].ProjectID != b.ProjectID {
				t.Fatal(rows, err)
			}
			if tc.pending {
				if result["status"] != "pending" || rows[0].Decision != "" {
					t.Fatal(result, rows)
				}
			} else if result["decision"] != "approved" || rows[0].DecidedBy != "policy:auto_all" {
				t.Fatal(result, rows)
			}
		})
	}
}

func TestPeerAnswerDone(t *testing.T) {
	for _, mode := range []string{"standard", "reattached"} {
		t.Run(mode, func(t *testing.T) {
			o, store, d, a, b, _ := peerFixture(t)
			events, stop := o.bus.Subscribe()
			defer stop()
			sent, err := store.SendPeerMessage(*a, model.PeerSend{To: b.ID, TargetID: b.ID, Body: "When?", Cause: model.NewRoutingCause()})
			if err != nil {
				t.Fatal(err)
			}
			if mode == "standard" {
				o.mu.Lock()
				err = o.recoverPeerDeliveriesLocked()
				o.mu.Unlock()
				if err != nil {
					t.Fatal(err)
				}
				receive(t, d.runs).finish <- "Friday"
			} else {
				rows, err := store.PeerDeliveries(b.ID)
				if err != nil || len(rows) != 1 {
					t.Fatal(rows, err)
				}
				p := rows[0]
				if err := store.StartPeerDelivery(p); err != nil {
					t.Fatal(err)
				}
				manager, id, files := detachedFixtureFiles(t)
				spool := `{"seq":1,"start":{"pid":1,"version":"fixture"}}
{"seq":2,"event":{"type":"text_delta","data":{"delta":"Friday"}}}
{"seq":3,"exit":{}}
`
				if err := os.WriteFile(files.SpoolPath(), []byte(spool), 0600); err != nil {
					t.Fatal(err)
				}
				raw, err := json.Marshal(detachedState{Peer: &p, Cause: p.TurnCause(), Prompt: "When?", SenderRole: "peer_request"})
				if err != nil {
					t.Fatal(err)
				}
				record := model.DetachedTurn{MessageID: id, ThreadID: b.ID, ControlPath: files.ControlPath(), SpoolPath: files.SpoolPath(), State: string(raw)}
				if _, _, err := store.CreateDetachedMessage(model.Message{ID: id, ThreadID: b.ID, Role: "assistant", Status: "streaming", Cause: p.TurnCause()}, record, nil, nil); err != nil {
					t.Fatal(err)
				}
				o.mu.Lock()
				o.runner = manager
				err = o.reattachTurnLocked(record)
				o.mu.Unlock()
				if err != nil {
					t.Fatal(err)
				}
			}
			for {
				event := receive(t, events)
				if event.Type != "message.done" || event.Data["thread_id"] != b.ID {
					continue
				}
				m := event.Data["message"].(model.Message)
				ref := m.Peer
				if ref == nil || ref.Kind != "reply" || ref.State != "delivered" || ref.ProjectID != a.ProjectID || ref.ThreadID != a.ID || ref.MessageID != sent[0].ID+"_reply" {
					t.Fatalf("answer event: %+v", ref)
				}
				receipt, err := store.GetThreadMessage(a.ID, ref.MessageID)
				if err != nil || receipt == nil || receipt.Peer.MessageID != m.ID || receipt.Content != "Friday" {
					t.Fatalf("receipt: %+v %v", receipt, err)
				}
				break
			}
			receive(t, d.runs).finish <- "Thanks"
			waitIdle(t, o, a.ID)
		})
	}
}
