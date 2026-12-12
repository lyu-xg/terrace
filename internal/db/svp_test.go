package db

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/lyu-xg/terrace/internal/model"
)

func TestSVPSnapshot(t *testing.T) {
	d := openTestDB(t)
	_, a := createProject(t, d)
	p, b := createProject(t, d)
	w, err := d.CreateThread(model.Thread{ProjectID: p.ID, Title: "Mock", Role: "worker", LastSummary: "Outcome | Example"})
	check(t, err)
	_, err = d.CreateMessage(model.Message{ThreadID: w.ID, Role: "assistant", Status: "done", Content: "Outcome | Example"}, nil)
	check(t, err)
	_, err = d.conn.Exec(`UPDATE messages SET usage_json='{"input_tokens":17}' WHERE thread_id=?`, w.ID)
	check(t, err)
	_, err = d.UpsertThreadRequest(model.ThreadRequest{ProjectID: p.ID, ThreadID: w.ID, Kind: "authorization", Owner: "user", Question: "Publish sample?"}, model.PendingCoordinatorUpdate{})
	check(t, err)
	t.Setenv("TERRACE_SVP_THREAD", a.ID)
	read := func(caller, project string) (string, error) {
		result, e := d.SVPSnapshot(context.Background(), caller, project, "", 24)
		raw, _ := json.Marshal(result)
		return string(raw), e
	}
	if _, err := read(b.ID, ""); err == nil {
		t.Fatal("ordinary coordinator authorized")
	}
	all, err := read(a.ID, "")
	check(t, err)
	for _, want := range []string{a.ID, b.ID, w.ID, "Publish sample?", "authorization", "Outcome | Example", `"input_tokens":17`} {
		if !strings.Contains(all, want) {
			t.Fatalf("missing %s in %s", want, all)
		}
	}
	detail, err := read(a.ID, p.ID)
	check(t, err)
	if strings.Contains(detail, a.ID) {
		t.Fatal("unexpected project")
	}
	t.Setenv("TERRACE_SVP_THREAD", "")
	if _, err := read(a.ID, ""); err == nil {
		t.Fatal("revocation ignored")
	}
}

func TestSVPDirectBudgetAndReturn(t *testing.T) {
	d := openTestDB(t)
	_, a := createProject(t, d)
	_, b := createProject(t, d)
	t.Setenv("TERRACE_SVP_THREAD", a.ID)
	c := model.NewRoutingCause()
	_, err := d.CreateMessage(model.Message{ThreadID: a.ID, Role: "user", Content: "Contact projects", Cause: c}, nil)
	check(t, err)
	send := func(from, to *model.Thread, cause *model.RoutingCause, notify bool) error {
		_, err := d.SendPeerMessage(*from, model.PeerSend{To: to.ProjectID, TargetID: to.ID, Notify: notify, Body: "example", Cause: cause})
		return err
	}
	for range 32 {
		check(t, send(a, b, c, true))
	}
	if send(a, b, c, true) == nil {
		t.Fatal("no sender limit")
	}
	back := c.AtSender(a.ID).ToReceiver(b.ID)
	if send(b, a, back, false) == nil {
		t.Fatal("ask cycle accepted")
	}
	check(t, send(b, a, back, true))
}
