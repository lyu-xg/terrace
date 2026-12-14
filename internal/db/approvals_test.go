package db

import (
	"errors"
	"testing"
	"time"

	"github.com/lyu-xg/terrace/internal/model"
)

func approvalFixture(t *testing.T) (*Database, *model.Project, *model.Thread, model.ApprovalActor) {
	t.Helper()
	d := openTestDB(t)
	project, worker, err := d.CreateProject(model.Project{Name: "Approvals", ApprovalMode: model.ApprovalModeStandard})
	check(t, err)
	return d, project, worker, model.ApprovalActor{Name: "Direct user", Subject: "test:user"}
}

func recordApproval(t *testing.T, d *Database, thread *model.Thread, intent model.ApprovalIntent) *model.Approval {
	t.Helper()
	source, err := d.CreateMessage(model.Message{ThreadID: thread.ID, Role: "assistant", Content: "Approval fixture"}, nil)
	check(t, err)
	approval, _, err := d.RequestApproval(model.Approval{
		ApprovalIntent: intent, ThreadID: thread.ID, ProjectID: thread.ProjectID, SourceMessageID: source.ID,
	}, model.PendingCoordinatorUpdate{}, nil, true)
	check(t, err)
	return approval
}

func TestApprovalRuleMatchingExpiryAndRevocation(t *testing.T) {
	d, project, thread, actor := approvalFixture(t)
	intent := model.ApprovalIntent{Category: "external_message", Action: "Send external message",
		Target: "team@example.test", Scope: "once", Risk: "medium"}
	glob, err := d.CreateApprovalRule(model.ApprovalRule{
		ProjectID: project.ID, Category: intent.Category, MatchMode: "glob", TargetPattern: "*@example.test",
	}, actor)
	check(t, err)
	exact, err := d.CreateApprovalRule(model.ApprovalRule{
		ProjectID: project.ID, Category: intent.Category, MatchMode: "exact", TargetPattern: intent.Target,
		ExpiresAt: time.Now().Add(time.Hour).Format(time.RFC3339),
	}, actor)
	check(t, err)
	auto := recordApproval(t, d, thread, intent)
	equal(t, auto.Decision, "approved")
	equal(t, auto.RuleID, exact.ID)
	equal(t, auto.DecidedBySubject, actor.Subject)
	equal(t, auto.DecisionSource, "project_rule")
	persisted, err := d.ListThreadApprovals(thread.ID)
	check(t, err)
	equal(t, len(persisted), 1)
	equal(t, persisted[0].RuleID, exact.ID)

	_, err = d.conn.Exec("UPDATE approval_rules SET expires_at=? WHERE id=?", time.Now().Add(-time.Hour).Format(time.RFC3339), exact.ID)
	check(t, err)
	auto = recordApproval(t, d, thread, intent)
	equal(t, auto.RuleID, glob.ID)
	_, err = d.RevokeApprovalRule(project.ID, glob.ID, actor)
	check(t, err)
	rules, err := d.ListApprovalRules(project.ID)
	check(t, err)
	equal(t, len(rules), 2)
	if rules[1].RevokedAt == "" {
		t.Fatal("revocation was not recorded")
	}
	ask := recordApproval(t, d, thread, intent)
	equal(t, ask.Decision, "")
}

func TestApprovalHighRiskAlwaysPending(t *testing.T) {
	for _, category := range []string{"git_push", "history_rewrite", "paid_compute", "production_restart"} {
		t.Run(category, func(t *testing.T) {
			d, project, thread, actor := approvalFixture(t)
			intent := model.ApprovalIntent{Category: category, Action: "Do high-risk action", Target: "example-host",
				Risk: "low", Scope: "project_rule"}
			if _, err := d.CreateApprovalRule(model.ApprovalRule{ProjectID: project.ID, Category: category,
				TargetPattern: intent.Target, MatchMode: "exact"}, actor); err == nil {
				t.Fatal("high-risk rule accepted")
			}
			// A pre-existing matching row must still have no authority.
			_, err := d.conn.Exec(`INSERT INTO approval_rules (id, project_id, category, target_pattern, match_mode,
				max_risk, created_by, created_by_subject, created_at) VALUES ('test-rule', ?, ?, ?, 'exact', 'medium', ?, ?, ?)`,
				project.ID, category, intent.Target, actor.Name, actor.Subject, now())
			check(t, err)
			a := recordApproval(t, d, thread, intent)
			equal(t, a.Decision, "")
			equal(t, a.Risk, "high")
			equal(t, a.Scope, "once")
			if _, _, _, err := d.DecideApproval(thread.ID, a.ID, "approved", true, actor); !errors.Is(err, model.ErrApprovalConflict) {
				t.Fatalf("high-risk request accepted always-allow: %v", err)
			}
		})
	}
}

func TestApprovalRuleFromDecisionIsAtomicAndIdempotent(t *testing.T) {
	d, project, thread, actor := approvalFixture(t)
	intent := model.ApprovalIntent{Category: "external_message", Action: "Send external message",
		Target: "team@example.test", Risk: "low", Scope: "once"}
	a := recordApproval(t, d, thread, intent)
	if _, _, _, err := d.DecideApproval(thread.ID, "stale-id", "approved", true, actor); !errors.Is(err, model.ErrApprovalUnavailable) {
		t.Fatalf("stale id: %v", err)
	}
	if _, _, _, err := d.DecideApproval(thread.ID, a.ID, "approved", true, model.ApprovalActor{}); !errors.Is(err, model.ErrApprovalUnavailable) {
		t.Fatalf("empty actor accepted: %v", err)
	}
	decided, _, changed, err := d.DecideApproval(thread.ID, a.ID, "approved", true, actor)
	check(t, err)
	equal(t, changed, true)
	equal(t, decided.DecisionScope, "project_rule")
	if decided.RuleID == "" {
		t.Fatal("no rule was logged")
	}
	again, _, changed, err := d.DecideApproval(thread.ID, a.ID, "approved", true, actor)
	check(t, err)
	equal(t, changed, false)
	equal(t, again.RuleID, decided.RuleID)
	if _, _, _, err := d.DecideApproval(thread.ID, a.ID, "denied", false, actor); !errors.Is(err, model.ErrApprovalConflict) {
		t.Fatalf("conflicting second tap accepted: %v", err)
	}
	rules, err := d.ListApprovalRules(project.ID)
	check(t, err)
	equal(t, len(rules), 1)
	queue, err := d.ListQueuedTurns(thread.ID)
	check(t, err)
	equal(t, len(queue), 1)
	equal(t, queue[0].RequestID, a.ID)
	check(t, d.ResetRunningThreadsOnBoot())
	thread, err = d.GetThread(thread.ID)
	check(t, err)
	equal(t, thread.PendingRequest.Status, "answering")
	equal(t, thread.PendingRequest.Approval.Decision, "approved")
}

func TestApprovalScopedGrantAndProjectIsolation(t *testing.T) {
	d, project, thread, actor := approvalFixture(t)
	intent := model.ApprovalIntent{Category: "external_message", Action: "Send external message",
		Target: "fixture@example.test", Risk: "low", Scope: "thread"}
	a := recordApproval(t, d, thread, intent)
	_, _, _, err := d.DecideApproval(thread.ID, a.ID, "approved", false, actor)
	check(t, err)
	// Simulate the reply being claimed and the assistant process dropping.
	queued, err := d.GetQueuedRequestReply(thread.ID, a.ID)
	check(t, err)
	recorded, err := d.CreateMessage(model.Message{ThreadID: thread.ID, Role: "user"}, []string{queued.ID})
	check(t, err)
	check(t, d.ResetRunningThreadsOnBoot())
	recovered, err := d.GetQueuedRequestReply(thread.ID, a.ID)
	check(t, err)
	replayed, err := d.CreateMessage(model.Message{ThreadID: thread.ID, Role: "user"}, []string{recovered.ID})
	check(t, err)
	equal(t, replayed.ID, recorded.ID)

	// Once delivery starts Terrace cannot safely repeat an external action.
	check(t, d.StartApprovalDelivery(thread.ID, a.ID))
	check(t, d.ResetRunningThreadsOnBoot())
	fresh, err := d.GetThread(thread.ID)
	check(t, err)
	if fresh.PendingRequest != nil {
		t.Fatal("interrupted delivery reopened an already-decided approval")
	}
	records, err := d.ListThreadApprovals(thread.ID)
	check(t, err)
	equal(t, records[0].DeliveryInterrupted, true)

	auto := recordApproval(t, d, thread, intent)
	equal(t, auto.GrantRequestID, a.ID)
	equal(t, auto.DecisionScope, "thread")
	_, other, err := d.CreateProject(model.Project{Name: "Different project", ApprovalMode: model.ApprovalModeStandard})
	check(t, err)
	_, err = d.CreateApprovalRule(model.ApprovalRule{ProjectID: project.ID, Category: intent.Category,
		TargetPattern: intent.Target, MatchMode: "exact"}, actor)
	check(t, err)
	pending := recordApproval(t, d, other, intent)
	equal(t, pending.Decision, "")
}

func TestProjectPolicyWritesCompletedApprovalAndPreservesRulePrecedence(t *testing.T) {
	d, project, thread, actor := approvalFixture(t)
	mode := model.ApprovalModeAutoAll
	_, err := d.UpdateProject(project.ID, model.ProjectPatch{ApprovalMode: &mode})
	check(t, err)
	intent := model.ApprovalIntent{Category: "external_message", Action: "Send external message",
		Target: "fixture@example.test", Scope: "once", Risk: "medium"}
	rule, err := d.CreateApprovalRule(model.ApprovalRule{
		ProjectID: project.ID, Category: intent.Category, MatchMode: "exact", TargetPattern: intent.Target,
	}, actor)
	check(t, err)
	granted := recordApproval(t, d, thread, intent)
	equal(t, granted.RuleID, rule.ID)
	equal(t, granted.DecisionSource, "project_rule")

	intent.Target = "another@example.test"
	policy := recordApproval(t, d, thread, intent)
	equal(t, policy.Decision, "approved")
	equal(t, policy.DecisionSource, "project_policy")
	equal(t, policy.DecisionScope, "project_policy")
	equal(t, policy.DecidedBy, "policy:"+mode)
	equal(t, policy.DecidedBySubject, "")
	var status string
	check(t, d.conn.QueryRow("SELECT status FROM thread_requests WHERE id=?", policy.ID).Scan(&status))
	equal(t, status, "completed")
	current, err := d.GetThread(thread.ID)
	check(t, err)
	equal(t, current.PendingRequest == nil, true)
}

func TestRequestApprovalWithPendingCoordinatorClarification(t *testing.T) {
	for _, tc := range []struct {
		name, mode, decisionSource string
	}{
		{name: "standing_rule", decisionSource: "project_rule"},
		{name: "auto_local", mode: model.ApprovalModeAutoLocal, decisionSource: "project_policy"},
		{name: "auto_all", mode: model.ApprovalModeAutoAll, decisionSource: "project_policy"},
		{name: "requires_coordinator"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, project, coordinator, actor := approvalFixture(t)
			worker, err := d.CreateThread(model.Thread{ProjectID: project.ID, Role: "worker", Title: "Fixture worker"})
			check(t, err)
			source, err := d.CreateMessage(model.Message{ThreadID: worker.ID, Role: "assistant"}, nil)
			check(t, err)
			before, err := d.UpsertThreadRequest(model.ThreadRequest{
				ProjectID: project.ID, ThreadID: worker.ID, SourceMessageID: source.ID,
				Kind: "clarification", Owner: "coordinator", Question: "Which build fixture should I use?", NotifyCoordinator: true,
			}, model.PendingCoordinatorUpdate{PayloadJSON: `{"summary":"Choose a build fixture"}`})
			check(t, err)
			clarification := before.PendingRequest

			intent := model.ApprovalIntent{Category: "external_message", Action: "Send external message",
				Target: "team@example.test", Scope: "once", Risk: "low"}
			if tc.mode == model.ApprovalModeAutoLocal {
				intent = model.ApprovalIntent{Category: "git_push", Action: "Push release branch",
					Target: "origin main", Scope: "once", Risk: "high"}
			}
			if tc.mode != "" {
				_, err := d.UpdateProject(project.ID, model.ProjectPatch{ApprovalMode: &tc.mode})
				check(t, err)
			}
			if tc.decisionSource == "project_rule" {
				_, err := d.CreateApprovalRule(model.ApprovalRule{
					ProjectID: project.ID, Category: intent.Category, TargetPattern: intent.Target, MatchMode: "exact",
				}, actor)
				check(t, err)
			}
			request := model.Approval{
				ApprovalIntent: intent, ThreadID: worker.ID, ProjectID: project.ID, SourceMessageID: source.ID,
			}
			update := model.PendingCoordinatorUpdate{PayloadJSON: `{"summary":"Request a build approval"}`}
			approval, fresh, err := d.RequestApproval(request, update, nil, true)
			check(t, err)

			records, err := d.ListThreadApprovals(worker.ID)
			check(t, err)

			requestStatus := func(id string) (status, summary string) {
				t.Helper()
				check(t, d.conn.QueryRow("SELECT status, resolution_summary FROM thread_requests WHERE id=?", id).Scan(&status, &summary))
				return status, summary
			}
			oldStatus, oldSummary := requestStatus(clarification.ID)

			updates, err := d.ListCoordinatorUpdates(coordinator.ID)
			check(t, err)
			equal(t, len(updates), 1)
			current, err := d.GetProject(project.ID)
			check(t, err)
			if tc.decisionSource != "" {
				equal(t, len(records), 1)
				equal(t, records[0].ID, approval.ID)
				approvalStatus, _ := requestStatus(approval.ID)
				equal(t, records[0].Decision, "approved")
				equal(t, records[0].DecisionSource, tc.decisionSource)
				equal(t, approvalStatus, "completed")
				equal(t, oldStatus, "pending")
				equal(t, oldSummary, "")
				equal(t, *fresh.PendingRequest, *clarification)
				equal(t, fresh.Status, "running")
				equal(t, current.NeedsInputCount, 0)
				equal(t, updates[0].RequestID, clarification.ID)
				return
			}

			equal(t, len(records), 0)
			equal(t, approval == nil, true)
			req := fresh.PendingRequest
			equal(t, req.Owner, "coordinator")
			equal(t, req.Kind, "authorization")
			equal(t, req.Status, "pending")
			equal(t, oldStatus, "dismissed")
			equal(t, oldSummary != "", true)
			equal(t, fresh.Status, "running")
			equal(t, current.NeedsInputCount, 0)
			equal(t, updates[0].RequestID, req.ID)
			retry, same, err := d.RequestApproval(request, update, nil, true)
			check(t, err)
			equal(t, retry == nil, true)
			equal(t, same.PendingRequest.ID, req.ID)
			request.Target = "other@example.test"
			if _, _, err := d.RequestApproval(request, update, nil, true); !errors.Is(err, model.ErrApprovalUnavailable) {
				t.Fatal(err)
			}
			updates, err = d.ListCoordinatorUpdates(coordinator.ID)
			check(t, err)
			equal(t, len(updates), 1)
		})
	}
}

func TestProjectApprovalModeDefaultAndBulkUpdate(t *testing.T) {
	d := openTestDB(t)
	defaultProj, _, err := d.CreateProject(model.Project{Name: "Default standard"})
	check(t, err)
	equal(t, defaultProj.ApprovalMode, model.ApprovalModeStandard)

	explicitAuto, _, err := d.CreateProject(model.Project{Name: "Explicit auto", ApprovalMode: model.ApprovalModeAutoAll})
	check(t, err)
	equal(t, explicitAuto.ApprovalMode, model.ApprovalModeAutoAll)

	invalidFallback, _, err := d.CreateProject(model.Project{Name: "Invalid fallback", ApprovalMode: "bogus"})
	check(t, err)
	equal(t, invalidFallback.ApprovalMode, model.ApprovalModeStandard)

	if _, err := d.UpdateAllProjectsApprovalMode("invalid"); err == nil {
		t.Fatal("expected error for invalid bulk approval mode")
	}
	updated, err := d.UpdateAllProjectsApprovalMode(model.ApprovalModeAutoLocal)
	check(t, err)
	equal(t, len(updated), 3)
	for _, p := range updated {
		equal(t, p.ApprovalMode, model.ApprovalModeAutoLocal)
	}
	listed, err := d.ListProjects()
	check(t, err)
	equal(t, len(listed), 3)
	for _, p := range listed {
		equal(t, p.ApprovalMode, model.ApprovalModeAutoLocal)
	}
}

func TestWorkerAuthorizationWithoutActiveOwner(t *testing.T) {
	d, project, desk, _ := approvalFixture(t)
	parent, err := d.CreateThread(model.Thread{ProjectID: project.ID, Role: "coordinator"})
	check(t, err)
	worker, err := d.CreateThread(model.Thread{ProjectID: project.ID, ParentThreadID: &parent.ID})
	check(t, err)
	source, err := d.CreateMessage(model.Message{ThreadID: worker.ID, Role: "assistant"}, nil)
	check(t, err)
	_, err = d.conn.Exec("UPDATE threads SET status='resolved' WHERE id=?", parent.ID)
	check(t, err)
	req := model.ThreadRequest{ProjectID: project.ID, ThreadID: worker.ID, SourceMessageID: source.ID, Kind: "authorization", Owner: "user", Question: "Sign-in required"}
	if _, err = d.UpsertThreadRequest(req, model.PendingCoordinatorUpdate{}); err == nil {
		t.Fatal("routed an orphaned blocker")
	}
	a := model.Approval{ProjectID: project.ID, ThreadID: worker.ID, SourceMessageID: source.ID, ApprovalIntent: model.ApprovalIntent{Category: "git_push", Action: "Push branch", Target: "origin example", Scope: "once", Risk: "high"}}
	if _, _, err = d.RequestApproval(a, model.PendingCoordinatorUpdate{}, nil, true); err == nil {
		t.Fatal("routed an orphaned intent")
	}
	for _, id := range []string{desk.ID, parent.ID} {
		updates, err := d.ListCoordinatorUpdates(id)
		check(t, err)
		equal(t, len(updates), 0)
	}
	fresh, err := d.GetThread(worker.ID)
	check(t, err)
	equal(t, fresh.PendingRequest == nil, true)
	mode := model.ApprovalModeAutoAll
	_, err = d.UpdateProject(project.ID, model.ProjectPatch{ApprovalMode: &mode})
	check(t, err)
	granted, _, err := d.RequestApproval(a, model.PendingCoordinatorUpdate{}, nil, false)
	check(t, err)
	equal(t, granted.DecisionSource, "project_policy")
	equal(t, granted.DecidedBy, "policy:auto_all")
}

func TestApprovalGrantWithCardsDisabled(t *testing.T) {
	d, project, parent, actor := approvalFixture(t)
	worker, err := d.CreateThread(model.Thread{ProjectID: project.ID, Role: "worker"})
	check(t, err)
	intent := model.ApprovalIntent{Action: "Send external message", Category: "external_message", Target: "team@example.test", Risk: "low", Scope: "once"}
	rule, err := d.CreateApprovalRule(model.ApprovalRule{ProjectID: project.ID, Category: intent.Category, TargetPattern: intent.Target, MatchMode: "exact"}, actor)
	check(t, err)
	for _, thread := range []*model.Thread{parent, worker} {
		msg, err := d.CreateMessage(model.Message{ThreadID: thread.ID, Role: "assistant"}, nil)
		check(t, err)
		record, _, err := d.RequestApproval(model.Approval{ApprovalIntent: intent, ThreadID: thread.ID, ProjectID: project.ID, SourceMessageID: msg.ID}, model.PendingCoordinatorUpdate{}, nil, false)
		check(t, err)
		if record == nil || record.Decision != "approved" || record.RuleID != rule.ID {
			t.Fatal(record)
		}
	}
}
