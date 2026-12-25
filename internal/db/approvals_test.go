package db

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lyu-xg/terrace/internal/model"
)

func removeApprovalPreviewMigration(t *testing.T, d *Database) {
	t.Helper()
	removeFederationMigration(t, d)
	_, err := d.conn.Exec(`ALTER TABLE approvals DROP COLUMN preview_json;
		DELETE FROM schema_migrations WHERE version=41`)
	check(t, err)
}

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

func TestRestrictedApprovalIgnoresStandingGrants(t *testing.T) {
	for _, floor := range []string{model.ApprovalFloorChannelNonOwner, model.ApprovalFloorScheduled} {
		t.Run(floor, func(t *testing.T) {
			d, project, thread, actor := approvalFixture(t)
			_, policyErr := d.conn.Exec("UPDATE projects SET approval_mode=? WHERE id=?", model.ApprovalModeAutoAll, project.ID)
			check(t, policyErr)
			intent := model.ApprovalIntent{Category: "external_message", Action: "Send external message",
				Target: "team@example.test", Scope: "once", Risk: "medium"}
			_, err := d.CreateApprovalRule(model.ApprovalRule{ProjectID: project.ID, Category: intent.Category,
				TargetPattern: intent.Target, MatchMode: "exact", MaxRisk: "medium"}, actor)
			check(t, err)
			source, err := d.CreateMessage(model.Message{ThreadID: thread.ID, Role: "assistant",
				Cause: model.NewRoutingCause().WithApprovalFloor(floor)}, nil)
			check(t, err)
			request := model.Approval{ApprovalIntent: intent, ProjectID: project.ID, ThreadID: thread.ID, SourceMessageID: source.ID}
			_, _, err = d.RequestApproval(request, model.PendingCoordinatorUpdate{}, nil, false)
			if !errors.Is(err, model.ErrApprovalCardsDisabled) {
				t.Fatalf("unexpected headless result: %v", err)
			}
			a, _, err := d.RequestApproval(request, model.PendingCoordinatorUpdate{}, nil, true)
			check(t, err)
			equal(t, a.Decision, "")
			equal(t, a.RuleID, "")
		})
	}
}

func TestExternalWorkerWithoutApprovalCards(t *testing.T) {
	d, project, _, _ := approvalFixture(t)
	worker, err := d.CreateThread(model.Thread{ProjectID: project.ID, Role: "worker"})
	check(t, err)
	source, err := d.CreateMessage(model.Message{ThreadID: worker.ID, Role: "assistant", Cause: model.NewRoutingCause().WithExternalOrigin("remote")}, nil)
	check(t, err)
	_, _, err = d.RequestApproval(model.Approval{ProjectID: project.ID, ThreadID: worker.ID, SourceMessageID: source.ID,
		ApprovalIntent: model.ApprovalIntent{Category: "other", Action: "Run check", Target: "fixture", Risk: "low", Scope: "once"}},
		model.PendingCoordinatorUpdate{}, nil, false)
	equal(t, err, model.ErrApprovalCardsDisabled)
	worker, err = d.GetThread(worker.ID)
	check(t, err)
	equal(t, worker.PendingRequest, nil)
}

func TestApprovalQueuedMessageBoundaries(t *testing.T) {
	d, project, thread, actor := approvalFixture(t)
	a := recordApproval(t, d, thread, model.ApprovalIntent{Category: "other", Action: "Run check", Target: "fixture", Risk: "low", Scope: "once"})
	for _, turn := range []model.QueuedTurn{
		{SenderRole: "user", HiddenContext: "Scheduled briefing"},
		{SenderRole: "coordinator"},
		{SenderRole: "user", ChannelOrigin: &model.ChannelOrigin{Delivery: model.ChannelDelivery{CausalID: "inherited"}}},
	} {
		turn.ProjectID, turn.ThreadID, turn.Content = project.ID, thread.ID, "Synthetic input"
		_, err := d.EnqueueQueuedTurn(turn)
		check(t, err)
	}
	_, _, changed, err := d.DecideApproval(thread.ID, a.ID, "approved", false, actor)
	check(t, err)
	equal(t, changed, true)
	_, _, changed, err = d.DecideApproval(thread.ID, a.ID, "approved", false, actor)
	check(t, err)
	equal(t, changed, false)
}

func TestApprovalNewerMessageBoundaries(t *testing.T) {
	for _, role := range []string{"member", "external", "owner", "inherited"} {
		t.Run(role, func(t *testing.T) {
			d, _, thread, actor := approvalFixture(t)
			_, err := d.CreateMessage(model.Message{ThreadID: thread.ID, Role: "user", Content: "Earlier instruction"}, nil)
			check(t, err)
			a := recordApproval(t, d, thread, model.ApprovalIntent{Category: "other", Action: "Run check", Target: "fixture", Risk: "low", Scope: "once"})
			origin := &model.ChannelOrigin{Source: &model.ChannelSource{Sender: model.ChannelSender{Role: role}}}
			if role == "inherited" {
				origin = origin.Inherit()
			}
			_, err = d.CreateMessage(model.Message{ThreadID: thread.ID, Role: "user", Content: "Channel message", ChannelOrigin: origin}, nil)
			check(t, err)
			_, err = d.CreateMessage(model.Message{ThreadID: thread.ID, Role: "user", Content: "Briefing", HiddenContext: "Scheduled"}, nil)
			check(t, err)
			_, _, changed, err := d.DecideApproval(thread.ID, a.ID, "approved", false, actor)
			if role == "owner" {
				if changed || !errors.Is(err, model.ErrApprovalStale) {
					t.Fatalf("owner message not guarded: %v", err)
				}
			} else {
				check(t, err)
				equal(t, changed, true)
			}
		})
	}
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

func TestApprovalPreviewUpgradeFrom40AndRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "approvals.db")
	d, err := Open(path, "")
	check(t, err)
	project, coord, err := d.CreateProject(model.Project{Name: "Preview upgrade", ApprovalMode: model.ApprovalModeStandard})
	check(t, err)
	legacyMsg, err := d.CreateMessage(model.Message{ThreadID: coord.ID, Role: "assistant", Content: "Legacy ask"}, nil)
	check(t, err)

	// Rewind migration 41 and write a schema-40 approval row directly.
	removeApprovalPreviewMigration(t, d)
	var version int
	check(t, d.conn.QueryRow("SELECT max(version) FROM schema_migrations").Scan(&version))
	equal(t, version, svpVersion)
	_, err = d.conn.Exec(`INSERT INTO thread_requests (`+requestInsertColumns+`)
		VALUES ('req_legacy', ?, ?, 'authorization', 'user', 'Send legacy notice', ?, 'completed', '', 0, ?, ?, '')`,
		project.ID, coord.ID, legacyMsg.ID, now(), now())
	check(t, err)
	_, err = d.conn.Exec(`INSERT INTO approvals (request_id, category, action, target, scope, risk, alternative,
		decision, decision_source, decision_scope, decided_by, decided_by_subject, decided_at)
		VALUES ('req_legacy', 'external_message', 'Send external message', 'legacy@example.test', 'once', 'low', '',
		'approved', 'direct', 'once', 'Fixture User', 'sso:fixture', ?)`, now())
	check(t, err)
	check(t, d.Close())

	// Reopen DB to apply migration 41.
	d, err = Open(path, "")
	check(t, err)
	defer d.Close()
	check(t, d.conn.QueryRow("SELECT max(version) FROM schema_migrations").Scan(&version))
	equal(t, version, projectSchedulesVersion)

	listed, err := d.ListThreadApprovals(coord.ID)
	check(t, err)
	equal(t, len(listed), 1)
	equal(t, listed[0].ID, "req_legacy")
	if listed[0].Preview != nil {
		t.Fatalf("legacy row hydrated non-nil preview: %+v", listed[0].Preview)
	}

	preview := &model.ApprovalPreview{
		Title: "Release notice & config patch",
		Fields: []model.ApprovalPreviewField{
			{Label: "Recipient", Value: "ops@example.test"},
			{Label: "Channel", Value: "external-smtp"},
		},
		Body: "Hello team,\r\nDeploying v2.4.0.",
		Diff: "--- a/app.conf\r\n+++ b/app.conf\r\n@@ -1 +1 @@\r\n-mode=beta\r\n+mode=stable",
	}
	source, err := d.CreateMessage(model.Message{ThreadID: coord.ID, Role: "assistant", Content: "Preview ask"}, nil)
	check(t, err)
	intent := model.ApprovalIntent{
		Category: "production_change",
		Action:   "Publish release notice and config patch",
		Target:   "demo.example.invalid",
		Scope:    "once",
		Risk:     "high",
		Preview:  preview,
	}
	created, thread, err := d.RequestApproval(model.Approval{
		ApprovalIntent: intent, ProjectID: project.ID, ThreadID: coord.ID, SourceMessageID: source.ID,
	}, model.PendingCoordinatorUpdate{}, nil, true)
	check(t, err)
	if created.Preview == nil || created.Preview.Title != "Release notice & config patch" ||
		len(created.Preview.Fields) != 2 || created.Preview.Body != "Hello team,\nDeploying v2.4.0." ||
		!strings.Contains(created.Preview.Diff, "+mode=stable") {
		t.Fatalf("created preview mismatch: %+v", created.Preview)
	}
	if thread.PendingRequest == nil || thread.PendingRequest.Approval == nil || !created.Preview.Equal(thread.PendingRequest.Approval.Preview) {
		t.Fatalf("pending request approval lost preview: %+v", thread.PendingRequest)
	}

	// Idempotent retry on same message with equal preview returns same approval.
	retry, _, err := d.RequestApproval(model.Approval{
		ApprovalIntent: intent, ProjectID: project.ID, ThreadID: coord.ID, SourceMessageID: source.ID,
	}, model.PendingCoordinatorUpdate{}, nil, true)
	check(t, err)
	equal(t, retry.ID, created.ID)

	// Retry on same message with changed preview must not reuse the existing pending card.
	changed := intent
	changed.Preview = &model.ApprovalPreview{Title: "Release notice & config patch", Body: "Modified body"}
	if _, _, err := d.RequestApproval(model.Approval{
		ApprovalIntent: changed, ProjectID: project.ID, ThreadID: coord.ID, SourceMessageID: source.ID,
	}, model.PendingCoordinatorUpdate{}, nil, true); !errors.Is(err, model.ErrApprovalUnavailable) {
		t.Fatalf("changed preview reused pending approval: %v", err)
	}

	// Decide and verify preview persists on the decided approval and hidden context.
	actor := model.ApprovalActor{Name: "Fixture User", Subject: "sso:fixture"}
	decided, _, _, err := d.DecideApproval(coord.ID, created.ID, "approved", false, actor)
	check(t, err)
	if !created.Preview.Equal(decided.Preview) {
		t.Fatalf("decided approval lost preview: %+v", decided.Preview)
	}
	queue, err := d.ListQueuedTurns(coord.ID)
	check(t, err)
	equal(t, len(queue), 1)
	if !strings.Contains(queue[0].HiddenContext, `"title":"Release notice \u0026 config patch"`) {
		t.Fatalf("hidden context omitted recorded preview: %s", queue[0].HiddenContext)
	}
}

func TestApprovalPreviewSavedGrantsAndWorkerHandoff(t *testing.T) {
	d, project, coord, actor := approvalFixture(t)
	worker, err := d.CreateThread(model.Thread{ProjectID: project.ID, Role: "worker", Title: "Preview worker"})
	check(t, err)
	workerMsg, err := d.CreateMessage(model.Message{ThreadID: worker.ID, Role: "assistant"}, nil)
	check(t, err)

	// Worker handoff includes preview; identical retry reuses handoff, changed preview is rejected on same message.
	intentV1 := model.ApprovalIntent{
		Category: "external_message",
		Action:   "Send external message",
		Target:   "team@example.test",
		Scope:    "once",
		Risk:     "medium",
		Preview:  &model.ApprovalPreview{Title: "Status mail", Body: "Draft v1"},
	}
	a1, blocked, err := d.RequestApproval(model.Approval{
		ApprovalIntent: intentV1, ProjectID: project.ID, ThreadID: worker.ID, SourceMessageID: workerMsg.ID,
	}, model.PendingCoordinatorUpdate{}, nil, true)
	check(t, err)
	equal(t, a1 == nil, true)
	if !strings.Contains(blocked.PendingRequest.Question, `"body":"Draft v1"`) {
		t.Fatalf("worker handoff omitted preview: %s", blocked.PendingRequest.Question)
	}
	retry, same, err := d.RequestApproval(model.Approval{
		ApprovalIntent: intentV1, ProjectID: project.ID, ThreadID: worker.ID, SourceMessageID: workerMsg.ID,
	}, model.PendingCoordinatorUpdate{}, nil, true)
	check(t, err)
	equal(t, retry == nil, true)
	equal(t, same.PendingRequest.ID, blocked.PendingRequest.ID)

	intentV2 := intentV1
	intentV2.Preview = &model.ApprovalPreview{Title: "Status mail", Body: "Draft v2"}
	if _, _, err := d.RequestApproval(model.Approval{
		ApprovalIntent: intentV2, ProjectID: project.ID, ThreadID: worker.ID, SourceMessageID: workerMsg.ID,
	}, model.PendingCoordinatorUpdate{}, nil, true); !errors.Is(err, model.ErrApprovalUnavailable) {
		t.Fatalf("changed preview on worker handoff should be distinguished, got %v", err)
	}

	// Thread-scoped grant still matches subsequent request with new preview and records that preview on its audit row.
	coordMsg1, err := d.CreateMessage(model.Message{ThreadID: coord.ID, Role: "assistant"}, nil)
	check(t, err)
	threadGrantReq := intentV1
	threadGrantReq.Scope = "thread"
	first, _, err := d.RequestApproval(model.Approval{
		ApprovalIntent: threadGrantReq, ProjectID: project.ID, ThreadID: coord.ID, SourceMessageID: coordMsg1.ID,
	}, model.PendingCoordinatorUpdate{}, nil, true)
	check(t, err)
	_, _, _, err = d.DecideApproval(coord.ID, first.ID, "approved", false, actor)
	check(t, err)
	queued, err := d.GetQueuedRequestReply(coord.ID, first.ID)
	check(t, err)
	_, err = d.CreateMessage(model.Message{ThreadID: coord.ID, Role: "user"}, []string{queued.ID})
	check(t, err)
	check(t, d.StartApprovalDelivery(coord.ID, first.ID))
	check(t, d.ResetRunningThreadsOnBoot())

	second := recordApproval(t, d, coord, intentV2)
	equal(t, second.Decision, "approved")
	equal(t, second.DecisionSource, "thread")
	equal(t, second.GrantRequestID, first.ID)
	if second.Preview == nil || second.Preview.Body != "Draft v2" {
		t.Fatalf("thread-granted audit row lost new preview: %+v", second.Preview)
	}

	// Standing project rule still matches worker request with preview and records that preview on its audit row.
	rule, err := d.CreateApprovalRule(model.ApprovalRule{
		ProjectID: project.ID, Category: "external_message", TargetPattern: "team@example.test", MatchMode: "exact", MaxRisk: "medium",
	}, actor)
	check(t, err)
	workerMsg2, err := d.CreateMessage(model.Message{ThreadID: worker.ID, Role: "assistant"}, nil)
	check(t, err)
	intentV3 := intentV1
	intentV3.Preview = &model.ApprovalPreview{Title: "Rule-covered mail", Body: "Draft v3"}
	granted, _, err := d.RequestApproval(model.Approval{
		ApprovalIntent: intentV3, ProjectID: project.ID, ThreadID: worker.ID, SourceMessageID: workerMsg2.ID,
	}, model.PendingCoordinatorUpdate{}, nil, true)
	check(t, err)
	equal(t, granted.Decision, "approved")
	equal(t, granted.DecisionSource, "project_rule")
	equal(t, granted.RuleID, rule.ID)
	if granted.Preview == nil || granted.Preview.Title != "Rule-covered mail" || granted.Preview.Body != "Draft v3" {
		t.Fatalf("rule-granted audit row lost preview: %+v", granted.Preview)
	}
}

func TestApprovalCorruptPreviewJSONDegradesGracefully(t *testing.T) {
	d, project, coord, _ := approvalFixture(t)
	source, err := d.CreateMessage(model.Message{ThreadID: coord.ID, Role: "assistant", Content: "Corrupt preview fixture"}, nil)
	check(t, err)

	insertRow := func(reqID, status, action, target, risk, rawPreview string) {
		t.Helper()
		_, err := d.conn.Exec(`INSERT INTO thread_requests (`+requestInsertColumns+`)
			VALUES (?, ?, ?, 'authorization', 'user', ?, ?, ?, '', 0, ?, ?, '')`,
			reqID, project.ID, coord.ID, action, source.ID, status, now(), now())
		check(t, err)
		_, err = d.conn.Exec(`INSERT INTO approvals (request_id, category, action, target, scope, risk, alternative, preview_json)
			VALUES (?, 'external_message', ?, ?, 'once', ?, '', ?)`,
			reqID, action, target, risk, rawPreview)
		check(t, err)
	}

	// Row 1: syntactically invalid JSON.
	insertRow("req_corrupt_syntax", "completed", "Send release email", "team@example.test", "medium", "{corrupt-json")
	// Row 2: valid JSON with wrong nested field type (would partially populate Preview if not cleared).
	insertRow("req_corrupt_type", "pending", "Publish config update", "demo.example.invalid", "high", `{"title":"Partial","fields":"not-an-array"}`)

	listed, err := d.ListThreadApprovals(coord.ID)
	check(t, err)
	equal(t, len(listed), 2)

	equal(t, listed[0].ID, "req_corrupt_syntax")
	equal(t, listed[0].Action, "Send release email")
	equal(t, listed[0].Target, "team@example.test")
	equal(t, listed[0].Risk, "medium")
	if listed[0].Preview != nil {
		t.Fatalf("expected nil Preview for invalid JSON syntax, got %+v", listed[0].Preview)
	}

	equal(t, listed[1].ID, "req_corrupt_type")
	equal(t, listed[1].Action, "Publish config update")
	equal(t, listed[1].Target, "demo.example.invalid")
	equal(t, listed[1].Risk, "high")
	if listed[1].Preview != nil {
		t.Fatalf("expected nil Preview for invalid JSON field type, got %+v", listed[1].Preview)
	}

	thread, err := d.GetThread(coord.ID)
	check(t, err)
	if thread.PendingRequest == nil || thread.PendingRequest.Approval == nil {
		t.Fatalf("expected pending approval to hydrate despite corrupt preview_json: %+v", thread.PendingRequest)
	}
	equal(t, thread.PendingRequest.Approval.ID, "req_corrupt_type")
	equal(t, thread.PendingRequest.Approval.Action, "Publish config update")
	if thread.PendingRequest.Approval.Preview != nil {
		t.Fatalf("expected nil Preview on hydrated pending approval, got %+v", thread.PendingRequest.Approval.Preview)
	}
}

func TestApprovalExternalWorkerRequiresInteractiveDecision(t *testing.T) {
	d, project, _, _ := approvalFixture(t)
	mode := model.ApprovalModeAutoAll
	_, err := d.UpdateProject(project.ID, model.ProjectPatch{ApprovalMode: &mode})
	check(t, err)
	worker, err := d.CreateThread(model.Thread{ProjectID: project.ID, Role: "worker"})
	check(t, err)
	source, err := d.CreateMessage(model.Message{ThreadID: worker.ID, Role: "assistant", Cause: model.NewRoutingCause().WithExternalOrigin("remote")}, nil)
	check(t, err)
	a, worker, err := d.RequestApproval(model.Approval{ProjectID: project.ID, ThreadID: worker.ID, SourceMessageID: source.ID,
		ApprovalIntent: model.ApprovalIntent{Category: "other", Action: "Run check", Target: "fixture", Risk: "low", Scope: "once"}},
		model.PendingCoordinatorUpdate{}, nil, true)
	check(t, err)
	if a == nil || a.Decision != "" || !worker.PendingRequest.NeedsUserInput() {
		t.Fatalf("expected an interactive decision, got %+v and %+v", a, worker.PendingRequest)
	}
	_, err = d.UpdateThread(worker.ID, model.ThreadPatch{Status: pointer("resolved"), DismissRequestID: a.ID, DismissByUser: true})
	equal(t, err, model.ErrRequestUnavailable)
}
