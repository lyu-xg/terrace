package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/lyu-xg/terrace/internal/config"
	"github.com/lyu-xg/terrace/internal/db"
	"github.com/lyu-xg/terrace/internal/model"
	"github.com/lyu-xg/terrace/internal/orchestrator"
	"github.com/lyu-xg/terrace/internal/server"
	"github.com/lyu-xg/terrace/internal/worktree"
)

func TestChannelCLIAutoBindRunningMode(t *testing.T) {
	root := shortSocketDir(t)
	store, err := db.Open(filepath.Join(root, "projects.db"), "")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	p, coord, err := store.CreateProject(model.Project{Name: "Template", WorkspacePath: root})
	if err != nil {
		t.Fatal(err)
	}
	bus, wm := orchestrator.NewEventBus(), &worktree.Manager{}
	orch := orchestrator.New(orchestrator.Options{Store: store, Bus: bus, Worktrees: wm})
	s, err := server.New(server.Options{Config: &config.Config{}, Store: store, Orchestrator: orch, Bus: bus, Worktrees: wm})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Shutdown(t.Context())
	socket := filepath.Join(root, "operator.sock")
	op := httptest.NewUnstartedServer(s.OperatorHandler())
	op.Listener.Close()
	op.Listener, err = net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	op.Start()
	defer op.Close()

	bin := terraceTestBinary(t)
	cli := func(wantErr, action string, args ...string) []byte {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), bin, append([]string{"channel", "autobind", action, "--adapter", "mock", "--server", socket}, args...)...)
		cmd.Env = append(os.Environ(), "GORACE=atexit_sleep_ms=0")
		out, err := cmd.CombinedOutput()
		if wantErr == "" && err != nil || wantErr != "" && (err == nil || !bytes.Contains(out, []byte(wantErr))) {
			t.Fatalf("autobind %s %v: %v\n%s", action, args, err, out)
		}
		return out
	}
	show := func(want, topic string) {
		t.Helper()
		var policy struct {
			RunningMode string `json:"running_mode"`
			TopicMode   string `json:"topic_mode"`
		}
		out := cli("", "show")
		if err := json.Unmarshal(out, &policy); err != nil || policy.RunningMode != want || policy.TopicMode != topic {
			t.Fatalf("autobind show = %s, want running_mode %q: %v", out, want, err)
		}
	}
	args := []string{"--template-project", p.ID, "--tenant-keys", "tenant"}
	cli("", "set", args...)
	show("queue", "shared")
	cli("", "set", append(args, "--running-mode", "steer", "--topic-mode", "per_topic")...)
	cli("HTTP 400", "set", append(args, "--running-mode", "invalid")...)
	cli("HTTP 400", "set", append(args, "--topic-mode", "bad")...)
	show("steer", "per_topic")
	cli("", "set", append(args, "--topic-mode", "on_reply")...)
	show("queue", "on_reply")
	policyPath := filepath.Join(root, "policy.json")
	const rawPolicy = `{"runner_bridge":"isolated"}`
	if err := os.WriteFile(policyPath, []byte(rawPolicy), 0600); err != nil {
		t.Fatal(err)
	}
	for _, raw := range []string{rawPolicy, "@" + policyPath} {
		cli("", "set", append(args, "--outbound-mode", "explicit", "--exec-policy", raw)...)
		var policy model.AutoBindPolicy
		if err := json.Unmarshal(cli("", "show"), &policy); err != nil || policy.OutboundMode != "explicit" || policy.ExecPolicy.RunnerBridge != "isolated" {
			t.Fatal(policy, err)
		}
	}
	cli("invalid exec_policy", "set", append(args, "--exec-policy", `{"bad":true}`)...)
	t.Run("operator policies", func(t *testing.T) {
		ops := func(fail bool, args ...string) string {
			t.Helper()
			cmd := exec.CommandContext(t.Context(), bin, append([]string{"ops"}, append(args, "--socket", socket)...)...)
			cmd.Env = append(os.Environ(), "GORACE=atexit_sleep_ms=0")
			data, err := cmd.CombinedOutput()
			if fail != (err != nil) {
				t.Fatalf("%v: %s %v", args, data, err)
			}
			return strings.TrimSpace(string(data))
		}
		project := []string{"project", "exec-policy", p.ID}
		for _, flag := range [][]string{{"--json", rawPolicy}, {"--file", policyPath}} {
			ops(false, append(project, flag...)...)
			if got := ops(false, project...); got != rawPolicy {
				t.Fatal(got)
			}
			ops(false, append(project, "--clear")...)
			if got := ops(false, project...); got != "null" {
				t.Fatal(got)
			}
		}
		ops(true, append(project, "--json", `{"bad":true}`)...)
		ops(true, append(project, "--json", rawPolicy, "--clear")...)
		if got := ops(true, append(project, "--file", "")...); !strings.Contains(got, "--file requires a non-empty path") {
			t.Fatal(got)
		}
		if got := ops(true, "project", "exec-policy", "missing"); !strings.Contains(got, "policy request: 404 Not Found: Project not found") {
			t.Fatal(got)
		}
		if err := store.CreateBridgePairing("hash", model.BridgePairing{Name: "Test", AllowedMode: "runner"}); err != nil {
			t.Fatal(err)
		}
		id, err := store.RedeemBridgePairing("hash", "runner", "key")
		if err != nil {
			t.Fatal(err)
		}
		base := []string{"bridge", "configure", id}
		ops(false, append(base, "--allow-unrestricted", "--max-turns", "3", "--project-allowlist", "a,b", "--project-allowlist", "c")...)
		var b model.AgentBridge
		if err = json.Unmarshal([]byte(ops(false, append(base, "--json")...)), &b); err != nil || !b.Policy.AllowUnrestricted || !slices.Equal(b.Policy.ProjectAllowlist, []string{"a", "b", "c"}) {
			t.Fatal(b.Policy, err)
		}
		ops(false, append(base, "--allow-unrestricted=false", "--project-allowlist=")...)
		got, err := store.GetBridge(id)
		if err != nil || got.Policy.AllowUnrestricted || len(got.Policy.ProjectAllowlist) != 0 || got.Policy.MaxTurns != 3 {
			t.Fatal(got, err)
		}
		ops(true, append(base, "--max-turns=-1")...)
	})

	t.Run("exec policy", func(t *testing.T) {
		b, err := store.CreateChannelBinding(model.ChannelBinding{ProjectID: p.ID, ThreadID: coord.ID, AdapterID: "mock", ConversationID: "room", ConversationKind: "group"}, false)
		if err != nil {
			t.Fatal(err)
		}
		t.Run("outbound mode and alerts", func(t *testing.T) {
			command := func(cmd string, fail bool, args ...string) []byte {
				t.Helper()
				child := exec.CommandContext(t.Context(), bin, append([]string{"channel", cmd, "--server", socket, "--project", p.ID}, args...)...)
				child.Env = append(os.Environ(), "GORACE=atexit_sleep_ms=0")
				data, err := child.CombinedOutput()
				if (err != nil) != fail {
					t.Fatalf("%s: %v %s", cmd, err, data)
				}
				return data
			}
			for _, mode := range []string{"legacy", "invalid", "explicit"} {
				command("configure", mode == "invalid", "--binding", b.ID, "--outbound-mode", mode)
			}
			got, err := store.GetChannelBinding(p.ID, b.ID)
			if err != nil || got.OutboundMode != "explicit" {
				t.Fatal(got, err)
			}
			command("configure", false, "--binding", b.ID, "--topic-mode", "on_reply")
			child := exec.CommandContext(t.Context(), bin, "channel", "send", "--server", socket, "--binding", b.ID, "--new-topic", "--text", "Opening", "--json")
			child.Env = append(os.Environ(), "GORACE=atexit_sleep_ms=0")
			data, err := child.CombinedOutput()
			if err != nil {
				t.Fatal(err, string(data))
			}
			var sent model.ChannelOutboundResult
			if err := json.Unmarshal(data, &sent); err != nil || sent.Status != "queued" || !sent.Created || sent.ThreadID == coord.ID {
				t.Fatal(err, sent)
			}
			items, _, err := store.ClaimChannelOutbox(b.AdapterID, 10)
			if err != nil || len(items) != 1 || items[0].ID != sent.OutboxID || items[0].Content != "Opening" {
				t.Fatal(err, items)
			}
			m, err := store.CreateMessage(model.Message{ThreadID: coord.ID, Role: "assistant", Status: "streaming", ChannelOrigin: &model.ChannelOrigin{Delivery: model.ChannelDelivery{BindingID: b.ID, CausalID: "delivery"}}}, nil)
			if err != nil {
				t.Fatal(err)
			}
			if err := store.UpdateMessage(m.ID, model.MessagePatch{Status: new("error"), ChannelFinish: &model.ChannelFinish{Kind: "turn_failed"}}); err != nil {
				t.Fatal(err)
			}
			var alerts []model.ChannelOpsAlert
			if err := json.Unmarshal(command("alerts", false, "--unacked"), &alerts); err != nil || len(alerts) != 1 {
				t.Fatal(err, alerts)
			}
			command("alerts", false, "--ack", alerts[0].ID)
			if got := strings.TrimSpace(string(command("alerts", false, "--unacked"))); got != "[]" {
				t.Fatal(got)
			}
		})
		for _, raw := range []string{`{"unrestricted":false}`, `null`, `{"env_set":{"LD_PRELOAD":"private-test-value"}}`} {
			cmd := exec.CommandContext(t.Context(), bin, "channel", "configure", "--server", socket, "--project", p.ID, "--binding", b.ID, "--exec-policy", raw)
			cmd.Env = append(os.Environ(), "GORACE=atexit_sleep_ms=0")
			out, err := cmd.CombinedOutput()
			if strings.Contains(raw, "LD_PRELOAD") {
				if err == nil || bytes.Contains(out, []byte("private-test-value")) {
					t.Fatal("accepted or exposed invalid flag")
				}
				continue
			}
			if err != nil {
				t.Fatal(err)
			}
			got, err := store.GetChannelBinding(p.ID, b.ID)
			if err != nil || got.ExecPolicy.RestrictsExecution() != (raw != "null") {
				t.Fatal("incorrect CLI policy", err)
			}
		}
	})
}

func TestChannelCLICutover(t *testing.T) {
	f := newDetachedFixture(t, terraceTestBinary(t))
	tokenFile, adapterSocket := filepath.Join(f.root, "token"), filepath.Join(f.root, "adapter.sock")
	f.check(os.WriteFile(tokenFile, []byte("fixture-token"), 0600))
	recFile := filepath.Join(f.root, "recorder")
	otherFile := filepath.Join(f.root, "other")
	f.check(os.WriteFile(recFile, []byte("recorder-token"), 0600))
	f.check(os.WriteFile(otherFile, []byte("other-token"), 0600))
	f.start("--channel-uds", adapterSocket, "--channel-adapter", "mock="+tokenFile,
		"--channel-recorder", "mock="+recFile, "--channel-recorder", "other="+otherFile)
	adapter := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", adapterSocket)
	}}}
	defer adapter.CloseIdleConnections()
	postAdapter := func(token, path, body string, want int) {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), "POST", "http://localhost"+path, strings.NewReader(body))
		f.check(err)
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		resp, err := adapter.Do(req)
		f.check(err)
		defer resp.Body.Close()
		if resp.StatusCode != want {
			t.Fatalf("adapter POST %s: %s", path, resp.Status)
		}
	}
	postAdapter("recorder-token", "/channel/v1/outbound/send", "{}", 403)
	postAdapter("other-token", "/channel/v1/events", "{}", 403)
	postAdapter("fixture-token", "/channel/v1/discoveries", `{"id":"room","kind":"group","title":"Build room"}`, 200)
	postAdapter("fixture-token", "/api/channel-bindings/apply", `{"bindings":[]}`, 404)
	var created struct {
		Project     model.Project
		Coordinator model.Thread
	}
	f.api("POST", "/api/projects", map[string]string{"name": "Fixture", "workspace_path": f.workspace, "coordinator_driver": "agy"}, &created)
	project := created.Project.ID
	threadPath := "/api/threads/" + created.Coordinator.ID
	assertHandle := func(want string) {
		t.Helper()
		var result struct{ Thread model.Thread }
		f.api("GET", threadPath, nil, &result)
		if result.Thread.Handle != want {
			t.Fatalf("Coordinator handle = %q, want %q", result.Thread.Handle, want)
		}
	}
	assertHandle("coordinator")
	cli := func(wantErr string, args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), f.bin, append([]string{"channel"}, args...)...)
		cmd.Env = append(slices.Clone(f.env), "TERRACE_SERVER=unix://"+f.socket)
		cmd.Dir = f.root
		var stdout, stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		err := cmd.Run()
		if wantErr == "" && err != nil || wantErr != "" && (err == nil || !strings.Contains(stderr.String(), wantErr)) {
			t.Fatalf("channel %v: %v\n%s\n%s", args, err, stdout.String(), stderr.String())
		}
		if args[0] == "record" && strings.HasSuffix(stdout.String(), " \n") {
			t.Fatalf("trailing space in %q", stdout.String())
		}
		return strings.TrimSpace(stdout.String())
	}
	inventory := func() model.ChannelInventory {
		t.Helper()
		var inv model.ChannelInventory
		f.check(json.Unmarshal([]byte(cli("", "list", "--json")), &inv))
		return inv
	}
	before := inventory()
	if len(before.Discoveries) != 1 || before.Discoveries[0].LastSeen == "" || before.Discoveries[0].Title != "Build room" {
		t.Fatal(before)
	}
	e := model.ChannelBindEntry{ProjectID: project, AdapterID: "mock", ConversationID: "room", ConversationKind: "group"}
	path := filepath.Join(f.root, "plan.json")
	plan := func(entries ...model.ChannelBindEntry) {
		t.Helper()
		raw, err := json.Marshal(map[string]any{"bindings": entries})
		f.check(err)
		f.check(os.WriteFile(path, raw, 0600))
	}
	apply := func(wantErr string, flags ...string) []model.ChannelPlanResult {
		t.Helper()
		out := cli(wantErr, append([]string{"apply", "-f", path, "--json"}, flags...)...)
		var results []model.ChannelPlanResult
		f.check(json.Unmarshal([]byte(out), &results))
		return results
	}
	bad := e
	bad.ConversationID = "conflicting-room"
	other := e
	other.ProjectID = "absent"
	plan(e, bad, other)
	rejected := apply("409")
	if len(rejected) != 3 || rejected[0].Status != "not_applied" || rejected[1].Status != "error" || rejected[2].Status != "error" {
		t.Fatal(rejected)
	}
	assertHandle("coordinator")
	mistyped := e
	mistyped.ConversationKind = "direct"
	plan(mistyped)
	mismatch := apply("", "--dry-run")
	if len(mismatch) != 1 || mismatch[0].Binding.ConversationKind != "direct" || mismatch[0].DiscoveredKind != "group" {
		t.Fatal(mismatch)
	}
	plan(e)
	preview := cli("", "apply", "-f", path, "--dry-run")
	if !strings.Contains(preview, "KIND") || !strings.Contains(preview, `"group"`) {
		t.Fatal(preview)
	}
	if rows := apply("", "--dry-run"); len(rows) != 1 || rows[0].Status != "would_create" || rows[0].Binding.ID != "" {
		t.Fatal(rows)
	}
	if inv := inventory(); len(inv.Bindings) != 0 || !slices.Equal(inv.Discoveries, before.Discoveries) {
		t.Fatal(inv)
	}
	assertHandle("coordinator")
	rows := apply("")
	if len(rows) != 1 || rows[0].Status != "created" || rows[0].Binding.ThreadID != created.Coordinator.ID {
		t.Fatal(rows)
	}
	assertHandle("build-room")
	id := rows[0].Binding.ID
	// ServeMux uses different redirect codes across supported Go toolchains.
	cli("HTTP 3", "disable", "--project", project, "--binding", ".")
	if rows = apply(""); rows[0].Status != "unchanged" || rows[0].Binding.ID != id {
		t.Fatal(rows)
	}
	assertHandle("build-room")
	if inv := inventory(); len(inv.Bindings) != 1 || inv.Bindings[0].LastSeen != before.Discoveries[0].LastSeen || len(inv.Discoveries) != 0 {
		t.Fatal(inv)
	}
	cli("", "configure", "--project", project, "--binding", id, "--running-mode", "steer", "--owner-ids", "alice,bob")
	if b := inventory().Bindings[0]; b.RunningMode != "steer" || !slices.Equal(b.OwnerIDs, []string{"alice", "bob"}) {
		t.Fatal(b)
	}
	cli("", "configure", "--project", project, "--binding", id, "--owner-ids", "")
	if b := inventory().Bindings[0]; b.RunningMode != "steer" || len(b.OwnerIDs) != 0 {
		t.Fatal(b)
	}
	cli("", "disable", "--project", project, "--binding", id)
	if b := inventory().Bindings[0]; b.DisabledAt == "" {
		t.Fatal(b)
	}
	f.api("POST", threadPath+"/messages", map[string]string{"content": "History"}, nil)
	f.streamingAgy(threadPath)
	bind := []string{"bind", "--project", project, "--adapter", "mock", "--conversation", "direct", "--kind", "direct"}
	cli("409", append(slices.Clone(bind), "--reset-session")...)
	f.touch("release")
	f.complete(threadPath, "done")
	cli("reset_session", bind...)
	id = cli("", append(bind, "--reset-session")...)
	if !strings.HasPrefix(id, "bind_") {
		t.Fatal(id)
	}
	var sent, recorded model.ChannelOutboundResult
	f.check(json.Unmarshal([]byte(cli("", "send", "--server", f.socket, "--binding", id, "--text", "Release ready", "--source-label", "Build bot", "--idempotency-key", "release", "--json")), &sent))
	if sent.Status != "queued" || sent.OutboxID == "" || sent.ThreadID != created.Coordinator.ID {
		t.Fatal(sent)
	}
	f.check(json.Unmarshal([]byte(cli("", "record", "--adapter", "mock", "--conversation", "direct", "--topic-id", "topic", "--root-id", "root", "--text", "**Build**", "--content-kind", "markdown", "--platform-message-id", "first", "--platform-message-id", "second", "--sent-at", "2025-03-14T00:00:00Z", "--json")), &recorded))
	if recorded.Status != "recorded" || recorded.MessageID == "" || recorded.OutboxID != "" {
		t.Fatal(recorded)
	}
	if got := cli("", "record", "--thread", created.Coordinator.ID, "--text", "echo", "--platform-message-id", "second"); !strings.Contains(got, "duplicate "+created.Coordinator.ID+" "+recorded.MessageID) {
		t.Fatal(got)
	}
	cli("--platform-message-id", "record", "--thread", created.Coordinator.ID, "--text", "unkeyed")
	cli("", "configure", "--project", project, "--binding", id, "--topic-mode", "on_reply")
	args := []string{"send", "-binding", id, "-new-topic", "-text", "Opening", "-thread-context", "Internal note", "-idempotency-key", "opening", "-json"}
	var opened, retry model.ChannelOutboundResult
	f.check(json.Unmarshal([]byte(cli("", args...)), &opened))
	f.check(json.Unmarshal([]byte(cli("", args...)), &retry))
	if !opened.Created || opened.ThreadID == created.Coordinator.ID || opened.Status != "queued" ||
		retry.Status != "duplicate" || retry.Created || retry.ThreadID != opened.ThreadID || retry.MessageID != opened.MessageID {
		t.Fatal(opened, retry)
	}
}

func TestChannelCLISendRejectsRecordFlags(t *testing.T) {
	for _, name := range []string{"--sent-at", "--platform-message-id"} {
		err := runChannel([]string{"send", "--thread", "example", "--text", "message", name, "value"}, io.Discard, io.Discard)
		if err == nil || !strings.Contains(err.Error(), "flag provided but not defined") {
			t.Fatalf("send accepted %s: %v", name, err)
		}
	}
}

func TestChannelCLIRejectsWrongEndpointAndPlan(t *testing.T) {
	err := runChannel([]string{"list", "--server", "https://example.invalid"}, io.Discard, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "Unix socket") {
		t.Fatalf("TCP: %v", err)
	}
	file := filepath.Join(t.TempDir(), "plan.json")
	for _, raw := range []string{`{"bindings":[{"owner_id":"typo"}]}`, `{"bindings":[]} {}`, `{}`} {
		if err := os.WriteFile(file, []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := readChannelPlan(file); err == nil {
			t.Fatalf("accepted %s", raw)
		}
	}
}
