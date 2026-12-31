package orchestrator

import (
	"strings"
	"testing"

	"github.com/lyu-xg/terrace/internal/model"
)

func enableExplicit(t *testing.T, o *Orchestrator, b *model.ChannelBinding) {
	t.Helper()
	if err := o.PatchChannel(b.ProjectID, b.ID, model.ChannelBindingPatch{Outbound: new("explicit")}); err != nil {
		t.Fatal(err)
	}
}

func TestExplicitDecisionAndReply(t *testing.T) {
	o, d, driver, c, _, _ := peerFixture(t)
	b := bindTestChannel(t, o, c, "queue")
	enableExplicit(t, o, b)
	for _, id := range []string{"quiet", "answer"} {
		channelSend(t, o, c, id)
		first := receive(t, driver.runs)
		if !strings.Contains(first.request.TurnContext, explicitChannelPrompt) || strings.Contains(first.request.SystemContext, "final text goes to the chat by default") {
			t.Fatal("incorrect delivery guidance")
		}
		for _, tool := range []string{"configure_channel_binding", "channel_ops_alerts", "ack_channel_ops_alert"} {
			if _, err := peerTool(o, c, tool, map[string]any{"outbound_mode": "legacy"}); err == nil {
				t.Fatal("management tool exposed", tool)
			}
		}
		original := o.LiveMessage(c.ID).ChannelOrigin
		first.finish <- "Internal draft"
		next := receive(t, driver.runs)
		live := o.LiveMessage(c.ID)
		if !strings.Contains(next.request.Prompt, channelDecisionPrompt) || !live.ChannelOrigin.Nudged || !original.SameRequest(live.ChannelOrigin) {
			t.Fatal("decision context lost")
		}
		outItems(t, d, 0)
		if id == "answer" {
			sendFromCoordinator(t, o, c, map[string]any{"text": "Published"})
		}
		next.finish <- "Local decision"
		waitIdle(t, o, c.ID)
		if id == "answer" {
			items := drainOutbox(t, d)
			if len(items) != 1 || items[0].Target.ReplyToID != id || items[0].Content != "Published" {
				t.Fatal(items)
			}
		}
		outItems(t, d, 0)
	}
	for _, mode := range []string{"explicit", "legacy"} {
		if err := o.PatchChannel(b.ProjectID, b.ID, model.ChannelBindingPatch{Outbound: &mode}); err != nil {
			t.Fatal(err)
		}
		event := chatEvent(c, mode)
		// The routing anchor can differ from the triggering platform message.
		event.ReplyToID = event.Topic.RootID
		if _, err := o.ReceiveChannelEvent(t.Context(), "mock", event); err != nil {
			t.Fatal(err)
		}
		run := receive(t, driver.runs)
		for _, tc := range []struct {
			args map[string]any
			want string
		}{
			{map[string]any{"text": "default"}, mode},
			{map[string]any{"text": "quote", "inherit_reply": true}, mode},
			{map[string]any{"text": "plain", "inherit_reply": false}, ""},
			{map[string]any{"text": "chosen", "inherit_reply": false, "reply_to_message_id": "quiet"}, "quiet"},
		} {
			sendFromCoordinator(t, o, c, tc.args)
			item := outItems(t, d, 1)[0]
			if item.Target.ReplyToID != tc.want {
				t.Fatal(item.Target)
			}
			ackItem(t, d, item)
		}
		run.finish <- "Local notes"
		waitIdle(t, o, c.ID)
		outItems(t, d, 0)
	}
}

func TestExplicitNoReply(t *testing.T) {
	o, d, driver, c, _, _ := peerFixture(t)
	b := bindTestChannel(t, o, c, "queue")
	enableExplicit(t, o, b)
	channelSend(t, o, c, "quiet")
	run := receive(t, driver.runs)
	id := o.LiveMessage(c.ID).ID
	quietChannel(t, o, c)
	quietChannel(t, o, c)
	run.finish <- "Internal note"
	waitIdle(t, o, c.ID)
	m, err := d.GetThreadMessage(c.ID, id)
	if err != nil || m.Status != "done" || m.ChannelOrigin.Outbound.Mode != "silent" || m.ChannelOrigin.Outbound.SilentReason != "channel_no_reply" {
		t.Fatal(m, err)
	}
	if queue, err := d.ListQueuedTurns(c.ID); err != nil || len(queue) != 0 {
		t.Fatal(queue, err)
	}
	if rows, err := d.ListMessages(c.ID, 10); err != nil || len(rows) != 2 {
		t.Fatal(rows, err)
	}
	outItems(t, d, 0)
}

func TestExplicitFailureAndCancellation(t *testing.T) {
	o, d, driver, c, _, _ := peerFixture(t)
	b := bindTestChannel(t, o, c, "queue")
	enableExplicit(t, o, b)
	for _, kind := range []string{"stop", "failure", "guard"} {
		if kind == "guard" {
			o.ConfigureGuards(GuardPolicy{Enabled: true, Timing: model.Timing{ConsecutiveToolErrors: 1}}, "")
		}
		channelSend(t, o, c, kind)
		run := receive(t, driver.runs)
		switch kind {
		case "stop":
			o.mu.Lock()
			o.cancelLocked(o.threads[c.ID], "stop")
			o.mu.Unlock()
		case "failure":
			run.emit(model.DriverEvent{Type: "error", Data: map[string]any{"error": "private diagnostic"}})
			run.finish <- "internal"
		case "guard":
			run.emit(model.DriverEvent{Type: "tool_done", Data: map[string]any{"id": "failure", "outcome": "failure", "output": "private diagnostic"}})
		}
		waitIdle(t, o, c.ID)
		outItems(t, d, 0)
		rows, err := d.ListMessages(c.ID, 20)
		if err != nil {
			t.Fatal(err)
		}
		for _, row := range rows {
			if row.Role == model.RoleChannelOutbound || row.ChannelOrigin != nil && row.ChannelOrigin.Outbound != nil && row.ChannelOrigin.Outbound.OutboxID != "" {
				t.Fatal("automatic outbound persisted", row.ID)
			}
		}
		alerts, err := d.ListChannelOpsAlerts(c.ProjectID, true)
		if err != nil || len(alerts) != map[string]int{"stop": 0, "failure": 1, "guard": 2}[kind] {
			t.Fatal(kind, alerts, err)
		}
		for _, a := range alerts {
			if a.BindingID != b.ID || a.Kind != "turn_failed" || a.DeliveryID == "" || a.Detail != "" || strings.Contains(a.Summary, "private") {
				t.Fatal(a)
			}
		}
	}
}

func TestExplicitBlocked(t *testing.T) {
	for _, tool := range []string{"ask_user", "request_approval"} {
		t.Run(tool, func(t *testing.T) {
			o, d, driver, c, _, _ := peerFixture(t)
			b := bindTestChannel(t, o, c, "queue")
			enableExplicit(t, o, b)
			channelSend(t, o, c, "choice")
			run := receive(t, driver.runs)
			args := choiceArgs()
			if tool == "request_approval" {
				args = map[string]any{"category": "external_message", "action": "Send message", "target": "fixture", "risk": "low"}
			}
			if _, err := peerTool(o, c, tool, args); err != nil {
				t.Fatal(err)
			}
			run.finish <- "Pending"
			waitIdle(t, o, c.ID)
			thread, err := d.GetThread(c.ID)
			if err != nil || !thread.PendingRequest.NeedsUserInput() {
				t.Fatal(thread, err)
			}
			if queue, err := d.ListQueuedTurns(c.ID); err != nil || len(queue) != 0 {
				t.Fatal(queue, err)
			}
			outItems(t, d, 0)
		})
	}
}

func TestExplicitBackgroundAndDisabled(t *testing.T) {
	o, d, driver, c, _, _ := peerFixture(t)
	b := bindTestChannel(t, o, c, "queue")
	channelSend(t, o, c, "question")
	report := channelWorkerReport(t, o, driver, c)
	enableExplicit(t, o, b)
	sendFromCoordinator(t, o, c, map[string]any{"text": "Report"})
	report.finish <- "Private notes"
	waitIdle(t, o, c.ID)
	item := outItems(t, d, 1)[0]
	if item.Target.ReplyToID != "" {
		t.Fatal(item.Target)
	}
	ackItem(t, d, item)
	channelSend(t, o, c, "second")
	run := receive(t, driver.runs)
	if _, err := peerTool(o, c, "channel_send", map[string]any{"text": "bad", "reply_to_message_id": "unknown"}); err == nil {
		t.Fatal("invalid quote accepted")
	}
	run.finish <- "No retry"
	waitIdle(t, o, c.ID)
	channelSend(t, o, c, "third")
	run = receive(t, driver.runs)
	if err := o.ConfigureChannel(c.ProjectID, b.ID, nil, nil, nil, true); err != nil {
		t.Fatal(err)
	}
	run.finish <- "Do not send"
	waitIdle(t, o, c.ID)
	outItems(t, d, 0)
	if alerts, err := d.ListChannelOpsAlerts(c.ProjectID, false); err != nil || len(alerts) != 0 {
		t.Fatal(alerts, err)
	}
}

func TestExplicitDetachedDecision(t *testing.T) {
	o, d, driver, c, _, _ := peerFixture(t)
	b := bindTestChannel(t, o, c, "queue")
	turn, _ := detachedChannelTurn(t, o, d, c, false)
	// The binding changes after the runner took its snapshot.
	enableExplicit(t, o, b)
	o.completeTurn(*c, o.threads[c.ID], turn, &turnStream{finalReply: "Private draft"}, nil)
	decision := receive(t, driver.runs)
	if !strings.Contains(decision.request.Prompt, channelDecisionPrompt) {
		t.Fatal("missing decision turn")
	}
	outItems(t, d, 0)
	decision.finish <- "Silent"
	waitIdle(t, o, c.ID)
	outItems(t, d, 0)
	queue, err := d.ListQueuedTurns(c.ID)
	if err != nil || len(queue) != 0 {
		t.Fatal(queue, err)
	}
}
