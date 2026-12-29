package db

import (
	"database/sql/driver"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/lyu-xg/terrace/internal/model"
	"modernc.org/sqlite"
)

const crashExit = 86

func claimCrashFixture(t *testing.T, d *Database, thread string) {
	t.Helper()
	q, err := d.PeekNextQueuedTurn(thread)
	if err != nil || q == nil {
		t.Fatalf("missing queued input: %v", err)
	}
	_, _, err = d.CreateChannelTurn(model.Message{ID: "assistant", ThreadID: thread, Role: "assistant", Status: "streaming", ChannelOrigin: q.ChannelOrigin.Inherit()},
		&model.Message{ThreadID: thread, Role: "user"}, []string{q.ID}, nil)
	if err != nil {
		t.Fatal(err)
	}
}

// The child exits without unwinding Go defers or closing SQLite. Its TEMP
// triggers run on the same writer connection as the production transactions.
func TestChannelProcessCrash(t *testing.T) {
	if point := os.Getenv("TERRACE_TEST_CHANNEL_CRASH_POINT"); point != "" {
		err := sqlite.RegisterScalarFunction("channel_fixture_exit", 0, func(*sqlite.FunctionContext, []driver.Value) (driver.Value, error) {
			os.Exit(crashExit)
			return nil, nil
		})
		if err != nil {
			t.Fatal(err)
		}
		d, err := Open("test.db", "")
		if err != nil {
			t.Fatal(err)
		}
		c, err := d.GetCoordinatorThread("fixture")
		if err != nil || c == nil {
			t.Fatal(c, err)
		}
		switch point {
		case "between-input-and-assistant":
			_, err = d.conn.Exec("CREATE TEMP TRIGGER crash BEFORE INSERT ON main.messages WHEN NEW.role='assistant' BEGIN SELECT channel_fixture_exit(); END")
			if err != nil {
				t.Fatal(err)
			}
			claimCrashFixture(t, d, c.ID)
		case "before-final-commit", "after-final-commit":
			if point == "before-final-commit" {
				_, err = d.conn.Exec("CREATE TEMP TRIGGER crash AFTER INSERT ON main.channel_outbox BEGIN SELECT channel_fixture_exit(); END")
				if err != nil {
					t.Fatal(err)
				}
			}
			done := "done"
			err = d.UpdateMessage("assistant", model.MessagePatch{Status: &done, ChannelFinish: &model.ChannelFinish{Kind: "reply", Content: "Finished."}})
			if err != nil {
				t.Fatal(err)
			}
			if point == "after-final-commit" {
				os.Exit(crashExit)
			}
		}
		t.Fatal("crash boundary was not reached")
	}
	for _, point := range []string{"between-input-and-assistant", "before-final-commit", "after-final-commit"} {
		t.Run(point, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "test.db")
			d, err := Open(path, "")
			if err != nil {
				t.Fatal(err)
			}
			_, c, err := d.CreateProject(model.Project{ID: "fixture", Name: "Fixture", WorkspacePath: dir})
			if err != nil {
				t.Fatal(err)
			}
			_, err = d.CreateChannelBinding(model.ChannelBinding{ProjectID: "fixture", ThreadID: c.ID, AdapterID: "mock", ConversationID: "room", ConversationKind: "group"}, false)
			if err != nil {
				t.Fatal(err)
			}
			e := model.ChannelEvent{EventID: "batch", MessageIDs: []string{"first"}, ReplyToID: "first", Conversation: model.ChannelConversation{ID: "room", Kind: "group"}, Sender: model.ChannelSender{ID: "alex"}, Text: "Check."}
			if _, err = d.AcceptChannelEvent("mock", e, nil); err != nil {
				t.Fatal(err)
			}
			if point != "between-input-and-assistant" {
				claimCrashFixture(t, d, c.ID)
			}
			if err = d.Close(); err != nil {
				t.Fatal(err)
			}
			binary, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			cmd := exec.CommandContext(t.Context(), binary, "-test.run=^TestChannelProcessCrash$")
			cmd.Dir = dir
			cmd.Env = append(os.Environ(), "TERRACE_TEST_CHANNEL_CRASH_POINT="+point)
			output, err := cmd.CombinedOutput()
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != crashExit {
				t.Fatalf("child missed %s: %v, %s", point, err, output)
			}
			d, err = Open(path, "")
			if err != nil {
				t.Fatal(err)
			}
			defer d.Close()
			if r, err := d.AcceptChannelEvent("mock", e, nil); err != nil || r.Status != "duplicate" {
				t.Fatal(r, err)
			}
			messages, err := d.ListMessages(c.ID, 10)
			if err != nil {
				t.Fatal(err)
			}
			if point == "between-input-and-assistant" {
				if len(messages) != 0 {
					t.Fatalf("partial input transcript: %+v", messages)
				}
				claimCrashFixture(t, d, c.ID)
			} else {
				want := "streaming"
				if point == "after-final-commit" {
					want = "done"
				}
				if len(messages) != 2 || messages[1].Status != want {
					t.Fatal(messages)
				}
			}
			for range 2 {
				if err := d.ResetRunningThreadsOnBoot(); err != nil {
					t.Fatal(err)
				}
			}
			items, _, err := d.ClaimChannelOutbox("mock", 20)
			if err != nil || len(items) != 1 {
				t.Fatal(items, err)
			}
			want := "turn_failed"
			if point == "after-final-commit" {
				want = "reply"
			}
			if items[0].Kind != want || items[0].Target.ReplyToID != "first" {
				t.Fatal(items)
			}
			if _, _, err = d.AckChannelOutbox("mock", items[0].ID, model.ChannelAck{Status: "sent", LeaseID: items[0].LeaseID}); err != nil {
				t.Fatal(err)
			}
			if more, _, err := d.ClaimChannelOutbox("mock", 20); err != nil || len(more) != 0 {
				t.Fatal(more, err)
			}
		})
	}
}

func TestChannelCrashedWorkerAndReport(t *testing.T) {
	d, _, e := channelFixture(t)
	r, err := d.AcceptChannelEvent("mock", e, nil)
	if err != nil {
		t.Fatal(err)
	}
	q, err := d.GetQueuedTurn(r.ThreadID, r.QueueID)
	if err != nil {
		t.Fatal(err)
	}
	worker, err := d.CreateThread(model.Thread{ProjectID: q.ProjectID, ParentThreadID: &r.ThreadID, Role: "worker"})
	if err != nil {
		t.Fatal(err)
	}
	origin := q.ChannelOrigin.Inherit()
	if _, _, err = d.CreateChannelTurn(model.Message{ThreadID: worker.ID, Role: "assistant", Status: "streaming", ChannelOrigin: origin}, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	if err = d.ResetRunningThreadsOnBoot(); err != nil {
		t.Fatal(err)
	}
	if items, _, err := d.ClaimChannelOutbox("mock", 1); err != nil || len(items) != 0 {
		t.Fatal(items, err)
	}
	updates, err := d.ListCoordinatorUpdates(r.ThreadID)
	if err != nil || len(updates) != 1 {
		t.Fatal(updates, err)
	}
	ids := []string{updates[0].ID}
	report, _, err := d.CreateChannelTurn(model.Message{ThreadID: r.ThreadID, Role: "assistant", Status: "streaming", ChannelOrigin: origin},
		&model.Message{ThreadID: r.ThreadID, Role: "worker_report", ChannelOrigin: origin, CoordinatorUpdateIDs: ids}, nil, ids)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err = d.ResetRunningThreadsOnBoot(); err != nil {
			t.Fatal(err)
		}
	}
	if updates, err := d.ListCoordinatorUpdates(r.ThreadID); err != nil || len(updates) != 0 {
		t.Fatal(updates, err)
	}
	if items, _, err := d.ClaimChannelOutbox("mock", 1); err != nil || len(items) != 0 {
		t.Fatal(items, err)
	}
	m, err := d.GetThreadMessage(r.ThreadID, report.ID)
	if err != nil || m.ChannelOrigin.Outbound == nil || m.ChannelOrigin.Outbound.SilentReason != "interrupted" {
		t.Fatal(m, err)
	}
}
