package db

import (
	"testing"
	"time"

	"github.com/lyu-xg/terrace/internal/model"
)

func TestGuardRepeatBudgetTripOnLatestAssistant(t *testing.T) {
	d := openTestDB(t)
	p, w := createProject(t, d)
	for range 2 {
		_, err := d.CreateMessage(model.Message{ThreadID: w.ID, Role: "assistant", Status: "done"}, nil)
		check(t, err)
	}
	trip := model.GuardTrip{Incident: "first", Scope: "thread", ScopeID: w.ID, Kind: "thread_tokens", At: time.Now()}
	first, err := d.MarkBudgetTrip(p.ID, w.ID, trip)
	check(t, err)
	m, err := d.GetThreadMessage(w.ID, first.MessageID)
	check(t, err)
	equal(t, m.RuntimeNotice.Reason, "guardrail")
	if _, err = d.MarkBudgetTrip(p.ID, w.ID, trip); err == nil {
		t.Fatal("attached open incident to an older assistant")
	}
	check(t, d.AcknowledgeGuard(trip.Incident))
	trip.Incident = "second"
	next, err := d.MarkBudgetTrip(p.ID, w.ID, trip)
	check(t, err)
	equal(t, next.MessageID, first.MessageID)
	all, err := d.GuardIncidents()
	check(t, err)
	equal(t, len(all), 1)
	equal(t, all[0].Incident, "second")
	check(t, d.AcknowledgeGuard("deleted"))
	notice := &model.RuntimeNotice{Reason: "fallback", WorkspaceChanged: true}
	check(t, d.UpdateMessage(m.ID, model.MessagePatch{RuntimeNotice: notice}))
	_, err = d.MarkBudgetTrip(p.ID, w.ID, trip)
	check(t, err)
	m, err = d.GetThreadMessage(w.ID, m.ID)
	check(t, err)
	equal(t, m.RuntimeNotice.Reason, "fallback")
	equal(t, m.RuntimeNotice.WorkspaceChanged, true)
}
