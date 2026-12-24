package server

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/lyu-xg/terrace/internal/config"
	"github.com/lyu-xg/terrace/internal/model"
)

const idleSettingsPath = "/api/settings/idle-compact"

func TestIdleCompactPolicy(t *testing.T) {
	t.Setenv("TERRACE_OWNER_SUBJECT", "sso:owner")
	f := setup(t, func(c *config.Config) {
		c.RequireSSO = true
		c.TrustedProxies = []string{"127.0.0.1/32"}
		c.ExpectedOrigin = "https://test.example"
	}, "")
	auth := map[string]string{"X-SSO-User": "Owner", "X-SSO-Sub": "sso:owner", "Origin": "https://test.example"}
	for _, method := range []string{"PUT", "GET"} {
		f.raw(method, idleSettingsPath, nil, nil, 403)
		for k, v := range map[string]string{"X-SSO-Sub": "sso:other", "Origin": "https://other.example"} {
			old := auth[k]
			auth[k] = v
			f.raw(method, idleSettingsPath, nil, auth, 403)
			auth[k] = old
		}
	}
	read := func() idleCompactStatus {
		b, h := f.raw("GET", idleSettingsPath, nil, auth, 200)
		eq(t, h.Get("Cache-Control"), "no-store")
		return decodeResponse[idleCompactStatus](t, b)
	}
	p := IdleCompactPolicy{IdleMinutes: 12, MinTokens: 150000, MinRatio: .4, CooldownMinutes: 60}
	eq(t, read(), idleCompactStatus{Policy: p})
	path := filepath.Join(f.cfg.DataDir, idleCompactFile)
	p.Enabled = true
	save := func(policy IdleCompactPolicy, status int) {
		b, err := json.Marshal(policy)
		must(t, err)
		f.raw("PUT", idleSettingsPath, bytes.NewReader(b), auth, status)
	}
	for _, valid := range []IdleCompactPolicy{{true, 5, 10000, .10, 5}, {true, 1440, 2000000, .95, 1440}, p} {
		save(valid, 200)
		eq(t, read().Policy, valid)
	}
	for _, change := range []func(*IdleCompactPolicy){
		func(p *IdleCompactPolicy) { p.IdleMinutes = 4 }, func(p *IdleCompactPolicy) { p.IdleMinutes = 1441 },
		func(p *IdleCompactPolicy) { p.MinTokens = 9999 }, func(p *IdleCompactPolicy) { p.MinTokens = 2000001 },
		func(p *IdleCompactPolicy) { p.MinRatio = .09 }, func(p *IdleCompactPolicy) { p.MinRatio = .951 },
		func(p *IdleCompactPolicy) { p.CooldownMinutes = 4 }, func(p *IdleCompactPolicy) { p.CooldownMinutes = 1441 },
	} {
		bad := p
		change(&bad)
		save(bad, 400)
	}
	eq(t, read().Policy, p)
	info, err := os.Stat(path)
	must(t, err)
	eq(t, info.Mode().Perm(), os.FileMode(0600))
	load := func() idleCompactStatus {
		s := &Server{cfg: f.cfg}
		s.idleCompactRoutes(http.NewServeMux())
		return s.idleCompact.status
	}
	eq(t, load().Policy, p)
	must(t, os.WriteFile(path, []byte(`{"enabled":true,"min_ratio":0}`), 0600))
	eq(t, load().Policy, defaultIdleCompactPolicy)
	must(t, os.WriteFile(path, []byte(`{"enabled":true}`), 0600))
	eq(t, load().Policy, p)
}

func idleFixture(t *testing.T, tokens, window int) (*fixture, model.Thread, time.Time) {
	t.Helper()
	t.Setenv("TERRACE_OWNER_SUBJECT", "")
	f, c, _ := compactFixture(t)
	return f, c, seedIdleThread(t, f, c, tokens, window)
}

func seedIdleThread(t *testing.T, f *fixture, c model.Thread, tokens, window int) time.Time {
	t.Helper()
	_, err := f.store.CreateMessage(model.Message{ThreadID: c.ID, Role: "user", Content: "prior"}, nil)
	must(t, err)
	_, err = f.store.UpdateThread(c.ID, model.ThreadPatch{RemoteSessionID: new("warm"), ContextTokens: &tokens, ContextWindow: &window})
	must(t, err)
	return time.Now().Add(13 * time.Minute)
}

func (f *fixture) idleStatus() idleCompactStatus {
	d := &f.s.idleCompact
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.status
}

func (f *fixture) waitIdle() {
	waitFor(f.t, func() bool { return f.idleStatus().ActiveCompacts == 0 })
}

func TestIdleCompactScan(t *testing.T) {
	for _, tc := range []struct {
		name           string
		tokens, window int
	}{
		{"tokens", 150000, 0}, {"ratio", 80000, 200000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("TERRACE_OWNER_SUBJECT", "")
			f, c, _ := compactFixture(t)
			_, err := f.store.CreateChannelBinding(model.ChannelBinding{ProjectID: c.ProjectID, ThreadID: c.ID, AdapterID: "mock", ConversationID: "group", ConversationKind: "group"}, false)
			must(t, err)
			now := seedIdleThread(t, f, c, tc.tokens, tc.window)
			before, err := f.store.ListChannelBindings(c.ProjectID, "")
			must(t, err)
			f.s.ScanIdleCompactOnce(t.Context(), now)
			eq(t, f.idleStatus().LastScanAt, nil)
			f.s.idleCompact.status.Policy.Enabled = true
			f.s.ScanIdleCompactOnce(t.Context(), now.Add(-2*time.Minute))
			eq(t, f.idleStatus().ActiveCompacts, 0)
			f.s.ScanIdleCompactOnce(t.Context(), now)
			req := receiveRun(t, f.run)
			if !req.Compact || !req.ReadOnly || req.UnrestrictedMode || req.ChannelBound || req.MCPToken != "" || req.RemoteSessionID != "warm" {
				t.Fatal("invalid background request")
			}
			status := decodeResponse[idleCompactStatus](t, f.request("GET", idleSettingsPath, nil, 200))
			eq(t, status.ActiveCompacts, 1)
			f.run.finish <- "summary"
			f.waitIdle()
			eq(t, f.idleStatus().LastCompactedAt == nil, false)
			fresh, err := f.store.GetThread(c.ID)
			must(t, err)
			eq(t, fresh.RemoteSessionID, "")
			eq(t, fresh.ContextTokens, 0)
			m, err := f.store.GetThreadMessage(c.ID, fresh.HistoryAfter)
			must(t, err)
			eq(t, m.Role, model.RoleHandoff)
			eq(t, m.Usage["trigger"], any("auto_idle"))
			items, _, err := f.store.ClaimChannelOutbox("mock", 10)
			must(t, err)
			eq(t, len(items), 0)
			after, err := f.store.ListChannelBindings(c.ProjectID, "")
			must(t, err)
			if !reflect.DeepEqual(before, after) {
				t.Fatal("channel binding changed")
			}
		})
	}
}

func TestIdleCompactConcurrencyAndCooldown(t *testing.T) {
	f, c, now := idleFixture(t, 200000, 300000)
	f.s.idleCompact.status.Policy.Enabled = true
	peer, err := f.store.CreateThread(model.Thread{ProjectID: c.ProjectID, Role: "coordinator", RemoteSessionID: "second", ContextTokens: 160000})
	must(t, err)
	_, err = f.store.CreateMessage(model.Message{ThreadID: peer.ID, Role: "user", Content: "prior"}, nil)
	must(t, err)
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() { f.s.ScanIdleCompactOnce(t.Context(), now) })
	}
	wg.Wait()
	eq(t, receiveRun(t, f.run).ThreadID, c.ID)
	eq(t, f.idleStatus().ActiveCompacts, 1)
	f.s.ScanIdleCompactOnce(t.Context(), now.Add(2*time.Hour))
	eq(t, f.s.orch.LiveMessage(peer.ID), nil)
	f.run.finish <- "fail"
	f.waitIdle()
	eq(t, f.idleStatus().LastError == "", false)
	eq(t, f.idleStatus().LastCompactedAt, nil)
	f.s.ScanIdleCompactOnce(t.Context(), now.Add(time.Minute))
	eq(t, receiveRun(t, f.run).ThreadID, peer.ID)
	f.run.finish <- "summary"
	f.waitIdle()
	f.s.ScanIdleCompactOnce(t.Context(), now.Add(59*time.Minute))
	eq(t, f.idleStatus().ActiveCompacts, 0)
	ctx, cancel := context.WithCancel(t.Context())
	f.s.ScanIdleCompactOnce(ctx, now.Add(time.Hour))
	eq(t, receiveRun(t, f.run).ThreadID, c.ID)
	cancel()
	f.waitIdle()
	got, err := f.store.GetThread(c.ID)
	must(t, err)
	eq(t, got.RemoteSessionID, "warm")
	f.s.MonitorIdleCompact(ctx)
}

func TestIdleCompactChannelInterrupt(t *testing.T) {
	f, c, settled := compactFixture(t)
	_, err := f.store.CreateChannelBinding(model.ChannelBinding{
		ProjectID: c.ProjectID, ThreadID: c.ID, AdapterID: "mock",
		ConversationID: "room", ConversationKind: "group", RunningMode: "queue",
	}, false)
	must(t, err)
	now := seedIdleThread(t, f, c, 150000, 200000)
	f.s.idleCompact.status.Policy.Enabled = true
	events, unsubscribe := f.bus.Subscribe()
	defer unsubscribe()
	f.s.ScanIdleCompactOnce(t.Context(), now)
	eq(t, receiveRun(t, f.run).Compact, true)

	result, err := f.s.orch.ReceiveChannelEvent(t.Context(), "mock", model.ChannelEvent{
		EventID: "batch", MessageIDs: []string{"incoming"}, ReplyToID: "incoming", Text: "Continue here",
		Conversation: model.ChannelConversation{ID: "room", Kind: "group"},
		Sender:       model.ChannelSender{ID: "member", Tenant: "internal"},
	})
	must(t, err)
	eq(t, result.Status, "accepted")
	eq(t, result.ThreadID, c.ID)
	// The distiller is still blocked on finish. Only cancellation can let
	// the queued channel input start on the original session.
	req := receiveRun(t, f.run)
	eq(t, req.Compact, false)
	eq(t, req.ChannelBound, true)
	eq(t, req.RemoteSessionID, "warm")
	f.waitIdle()
	eq(t, f.idleStatus().LastError, "")
	got, err := f.store.GetThread(c.ID)
	must(t, err)
	eq(t, got.RemoteSessionID, "warm")
	eq(t, got.HistoryAfter, "")
	unsubscribe()
	for e := range events {
		if e.Type == "compact.failed" {
			t.Fatal("channel interruption published a compact failure")
		}
	}
	f.run.finish <- "answer"
	settled()
}

func TestIdleCompactIncomingMessage(t *testing.T) {
	for _, mode := range []string{"queue", "auto"} {
		t.Run(mode, func(t *testing.T) {
			f, c, now := idleFixture(t, 150000, 200000)
			f.s.idleCompact.status.Policy.Enabled = true
			f.s.ScanIdleCompactOnce(t.Context(), now)
			eq(t, receiveRun(t, f.run).Compact, true)
			f.request("POST", "/api/threads/"+c.ID+"/messages", response{"content": "continue", "mode": mode}, 200)
			req := receiveRun(t, f.run)
			eq(t, req.Compact, false)
			eq(t, req.RemoteSessionID, "warm")
			f.waitIdle()
			got, err := f.store.GetThread(c.ID)
			must(t, err)
			eq(t, got.RemoteSessionID, "warm")
			eq(t, got.HistoryAfter, "")
			eq(t, got.ContextTokens, 150000)
			f.run.finish <- "answer"
		})
	}
}

func TestContextPressureHTTPAndWS(t *testing.T) {
	f, c, _ := idleFixture(t, 500, 1000)
	_, err := f.store.CreateMessage(model.Message{ThreadID: c.ID, Role: "assistant", Usage: map[string]any{"context_tokens": 20000}}, nil)
	must(t, err)
	path := "/api/threads/" + c.ID
	got := decodeResponse[struct{ Thread model.Thread }](t, f.request("GET", path, nil, 200))
	want := model.ContextPressure{Level: "recommend", Ratio: .5, Tokens: 500, Window: 1000, Burn24h: 20000, Reason: "burn"}
	eq(t, got.Thread.ContextPressure, want)
	ws := f.ws(nil)
	f.request("POST", path+"/compact", nil, 200)
	receiveRun(t, f.run)
	read := func() model.ContextPressure {
		e := event(t, ws, "thread.updated", nil)
		raw, err := json.Marshal(e.Data["thread"])
		must(t, err)
		return decodeResponse[model.Thread](t, raw).ContextPressure
	}
	eq(t, read(), want)
	f.run.finish <- "summary"
	eq(t, read(), model.ContextPressure{Level: "ok", Window: 1000})
}
