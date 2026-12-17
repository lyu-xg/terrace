package orchestrator

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/lyu-xg/terrace/internal/model"
)

func TestSVPTools(t *testing.T) {
	o, _, _, a, b, _ := peerFixture(t)
	t.Setenv("TERRACE_SVP_THREAD", a.ID)
	turn := &activeTurn{input: turnInput{senderRole: "user"}}
	o.mu.Lock()
	o.stateLocked(a.ID).active = turn
	o.stateLocked(b.ID).active = &activeTurn{input: turnInput{senderRole: "user"}}
	o.mu.Unlock()
	defer func() {
		o.mu.Lock()
		defer o.mu.Unlock()
		o.stateLocked(a.ID).active = nil
		o.stateLocked(b.ID).active = nil
	}()
	for _, name := range []string{"svp_overview", "svp_detail"} {
		args := map[string]any{"project_id": b.ProjectID}
		if _, err := peerTool(o, b, name, args); err == nil {
			t.Fatal("non-SVP allowed")
		}
		if _, err := peerTool(o, a, name, args); err != nil {
			t.Fatal(err)
		}
	}
	turn.input.peer = &model.PeerDelivery{}
	if _, err := peerTool(o, a, "svp_overview", nil); err == nil {
		t.Fatal("peer turn allowed")
	}
}

func TestSVPDaily(t *testing.T) {
	now := time.Date(2026, 1, 1, 1, 0, 0, 0, time.UTC)
	for at, want := range map[string]string{"": "", "08:00": "", "09:00": "2026-01-01"} {
		if date, err := briefDate(now, at, "Asia/Shanghai"); err != nil || date != want {
			t.Fatal(date, err)
		}
	}
	if _, err := briefDate(now, "09:00", "bad zone"); err == nil {
		t.Fatal("invalid zone")
	}
}

func TestSVPBriefTurn(t *testing.T) {
	o, _, d, a, b, _ := peerFixture(t)
	o.unrestrictedAgents = true
	t.Setenv("TERRACE_SVP_THREAD", a.ID)
	t.Setenv("TERRACE_SVP_ZONE", "UTC")
	t.Setenv("TERRACE_SVP_DAILY", time.Now().UTC().Format("15:04"))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	dir := t.TempDir()
	go func() { defer close(done); o.RunSVP(ctx, dir) }()
	run := receive(t, d.runs)
	cancel()
	<-done
	checkBriefGuidance(t, run.request)
	o.mu.Lock()
	cause := o.activeCauseLocked(a.ID)
	o.mu.Unlock()
	if !cause.SuppressesAutoApproval() || cause.ApprovalFloor != "scheduled_unattended" {
		t.Fatalf("scheduled run missing approval floor: %+v", cause)
	}
	if !run.request.SVP || !run.request.ScheduledBrief || run.request.UnrestrictedMode {
		t.Fatal("missing SVP tools")
	}
	if run.request.RemoteSessionID != "" || len(run.request.ExtraDirs) != 0 || run.request.TurnContext != dailyBrief {
		t.Fatal("scheduled briefing inherited interactive context")
	}
	if _, err := peerTool(o, a, "svp_overview", nil); err != nil {
		t.Fatal(err)
	}
	for _, tool := range []string{"message_coordinator", "project_memory_write", "request_approval"} {
		if _, err := peerTool(o, a, tool, map[string]any{"to": b.ProjectID, "message": "test"}); err == nil || !strings.Contains(err.Error(), "scheduled briefing is read-only") {
			t.Fatal(tool, err)
		}
	}
	run.finish <- "Brief ready"
	waitIdle(t, o, a.ID)
}

func TestSVPDateClaim(t *testing.T) {
	dir := t.TempDir()
	if err := claimBrief(dir, "2026-01-01"); err != nil {
		t.Fatal(err)
	}
	if err := claimBrief(dir, "2026-01-01"); !errors.Is(err, os.ErrExist) {
		t.Fatal("duplicate daily claim", err)
	}
	if err := claimBrief(dir, "2026-01-02"); err != nil {
		t.Fatal(err)
	}
}

func TestSVPDirectedRoundTrip(t *testing.T) {
	o, _, driver, svp, project, _ := peerFixture(t)
	t.Setenv("TERRACE_SVP_THREAD", svp.ID)
	userSend(t, o, svp.ID, "Ask Birch for the release", "auto", "started")
	direct := receive(t, driver.runs)
	checkBriefGuidance(t, direct.request)
	if !direct.request.SVP {
		t.Fatal("missing direct access")
	}
	if _, err := sendQuestion(o, svp, project); err != nil {
		t.Fatal(err)
	}
	direct.finish <- "Asked Birch."
	request := receive(t, driver.runs)
	if request.request.ThreadID != project.ID || request.request.SVP {
		t.Fatal("wrong recipient or permissions")
	}
	request.finish <- "Sample release"
	reply := receive(t, driver.runs)
	if reply.request.ThreadID != svp.ID || reply.request.SVP {
		t.Fatal("reply misrouted or privileged")
	}
	reply.finish <- "Received."
	waitIdle(t, o, svp.ID)
}

func checkBriefGuidance(t *testing.T, req model.TurnRequest) {
	t.Helper()
	for _, phrase := range []string{"stuck or stale for unclear reasons", "offer to ask", "only on explicit user request"} {
		if !strings.Contains(req.SystemContext, phrase) {
			t.Fatalf("missing SVP guidance %q", phrase)
		}
	}
}
