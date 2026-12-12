package server

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lyu-xg/terrace/internal/model"
)

func TestSendMessageReplyToValidationAndFlows(t *testing.T) {
	f := setup(t, nil, "")
	ws := f.ws(nil)
	p := f.project("ReplyTo Project", f.cfg.WorkspaceScanRoot)
	coordPath := "/api/threads/" + p.Coordinator.ID

	worker, err := f.store.CreateThread(model.Thread{
		ProjectID: p.Project.ID, Title: "Sibling Worker", Driver: "codex", Model: f.cfg.DefaultModelForDriver("codex"),
	})
	must(t, err)

	longContent := strings.Repeat("甲", 420)
	targetAssistant, err := f.store.CreateMessage(model.Message{
		ThreadID: p.Coordinator.ID, Role: "assistant", AuthorLabel: "claude:sonnet",
		Content: longContent, Status: "done",
		ToolCalls: []model.ToolCall{{Name: "read", Output: "heavy", Status: "done"}},
	}, nil)
	must(t, err)

	targetNoAuthorAssistant, err := f.store.CreateMessage(model.Message{
		ThreadID: p.Coordinator.ID, Role: "assistant", AuthorLabel: "", Content: "Assistant body", Status: "done",
	}, nil)
	must(t, err)
	targetNoAuthorUser, err := f.store.CreateMessage(model.Message{
		ThreadID: p.Coordinator.ID, Role: "user", AuthorLabel: "", Content: "User body", Status: "done",
	}, nil)
	must(t, err)
	targetNoAuthorWorker, err := f.store.CreateMessage(model.Message{
		ThreadID: p.Coordinator.ID, Role: "worker_report", AuthorLabel: "", Content: "Worker report body", Status: "done",
	}, nil)
	must(t, err)
	otherThreadMsg, err := f.store.CreateMessage(model.Message{
		ThreadID: worker.ID, Role: "assistant", AuthorLabel: "Secret Worker", Content: "Cross-thread secret", Status: "done",
	}, nil)
	must(t, err)

	// 1. Validation rejections (HTTP 400): empty/missing/cross-thread message_id, negative block_index, empty content+attachments.
	f.request("POST", coordPath+"/messages", response{
		"content": "hi", "reply_to": response{"message_id": ""},
	}, 400)
	f.request("POST", coordPath+"/messages", response{
		"content": "hi", "reply_to": response{"message_id": "   "},
	}, 400)
	f.request("POST", coordPath+"/messages", response{
		"content": "hi", "reply_to": response{"message_id": "msg_nonexistent"},
	}, 400)
	f.request("POST", coordPath+"/messages", response{
		"content": "hi", "reply_to": response{"message_id": otherThreadMsg.ID, "excerpt": "leak?"},
	}, 400)
	f.request("POST", coordPath+"/messages", response{
		"content": "hi", "reply_to": response{"message_id": targetAssistant.ID, "block_index": -1, "excerpt": "bad"},
	}, 400)
	f.request("POST", coordPath+"/messages", response{
		"content": "   ", "reply_to": response{"message_id": targetAssistant.ID, "excerpt": "no body"},
	}, 400)

	// 2. Authoritative author_label override, control/bidi sanitization (keeping emoji ZWJ), block_index=0, pure Message.Content, prompt injection, and WS broadcast.
	start := decodeResponse[response](t, f.request("POST", coordPath+"/messages", response{
		"content": "同意",
		"reply_to": response{
			"message_id":   targetAssistant.ID,
			"block_index":  0,
			"excerpt":      "  \x00Hello\u202e\x07\tWorld 👨‍👩‍👧‍👦\r\nLine 2\x1b  ",
			"author_label": "Spoofed Admin",
		},
	}, 200))
	eq(t, start["action"], any("started"))

	createdEv := event(t, ws, "message.created", func(data response) bool {
		msg, _ := data["message"].(map[string]any)
		return data["thread_id"] == p.Coordinator.ID && msg["role"] == "user"
	})
	evMsg := createdEv.Data["message"].(map[string]any)
	eq(t, evMsg["content"], any("同意"))
	evReply := evMsg["reply_to"].(map[string]any)
	eq(t, evReply["message_id"], any(targetAssistant.ID))
	eq(t, evReply["block_index"], any(float64(0)))
	eq(t, evReply["excerpt"], any("Hello World 👨‍👩‍👧‍👦\nLine 2"))
	eq(t, evReply["author_label"], any("claude:sonnet"))

	req1 := receiveRun(t, f.run)
	wantPrompt1 := "[Replying to a user-quoted excerpt from claude:sonnet (message " + targetAssistant.ID + "):\n" +
		"> Hello World 👨‍👩‍👧‍👦\n" +
		"> Line 2\n" +
		"]\n\n同意"
	eq(t, req1.Prompt, wantPrompt1)

	waitTurnSettled := func(answer string) {
		t.Helper()
		event(t, ws, "message.done", func(data response) bool {
			msg, _ := data["message"].(map[string]any)
			return data["thread_id"] == p.Coordinator.ID && msg["content"] == answer
		})
		event(t, ws, "thread.updated", func(data response) bool {
			thread, _ := data["thread"].(map[string]any)
			return thread["id"] == p.Coordinator.ID && thread["status"] == "idle"
		})
	}

	// 3. While active, test mode="queue" with invisible-only excerpt (U+200B/BOM fallback to first 300 runes) + WS queue.updated broadcast.
	queuedResp := decodeResponse[response](t, f.request("POST", coordPath+"/messages", response{
		"content": "继续下一步",
		"mode":    "queue",
		"reply_to": response{
			"message_id":   targetAssistant.ID,
			"excerpt":      "  \u200b\ufeff\x00\t\n ",
			"author_label": "Ignored",
		},
	}, 200))
	eq(t, queuedResp["action"], any("queued"))
	queuedItem := queuedResp["queued_item"].(map[string]any)
	queuedReply := queuedItem["reply_to"].(map[string]any)
	eq(t, queuedReply["message_id"], any(targetAssistant.ID))
	eq(t, queuedReply["author_label"], any("claude:sonnet"))
	eq(t, len([]rune(queuedReply["excerpt"].(string))), 300)
	eq(t, queuedReply["excerpt"], any(strings.Repeat("甲", 300)))

	event(t, ws, "queue.updated", func(data response) bool {
		if data["thread_id"] != p.Coordinator.ID {
			return false
		}
		q, _ := data["queue"].([]any)
		if len(q) != 1 {
			return false
		}
		item, _ := q[0].(map[string]any)
		ref, _ := item["reply_to"].(map[string]any)
		return ref != nil && ref["message_id"] == targetAssistant.ID && ref["author_label"] == "claude:sonnet"
	})

	// 4. While active, test mode="steer" with >1200-rune excerpt truncation and role fallback author_label ("Worker").
	steerResp := decodeResponse[response](t, f.request("POST", coordPath+"/messages", response{
		"content": "先改这段",
		"mode":    "steer",
		"reply_to": response{
			"message_id":   targetNoAuthorWorker.ID,
			"block_index":  4,
			"excerpt":      strings.Repeat("乙", 1500),
			"author_label": "ClientOverride",
		},
	}, 200))
	eq(t, steerResp["action"], any("steered"))

	reqSteer := receiveRun(t, f.run)
	if !strings.Contains(reqSteer.Prompt, "[User Steered Mid-Turn]") ||
		!strings.Contains(reqSteer.Prompt, "[Replying to a user-quoted excerpt from Worker (message "+targetNoAuthorWorker.ID+"):") ||
		!strings.Contains(reqSteer.Prompt, "> "+strings.Repeat("乙", 1200)+"\n]\n\n先改这段") {
		t.Fatalf("steered prompt mismatch: %q", reqSteer.Prompt)
	}
	f.run.finish <- "Steered answer"

	// Queued turn now runs automatically with its 300-rune fallback excerpt.
	reqQueued := receiveRun(t, f.run)
	if !strings.Contains(reqQueued.Prompt, "> "+strings.Repeat("甲", 300)+"\n]\n\n继续下一步") {
		t.Fatalf("queued turn prompt mismatch: %q", reqQueued.Prompt)
	}
	f.run.finish <- "Queued answer"
	waitTurnSettled("Queued answer")

	// 5. Attachment-only message + reply_to, plus role fallbacks ("Assistant", "You"), and legacy malformed tool_calls_json tolerance.
	attPath := filepath.Join(f.cfg.UploadsDir, p.Project.ID, "spec.txt")
	must(t, os.MkdirAll(filepath.Dir(attPath), 0700))
	must(t, os.WriteFile(attPath, []byte("attachment body"), 0600))
	att, err := f.store.AddAttachment(model.Attachment{
		ProjectID: p.Project.ID, ThreadID: p.Coordinator.ID,
		Filename: "spec.txt", MimeType: "text/plain", SizeBytes: 15, FilePath: attPath,
	})
	must(t, err)

	attResp := decodeResponse[response](t, f.request("POST", coordPath+"/messages", response{
		"content":        "",
		"attachment_ids": []string{att.ID},
		"reply_to": response{
			"message_id": targetNoAuthorAssistant.ID,
			"excerpt":    "See attached spec",
		},
	}, 200))
	eq(t, attResp["action"], any("started"))
	reqAtt := receiveRun(t, f.run)
	if !strings.Contains(reqAtt.Prompt, "[Replying to a user-quoted excerpt from Assistant (message "+targetNoAuthorAssistant.ID+"):\n> See attached spec\n]\n\n[User Attached Files") {
		t.Fatalf("attachment-only reply prompt mismatch: %q", reqAtt.Prompt)
	}
	f.run.finish <- "Checked attachment"
	waitTurnSettled("Checked attachment")

	// Role fallback for user message ("You").
	f.request("POST", coordPath+"/messages", response{
		"content":  "Follow up on my own point",
		"reply_to": response{"message_id": targetNoAuthorUser.ID},
	}, 200)
	reqUser := receiveRun(t, f.run)
	if !strings.Contains(reqUser.Prompt, "[Replying to a user-quoted excerpt from You (message "+targetNoAuthorUser.ID+"):\n> User body\n]\n\nFollow up on my own point") {
		t.Fatalf("user role fallback prompt mismatch: %q", reqUser.Prompt)
	}
	f.run.finish <- "Ack"
	waitTurnSettled("Ack")

	// Replying to an empty-content message drops fabricated client excerpt rather than misattributing text.
	emptyTarget, err := f.store.CreateMessage(model.Message{
		ThreadID: p.Coordinator.ID, Role: "assistant", AuthorLabel: "Assistant", Content: "", Status: "done",
	}, nil)
	must(t, err)
	f.request("POST", coordPath+"/messages", response{
		"content":  "Commenting on empty attachment message",
		"reply_to": response{"message_id": emptyTarget.ID, "excerpt": "Fabricated quote"},
	}, 200)
	reqEmpty := receiveRun(t, f.run)
	eq(t, reqEmpty.Prompt, "[Replying to a user-quoted excerpt from Assistant (message "+emptyTarget.ID+")]\n\nCommenting on empty attachment message")
	f.run.finish <- "Ack empty"
	waitTurnSettled("Ack empty")

	// 6. Verify page refresh (default GET /api/threads/{id} using ListMessagesSummary) retains reply_to while keeping Message.Content pure.
	refreshed := decodeResponse[struct {
		Messages []model.Message `json:"messages"`
	}](t, f.request("GET", coordPath, nil, 200))
	byContent := map[string]model.Message{}
	for _, m := range refreshed.Messages {
		if m.Role == "user" {
			byContent[m.Content] = m
		}
	}
	mDirect := byContent["同意"]
	if mDirect.ReplyTo == nil || mDirect.ReplyTo.MessageID != targetAssistant.ID || mDirect.ReplyTo.BlockIndex == nil || *mDirect.ReplyTo.BlockIndex != 0 ||
		mDirect.ReplyTo.AuthorLabel != "claude:sonnet" || mDirect.ReplyTo.Excerpt != "Hello World 👨‍👩‍👧‍👦\nLine 2" {
		t.Fatalf("refreshed direct reply_to mismatch: %+v", mDirect.ReplyTo)
	}
	mSteer := byContent["先改这段"]
	if mSteer.ReplyTo == nil || mSteer.ReplyTo.AuthorLabel != "Worker" || len([]rune(mSteer.ReplyTo.Excerpt)) != 1200 || mSteer.ReplyTo.BlockIndex == nil || *mSteer.ReplyTo.BlockIndex != 4 {
		t.Fatalf("refreshed steer reply_to mismatch: %+v", mSteer.ReplyTo)
	}
	mQueued := byContent["继续下一步"]
	if mQueued.ReplyTo == nil || mQueued.ReplyTo.AuthorLabel != "claude:sonnet" || len([]rune(mQueued.ReplyTo.Excerpt)) != 300 {
		t.Fatalf("refreshed queued reply_to mismatch: %+v", mQueued.ReplyTo)
	}
	mAtt := byContent[""]
	if mAtt.ReplyTo == nil || mAtt.ReplyTo.AuthorLabel != "Assistant" || len(mAtt.Attachments) != 1 {
		t.Fatalf("refreshed attachment-only reply_to mismatch: %+v, attachments=%+v", mAtt.ReplyTo, mAtt.Attachments)
	}
	mUserRef := byContent["Follow up on my own point"]
	if mUserRef.ReplyTo == nil || mUserRef.ReplyTo.AuthorLabel != "You" || mUserRef.ReplyTo.Excerpt != "User body" {
		t.Fatalf("refreshed user-fallback reply_to mismatch: %+v", mUserRef.ReplyTo)
	}
}
