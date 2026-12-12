package db

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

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

func TestSVPLargeSnapshot(t *testing.T) {
	d := openTestDB(t)
	p, a := createProject(t, d)
	t.Setenv("TERRACE_SVP_THREAD", a.ID)
	_, err := d.conn.Exec(`WITH RECURSIVE n(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM n WHERE i<360)
 INSERT INTO threads(id,project_id,title,workdir,created_at,updated_at,status,last_summary)
 SELECT printf('sample_%03d',i),?,'Synthetic','.', '2000-01-01','2000-01-01',
 CASE i%3 WHEN 0 THEN 'error' WHEN 1 THEN 'interrupted' ELSE 'running' END, 'old' FROM n`, p.ID)
	check(t, err)
	_, err = d.UpsertThreadRequest(model.ThreadRequest{ProjectID: p.ID, ThreadID: "sample_350", Kind: "clarification", Owner: "user", Question: "Keep example?"}, model.PendingCoordinatorUpdate{})
	check(t, err)
	_, err = d.conn.Exec("UPDATE threads SET updated_at='1999-01-01' WHERE id='sample_350'")
	check(t, err)
	read := func(project, thread string) briefingSnapshot {
		v, err := d.SVPSnapshot(context.Background(), a.ID, project, thread, 24)
		check(t, err)
		raw, err := json.Marshal(v)
		check(t, err)
		if len(raw) >= briefingBytes {
			t.Fatalf("oversize: %d", len(raw))
		}
		return v.(briefingSnapshot)
	}
	for project, n := range map[string]int{"": 3, p.ID: 12} {
		s := read(project, "")
		rows := s.Projects[p.ID].Threads
		if len(rows) != n+1 || rows[0]["ask"] != "Keep example?" || !s.Truncated || s.Hint == "" {
			t.Fatalf("history limit: %d, %v", len(rows), s.Truncated)
		}
	}
	_, err = d.conn.Exec(`UPDATE threads SET status='running',updated_at=?,last_summary=? WHERE role='worker'`, time.Now().UTC().Format(time.RFC3339Nano), strings.Repeat("例<&\n", 150))
	check(t, err)
	for _, project := range []string{"", p.ID} {
		s := read(project, "")
		if !s.Truncated || s.Hint == "" || s.Projects[p.ID].Threads[0]["ask"] != "Keep example?" {
			t.Fatal("missing truncation guidance or pending question")
		}
	}
	s := read("", "sample_359")
	if s.Truncated || len(s.Projects[p.ID].Threads) != 1 {
		t.Fatal("cannot drill down")
	}
}

func TestSVPRejectsPeerRequests(t *testing.T) {
	d := openTestDB(t)
	_, a := createProject(t, d)
	_, b := createProject(t, d)
	send := func(to string, notify bool) error {
		_, err := d.SendPeerMessage(*b, model.PeerSend{To: to, TargetID: a.ID, Notify: notify, Body: "example", Cause: model.NewRoutingCause()})
		return err
	}
	t.Setenv("TERRACE_SVP_THREAD", "")
	check(t, send(a.ProjectID, false))
	queued, err := d.PeerDeliveries(a.ID)
	check(t, err)
	t.Setenv("TERRACE_SVP_THREAD", a.ID)
	if !errors.Is(d.StartPeerDelivery(queued[0]), model.ErrSVPPeer) {
		t.Fatal("previously queued ask admitted")
	}
	for _, address := range []string{a.ID, a.ProjectID} {
		for _, notify := range []bool{false, true} {
			if err := send(address, notify); !errors.Is(err, model.ErrSVPPeer) {
				t.Fatalf("unexpected admission result: %v", err)
			}
		}
	}
}

func TestOrdinaryPeerReturnNotification(t *testing.T) {
	d := openTestDB(t)
	_, a := createProject(t, d)
	_, b := createProject(t, d)
	back := model.NewRoutingCause().AtSender(a.ID).ToReceiver(b.ID)
	_, err := d.SendPeerMessage(*b, model.PeerSend{To: a.ID, TargetID: a.ID, Notify: true, Body: "done", Cause: back})
	check(t, err)
}
