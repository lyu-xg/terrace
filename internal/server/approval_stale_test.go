package server

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lyu-xg/terrace/internal/config"
	"github.com/lyu-xg/terrace/internal/mcp"
	"github.com/lyu-xg/terrace/internal/model"
)

func staleApprovalFixture(t *testing.T) (*fixture, *model.Thread) {
	t.Helper()
	f := setup(t, func(cfg *config.Config) {
		cfg.RequireSSO = true
		cfg.TrustedProxies = []string{"127.0.0.1/32"}
		cfg.ExpectedOrigin = "https://test.example"
	}, "")
	_, coord, err := f.store.CreateProject(model.Project{
		Name: "Release", WorkspacePath: f.cfg.WorkspaceScanRoot, ApprovalMode: model.ApprovalModeStandard,
	})
	must(t, err)
	return f, coord
}

func postApprovalTest(t *testing.T, f *fixture, path, body string, status int) response {
	t.Helper()
	data, _ := f.raw(http.MethodPost, path,
		strings.NewReader(body), map[string]string{"X-SSO-User": "Reviewer", "X-SSO-Sub": "sso:reviewer", "Origin": "https://test.example"}, status)
	return decodeResponse[response](t, data)
}

func decideTestCard(t *testing.T, f *fixture, card *model.Approval, body string, status int) response {
	t.Helper()
	return postApprovalTest(t, f, "/api/threads/"+card.ThreadID+"/approvals/"+card.ID+"/decision", body, status)
}

func TestApprovalStaleNewerMessage(t *testing.T) {
	for _, tc := range []struct{ sender, decision string }{
		{"web", "approved"}, {"web", "denied"}, {"owner", "approved"}, {"owner", "denied"},
		{"member", "approved"}, {"external", "approved"},
	} {
		t.Run(tc.sender+"/"+tc.decision, func(t *testing.T) {
			f, coord := staleApprovalFixture(t)
			if tc.sender != "web" {
				_, err := f.s.orch.BindChannel(model.ChannelBinding{ProjectID: coord.ProjectID, ThreadID: coord.ID,
					AdapterID: "mock", ConversationID: "room", ConversationKind: "group", RunningMode: "queue", OwnerIDs: []string{"owner"}}, true)
				must(t, err)
			}
			path := "/api/threads/" + coord.ID + "/messages"
			postApprovalTest(t, f, path, `{"content":"Prepare a draft."}`, 200)
			receiveRun(t, f.run)
			result, err := f.s.orch.DispatchMCPTool(t.Context(), mcp.Identity{ProjectID: coord.ProjectID, ThreadID: coord.ID, Role: coord.Role},
				"request_approval", map[string]any{"category": "external_message", "action": "Send external message", "target": "updates@example.test", "risk": "low"})
			must(t, err)
			a := result.(map[string]any)["approval"].(*model.Approval)
			f.run.finish <- "Awaiting review."
			var latest string
			if tc.sender == "web" {
				queued := postApprovalTest(t, f, path, `{"content":"Wait for my review."}`, 200)
				eq(t, queued["action"], any("queued"))
				latest = queued["queued_item"].(map[string]any)["id"].(string)
			} else {
				sender := model.ChannelSender{ID: tc.sender, Name: "Reviewer"}
				if tc.sender == "member" {
					sender.Tenant = "internal"
				}
				event, err := f.s.orch.ReceiveChannelEvent(t.Context(), "mock", model.ChannelEvent{
					EventID: "batch", MessageIDs: []string{"later"}, ReplyToID: "later", Text: "Wait for my review.",
					Conversation: model.ChannelConversation{ID: "room", Kind: "group"}, Sender: sender,
				})
				must(t, err)
				eq(t, event.Status, "accepted")
				latest = event.QueueID
			}
			if tc.sender == "member" || tc.sender == "external" {
				decideTestCard(t, f, a, `{"decision":"approved"}`, 200)
				return
			}
			conflict := decideTestCard(t, f, a, `{"decision":"approved","always_allow":true}`, 409)
			eq(t, conflict["code"], any("approval_stale"))
			eq(t, conflict["reason"], any("newer_user_message"))
			eq(t, conflict["latest_message_id"], any(latest))
			pending, err := f.store.GetThread(coord.ID)
			must(t, err)
			eq(t, pending.PendingRequest.Approval.Decision, "")
			rules, err := f.store.ListApprovalRules(coord.ProjectID)
			must(t, err)
			eq(t, len(rules), 0)
			queue, err := f.store.ListQueuedTurns(coord.ID)
			must(t, err)
			eq(t, len(queue), 1)
			eq(t, queue[0].ID, latest)
			body := `{"decision":"denied"}`
			if tc.decision == "approved" {
				body = `{"decision":"approved","acknowledge_stale":true,"always_allow":true}`
			}
			decided := decideTestCard(t, f, a, body, 200)
			eq(t, decided["approval"].(map[string]any)["decision"], any(tc.decision))
			receiveRun(t, f.run)
			f.run.finish <- "Decision received."
		})
	}
}

func TestApprovalStaleWorktreeHead(t *testing.T) {
	for _, tc := range []struct {
		category, change string
	}{{"git_push", "commit"}, {"history_rewrite", "missing"}, {"git_push", "unchanged"}} {
		t.Run(tc.change, func(t *testing.T) {
			setFixtureGitIdentity(t)
			f, coord := staleApprovalFixture(t)
			root := f.cfg.WorkspaceScanRoot
			must(t, f.wm.InitGitRepo(root))
			checkout := filepath.Join(t.TempDir(), "release")
			gitReviewTest(t, root, "worktree", "add", "-b", "release", checkout)
			subdir := filepath.Join(checkout, "docs")
			must(t, os.Mkdir(subdir, 0700))
			worker, err := f.store.CreateThread(model.Thread{ProjectID: coord.ProjectID, WorkspaceMode: "worktree",
				Workdir: subdir, CheckoutPath: checkout, BranchName: "release", BaseBranch: "main"})
			must(t, err)
			expected := reviewCommit(t, checkout, "notes.txt", "First draft")
			if tc.change == "unchanged" {
				coord, err = f.store.CreateThread(model.Thread{ProjectID: coord.ProjectID, Role: "coordinator", WorkspaceMode: "worktree",
					Workdir: checkout, CheckoutPath: checkout, BranchName: "release", BaseBranch: "main"})
				must(t, err)
			}
			_, err = f.s.orch.SubmitUserMessage(t.Context(), coord.ID, "Prepare release", "", nil, "", "", "auto")
			must(t, err)
			receiveRun(t, f.run)
			id := mcp.Identity{ThreadID: coord.ID, ProjectID: coord.ProjectID, Role: coord.Role}
			args := map[string]any{"category": tc.category, "action": "Publish release", "target": checkout, "risk": "high",
				"preview": map[string]any{"_head_sha": "forged"}}
			if _, err := f.s.orch.DispatchMCPTool(t.Context(), id, "request_approval", args); err == nil {
				t.Fatal("accepted server-reserved preview field")
			}
			args["preview"] = map[string]any{"title": "Release notes"}
			if tc.change == "commit" {
				args["target"] = "upstream +refs/heads/release:refs/heads/public"
			}
			if tc.change == "missing" {
				args["target"] = subdir + "/"
			}
			if tc.change == "unchanged" {
				delete(args, "preview")
				args["target"] = "origin"
			}
			result, err := f.s.orch.DispatchMCPTool(t.Context(), id, "request_approval", args)
			must(t, err)
			card := result.(map[string]any)["approval"].(*model.Approval)
			eq(t, card.HeadSHA, expected)
			if tc.change == "unchanged" {
				eq(t, card.HeadThreadID, coord.ID)
				eq(t, card.Preview, nil)
			} else {
				eq(t, card.HeadThreadID, worker.ID)
				eq(t, card.Preview.Title, "Release notes")
			}
			decision := `{"decision":"approved"}`
			if tc.change != "unchanged" {
				current := ""
				if tc.change == "commit" {
					current = reviewCommit(t, checkout, "notes.txt", "Second draft")
				} else {
					must(t, os.Rename(checkout, checkout+"-moved"))
				}
				postApprovalTest(t, f, "/api/threads/"+coord.ID+"/messages", `{"content":"Wait."}`, 200)
				for _, body := range []string{decision, `{"decision":"approved","acknowledge_stale":true}`} {
					conflict := decideTestCard(t, f, card, body, 409)
					eq(t, conflict["code"], any("approval_stale"))
					eq(t, conflict["reason"], any("branch_head_changed"))
					eq(t, conflict["expected_head"], any(expected))
					eq(t, conflict["current_head"], any(current))
				}
				decision = `{"decision":"denied"}`
			}
			decideTestCard(t, f, card, decision, 200)
			f.run.finish <- "Review requested."
			receiveRun(t, f.run)
			f.run.finish <- "Decision received."
		})
	}
}
