package driver

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/lyu-xg/terrace/internal/db"
	"github.com/lyu-xg/terrace/internal/model"
	"github.com/lyu-xg/terrace/internal/orchestrator"
)

// Exercise the actual driver parsers through finalization and adapter claim.
func TestChannelDriverReplies(t *testing.T) {
	for _, tc := range []struct{ name, script, events, want string }{
		{"agy", recordingCLI, `{"event":"init","conversation_id":"fixture"}
{"event":"step_update","step_update":{"step_index":1,"step_type":"thinking","text_delta":"Internal note"}}
{"event":"result","result":{"status":"SUCCESS","response":"The build passed."}}`, "The build passed."},
		{"claude", recordingCLI, `{"type":"assistant","message":{"id":"m","content":[{"type":"thinking","thinking":"Internal note"},{"type":"text","text":"Release ready."}]}}
{"type":"result","is_error":false,"result":"Release ready."}`, "Release ready."},
		{"codex", codexRecordingAppServer("thread-fixture", "turn-fixture"), `{"method":"item/completed","params":{"threadId":"thread-fixture","turnId":"turn-fixture","item":{"id":"c","type":"agentMessage","phase":"commentary","text":"Internal note"}}}
{"method":"item/completed","params":{"threadId":"thread-fixture","turnId":"turn-fixture","item":{"id":"a","type":"agentMessage","phase":"final_answer","text":"Checks passed."}}}
{"method":"item/completed","params":{"threadId":"thread-fixture","turnId":"turn-fixture","item":{"id":"b","type":"agentMessage","phase":"final_answer","text":"Ready to ship."}}}
{"method":"turn/completed","params":{"threadId":"thread-fixture","turn":{"id":"turn-fixture","status":"completed","items":[]}}}`, "Checks passed.\n\nReady to ship."},
		{"pi", piReadPrompt + "\ncat events.jsonl\n", `{"type":"message_start","message":{"role":"assistant"}}
{"type":"message_end","message":{"role":"assistant","content":[{"type":"thinking","thinking":"Internal note"},{"type":"text","text":"Reviewed."},{"type":"text","text":"All clear."}],"stopReason":"stop"}}
{"type":"agent_end","willRetry":false}
{"type":"agent_settled","aborted":false}`, "Reviewed.All clear."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := fixtureRequest(t)
			writeFixture(t, filepath.Join(req.Workdir, "events.jsonl"), tc.events+"\n", 0600)
			cli := mockCLI(t, req, tc.name, tc.script)
			d, err := db.Open(filepath.Join(t.TempDir(), "test.db"), "")
			if err != nil {
				t.Fatal(err)
			}
			defer d.Close()
			p, c, err := d.CreateProject(model.Project{Name: "Fixture", WorkspacePath: req.Workdir, CoordinatorDriver: tc.name})
			if err != nil {
				t.Fatal(err)
			}
			o := orchestrator.New(orchestrator.Options{Store: d, Drivers: func(string) (model.AgentDriver, error) { return cli, nil }, DataDirs: orchestrator.DataDirs{CtxDir: t.TempDir(), HubSockPath: req.HubSock}, MCPBridgeCmd: req.MCPBridgeCmd})
			defer func() {
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				if err := o.StopHubServer(ctx); err != nil {
					t.Error(err)
				}
			}()
			_, err = o.BindChannel(model.ChannelBinding{ProjectID: p.ID, ThreadID: c.ID, AdapterID: "test", ConversationID: "room", ConversationKind: "group"}, false)
			if err != nil {
				t.Fatal(err)
			}
			_, err = o.ReceiveChannelEvent(t.Context(), "test", model.ChannelEvent{EventID: "batch", MessageIDs: []string{"msg"}, ReplyToID: "msg", Text: "Check the build.", Conversation: model.ChannelConversation{ID: "room", Kind: "group"}, Sender: model.ChannelSender{ID: "alex"}})
			if err != nil {
				t.Fatal(err)
			}
			deadline := time.Now().Add(10 * time.Second)
			for time.Now().Before(deadline) {
				items, _, err := d.ClaimChannelOutbox("test", 1)
				if err != nil {
					t.Fatal(err)
				}
				if len(items) > 0 {
					t.Logf("adapter claimed %s %q", items[0].Kind, items[0].Content)
					if items[0].Kind != "reply" || items[0].Content != tc.want {
						t.Fatalf("expected %q", tc.want)
					}
					return
				}
				time.Sleep(10 * time.Millisecond)
			}
			t.Fatal("no channel output")
		})
	}
}
