package mcp

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func shortSocketDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "t-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func TestHubCapabilityAuthorization(t *testing.T) {
	var tokens TokenRegistry
	worker := tokens.Issue("project-1", "thread-1", "worker")
	coordinator := tokens.Issue("project-1", "thread-2", "coordinator")
	for _, token := range []string{worker, coordinator} {
		secret, err := hex.DecodeString(token)
		if err != nil || len(secret) != 32 {
			t.Fatal("token does not encode 32 bytes")
		}
	}
	if worker == coordinator {
		t.Fatal("distinct turns received the same capability")
	}

	var calls atomic.Int32
	path := filepath.Join(shortSocketDir(t), "hub.sock")
	server := NewHubServer(path, &tokens, func(_ context.Context, id Identity, tool string, args map[string]any) (any, error) {
		calls.Add(1)
		return map[string]any{"id": id, "tool": tool, "args": args}, nil
	})
	if err := server.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { server.Close() })

	conn, err := net.DialTimeout("unix", path, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	if err := conn.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	out, in := json.NewEncoder(conn), json.NewDecoder(conn)
	type reply struct {
		ID    Identity
		Tool  string
		Args  map[string]any
		Error string
	}
	call := func(req map[string]any) reply {
		t.Helper()
		if err := out.Encode(req); err != nil {
			t.Fatal(err)
		}
		var response reply
		if err := in.Decode(&response); err != nil {
			t.Fatal(err)
		}
		return response
	}
	forged := map[string]any{
		"token": worker, "tool": "project_memory_list", "args": map[string]any{"category": "notes"},
		"project_id": "other-project", "thread_id": "thread-2", "role": "coordinator",
	}
	got := call(forged)
	if got.ID != (Identity{ProjectID: "project-1", ThreadID: "thread-1", Role: "worker"}) ||
		got.Tool != "project_memory_list" || got.Args["category"] != "notes" || got.Error != "" {
		t.Fatalf("incorrect identity or arguments: %+v", got)
	}
	for _, name := range []string{"list_worker_runtimes", "spawn_worker_thread", "run_worker_check", "land_worker_thread"} {
		forged["tool"] = name
		got = call(forged)
		if !strings.Contains(got.Error, "only available to the Coordinator") {
			t.Fatalf("forged coordinator capability accepted for %s: %+v", name, got)
		}
	}
	forged["token"] = coordinator
	got = call(forged)
	if got.ID != (Identity{ProjectID: "project-1", ThreadID: "thread-2", Role: "coordinator"}) || got.Error != "" {
		t.Fatalf("coordinator capability was rejected: %+v", got)
	}

	const unauthorized = "unauthorized MCP capability token"
	delete(forged, "token")
	if got := call(forged); got.Error != unauthorized {
		t.Fatalf("missing token: %+v", got)
	}
	for _, invalid := range []any{"wrong", 123, nil} {
		forged["token"] = invalid
		if got := call(forged); got.Error != unauthorized {
			t.Fatalf("invalid token %v: %+v", invalid, got)
		}
	}
	tokens.Revoke(worker)
	forged["token"] = worker
	forged["tool"] = "project_memory_list"
	if got := call(forged); got.Error != unauthorized {
		t.Fatalf("revoked token: %+v", got)
	}
	if got := calls.Load(); got != 2 {
		t.Fatalf("handler ran %d times, want 2", got)
	}
}

func TestHubSocketLifecycle(t *testing.T) {
	var tokens TokenRegistry
	handler := func(context.Context, Identity, string, map[string]any) (any, error) {
		return nil, nil
	}
	dir := shortSocketDir(t)
	path := filepath.Join(dir, "hub.sock")
	stale, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	stale.SetUnlinkOnClose(false)
	if err := stale.Close(); err != nil {
		t.Fatal(err)
	}
	server := NewHubServer(path, &tokens, handler)
	if err := server.Start(); err != nil {
		t.Fatalf("restart on stale Unix socket: %v", err)
	}
	t.Cleanup(func() { server.Close() })
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 || info.Mode()&os.ModeSocket == 0 {
		t.Fatalf("socket mode = %v, want Unix socket with 0600 permissions", info.Mode())
	}
	if err := NewHubServer(path, &tokens, handler).Start(); err == nil || !strings.Contains(err.Error(), "already in use") {
		t.Fatalf("starting on a live socket: %v", err)
	}

	conn, err := net.DialTimeout("unix", path, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatal(err)
	}
	// Round trip once so Close is tested on an accepted connection.
	if _, err := io.WriteString(conn, "{}\n"); err != nil {
		t.Fatal(err)
	}
	var response map[string]string
	if err := json.NewDecoder(conn).Decode(&response); err != nil {
		t.Fatal(err)
	}
	if err := server.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("closed socket was left behind: %v", err)
	}
	var data [1]byte
	if _, err := conn.Read(data[:]); !errors.Is(err, io.EOF) {
		t.Fatalf("client connection did not close: %v", err)
	}

	occupied := filepath.Join(dir, "occupied")
	if err := os.WriteFile(occupied, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := NewHubServer(occupied, &tokens, handler).Start(); err == nil {
		t.Fatal("started on a regular file")
	}
	if data, err := os.ReadFile(occupied); err != nil || string(data) != "keep" {
		t.Fatalf("regular file was changed: %q, %v", data, err)
	}
	longPath := filepath.Join(dir, strings.Repeat("a", 200), "hub.sock")
	if err := NewHubServer(longPath, &tokens, handler).Start(); err == nil || !strings.Contains(err.Error(), "path is too long") {
		t.Fatalf("overlong path check: %v", err)
	}
	if _, err := os.Stat(filepath.Dir(longPath)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("overlong socket path directory was created: %v", err)
	}
}

func TestHubRejectsOversizedLines(t *testing.T) {
	var tokens TokenRegistry
	token := tokens.Issue("project", "thread", "worker")
	var called atomic.Bool
	path := filepath.Join(shortSocketDir(t), "hub.sock")
	server := NewHubServer(path, &tokens, func(context.Context, Identity, string, map[string]any) (any, error) {
		called.Store(true)
		return nil, nil
	})
	if err := server.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { server.Close() })
	conn, err := net.DialTimeout("unix", path, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(5 * time.Second))
	json.NewEncoder(conn).Encode(map[string]any{
		"token": token, "tool": "project_memory_write",
		"args": map[string]any{"content": strings.Repeat("x", maxLineSize)},
	})
	var response map[string]string
	if err := json.NewDecoder(conn).Decode(&response); err != nil || !strings.Contains(response["error"], "exceeds maximum size") {
		t.Fatalf("oversized line did not return structured hubError: %v, %v", response, err)
	}
	var trailing [1]byte
	if n, err := conn.Read(trailing[:]); n != 0 || err == nil || errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("oversized line connection remained open after error reply: %d, %v", n, err)
	}
	if called.Load() {
		t.Fatal("oversized request reached the handler")
	}
}

func TestTokenRegistryRestoreCancelsPreviousContext(t *testing.T) {
	registry := NewTokenRegistry()
	token := registry.Issue("project", "thread", "worker")
	_, bound, cancel, ok := registry.bind(context.Background(), token, "")
	if !ok {
		t.Fatal("bind failed for issued token")
	}
	defer cancel()

	registry.Restore(token, Identity{ProjectID: "project", ThreadID: "thread", Role: "coordinator"})
	select {
	case <-bound.Done():
	case <-time.After(time.Second):
		t.Fatal("Restore overwriting an existing token did not cancel the previous context")
	}
	id, ok := registry.Lookup(token)
	if !ok || id.Role != "coordinator" {
		t.Fatalf("restored identity = %+v (ok=%v), want coordinator", id, ok)
	}
}

func TestStdioBridgeRoundTrip(t *testing.T) {
	var tokens TokenRegistry
	token := tokens.Issue("project", "thread", "worker")
	path := filepath.Join(shortSocketDir(t), "hub.sock")
	server := NewHubServer(path, &tokens, func(_ context.Context, id Identity, tool string, args map[string]any) (any, error) {
		if tool == "project_library_read" {
			return nil, errors.New("Library item not found")
		}
		return map[string]any{"thread": id.ThreadID, "content": args["content"]}, nil
	})
	if err := server.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { server.Close() })
	t.Setenv("TERRACE_HUB_SOCK", path)
	t.Setenv(ToolActivityPathEnv, "")
	t.Setenv("TERRACE_MCP_TOKEN", token)
	t.Setenv("TERRACE_THREAD_ROLE", "coordinator")
	input := strings.NewReader(`
{"jsonrpc":"2.0","id":1,"method":"initialize"}
{"jsonrpc":"2.0","method":"notifications/initialized"}
{"jsonrpc":"2.0","id":"ping","method":"ping"}
{"jsonrpc":"2.0","id":2,"method":"tools/list"}
{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"project_memory_write","arguments":{"content":"内容 <draft>"}}}
{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"spawn_worker_thread","arguments":{"role":"coordinator"}}}
{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"project_library_read","arguments":{"item_id":"missing"}}}
{"jsonrpc":"2.0","id":6,"method":"unknown"}
`)
	var output bytes.Buffer
	if err := RunStdioBridge(input, &output); err != nil {
		t.Fatal(err)
	}
	dec := json.NewDecoder(&output)
	for _, id := range []string{`1`, `"ping"`, `2`, `3`, `4`, `5`, `6`} {
		var response struct {
			JSONRPC string
			ID      json.RawMessage
			Result  json.RawMessage
			Error   *rpcError
		}
		if err := dec.Decode(&response); err != nil {
			t.Fatalf("missing response for %s: %v", id, err)
		}
		if response.JSONRPC != "2.0" || string(response.ID) != id {
			t.Fatalf("response for %s: %+v", id, response)
		}
		switch id {
		case `1`:
			var init struct {
				ProtocolVersion string
				Capabilities    map[string]json.RawMessage
				ServerInfo      map[string]string
			}
			if err := json.Unmarshal(response.Result, &init); err != nil {
				t.Fatal(err)
			}
			if init.ProtocolVersion != "2024-11-05" || init.ServerInfo["name"] != "terrace-project-hub" ||
				init.ServerInfo["version"] != "1.0.0" || string(init.Capabilities["tools"]) != "{}" {
				t.Fatalf("initialize response: %s", response.Result)
			}
		case `"ping"`:
			if string(response.Result) != "{}" {
				t.Fatalf("ping response: %s", response.Result)
			}
		case `2`:
			assertToolCatalog(t, response.Result, []string{
				"create_project_task", "list_project_tasks", "get_project_task", "start_project_task", "cancel_project_task", "resume_project_task",
				"ask_user", "list_coordinators", "set_my_charter", "update_project_description", "list_peer_projects", "message_coordinator", "list_worker_runtimes", "compare_workers", "get_comparison", "resolve_comparison", "spawn_worker_thread", "message_worker_thread", "list_worker_threads", "read_worker_thread",
				"get_worker_diff", "run_worker_check", "land_worker_thread", "list_notes", "read_note", "cancel_worker_thread", "resolve_worker_thread",
			})
		case `3`, `4`, `5`:
			var result toolResult
			if err := json.Unmarshal(response.Result, &result); err != nil {
				t.Fatal(err)
			}
			if len(result.Content) != 1 || result.Content[0].Type != "text" || result.IsError != (id != `3`) {
				t.Fatalf("tool response: %s", response.Result)
			}
			var content map[string]string
			if err := json.Unmarshal([]byte(result.Content[0].Text), &content); err != nil {
				t.Fatal(err)
			}
			switch id {
			case `3`:
				if content["thread"] != "thread" || content["content"] != "内容 <draft>" {
					t.Fatalf("tool response data: %+v", content)
				}
			case `4`:
				if !strings.Contains(content["error"], "only available to the Coordinator") {
					t.Fatalf("forged coordinator role: %+v", content)
				}
			case `5`:
				if content["error"] != "Library item not found" {
					t.Fatalf("handler error: %+v", content)
				}
			}
		case `6`:
			if response.Error == nil || response.Error.Code != -32601 {
				t.Fatalf("unknown method response: %+v", response)
			}
		}
	}
	if err := dec.Decode(new(json.RawMessage)); !errors.Is(err, io.EOF) {
		t.Fatalf("unexpected response after the last request: %v", err)
	}

	t.Setenv("TERRACE_THREAD_ROLE", "")
	output.Reset()
	if err := RunStdioBridge(strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`), &output); err != nil {
		t.Fatal(err)
	}
	var workerList struct{ Result json.RawMessage }
	if err := json.Unmarshal(output.Bytes(), &workerList); err != nil {
		t.Fatal(err)
	}
	assertToolCatalog(t, workerList.Result, []string{"update_plan", "report_to_coordinator", "list_sibling_threads"})
}

func TestWorkerDriverDiscovery(t *testing.T) {
	var tokens TokenRegistry
	path := filepath.Join(shortSocketDir(t), "hub.sock")
	server := NewHubServer(path, &tokens, func(context.Context, Identity, string, map[string]any) (any, error) {
		t.Error("discovery dispatched a tool")
		return nil, nil
	})
	env := bridgeEnv{role: "coordinator", token: tokens.Issue("project", "thread", "coordinator"), socketPath: path}
	list := func() toolProperty {
		t.Helper()
		resp := env.handle(rpcRequest{Method: "tools/list"})
		for _, tool := range resp.Result.(map[string]any)["tools"].([]toolDefinition) {
			if tool.Name == "spawn_worker_thread" {
				return tool.InputSchema.Properties["driver"]
			}
		}
		t.Fatal("missing spawn_worker_thread")
		return toolProperty{}
	}
	if err := server.Start(); err != nil {
		t.Fatal(err)
	}
	all := list()
	if err := server.Shutdown(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(all.Enum, []string{"claude", "codex", "pi", "agy"}) {
		t.Fatalf("nil callback: %v", all.Enum)
	}

	var offline atomic.Bool
	server.AvailableDrivers = func(string) []string {
		if offline.Load() {
			return []string{}
		}
		return []string{"codex", "pi", "agy"}
	}
	if err := server.Start(); err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	if got := list(); !slices.Equal(got.Enum, []string{"codex", "pi", "agy"}) {
		t.Fatalf("filtered drivers: %v", got.Enum)
	}
	offline.Store(true)
	if got := list(); len(got.Enum) != 0 || !strings.Contains(got.Description, "No worker drivers") {
		t.Fatalf("offline: %+v", got)
	}
	offline.Store(false)
	tokens.Revoke(env.token)
	if got := list(); len(got.Enum) != 0 {
		t.Fatalf("revoked capability disclosed drivers: %v", got.Enum)
	}
	env.socketPath = ""
	if got := list(); !slices.Equal(got.Enum, all.Enum) {
		t.Fatalf("standalone catalog mutated: %v", got.Enum)
	}
}

func TestStdioBridgeRecordsToolActivity(t *testing.T) {
	dir := t.TempDir()
	activity := filepath.Join(dir, "activity")
	t.Setenv(ToolActivityPathEnv, activity)
	t.Setenv("TERRACE_HUB_SOCK", filepath.Join(dir, "missing.sock"))

	run := func(input string) string {
		t.Helper()
		var reply bytes.Buffer
		if err := RunStdioBridge(strings.NewReader(input), &reply); err != nil {
			t.Fatal(err)
		}
		return reply.String()
	}
	run(`{"id":1,"method":"initialize"}
{"id":2,"method":"tools/list"}`)
	if _, err := os.Stat(activity); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("MCP discovery marked tool activity: %v", err)
	}
	const toolCall = `{"id":3,"method":"tools/call","params":{"name":"project_memory_write"}}`
	run(toolCall)
	if info, err := os.Stat(activity); err != nil || !info.IsDir() {
		t.Fatalf("tool activity was not recorded before attempting the hub connection: %v", err)
	}
	if err := os.Remove(activity); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(activity, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if reply := run(toolCall); !strings.Contains(reply, "could not record tool activity") {
		t.Fatalf("retired attempt did not reject a late tool call: %s", reply)
	}
}

func assertToolCatalog(t *testing.T, result json.RawMessage, roleTools []string) {
	t.Helper()
	var catalog struct{ Tools []toolDefinition }
	if err := json.Unmarshal(result, &catalog); err != nil {
		t.Fatal(err)
	}
	want := append(append([]string{}, roleTools...), "request_approval", "project_memory_list", "project_memory_write", "project_memory_patch",
		"project_memory_search", "project_library_search", "project_library_read", "project_library_promote_artifact", "project_library_promote_file", "read_board", "update_board")
	var names []string
	for _, tool := range catalog.Tools {
		names = append(names, tool.Name)
		if tool.Description == "" || tool.InputSchema.Type != "object" || tool.InputSchema.Properties == nil {
			t.Fatalf("incomplete schema for %s: %+v", tool.Name, tool)
		}
		if tool.Name == "spawn_worker_thread" {
			// This round trip deliberately presents a worker token with a forged role.
			if drivers := tool.InputSchema.Properties["driver"].Enum; len(drivers) != 0 {
				t.Fatalf("worker capability disclosed drivers: %v", drivers)
			}
			props := tool.InputSchema.Properties
			if props["access_mode"].Default != "write" || !slices.Equal(props["access_mode"].Enum, []string{"write", "read_only"}) || props["pin_runtime"].Type != "boolean" || props["pin_runtime"].Default != false {
				t.Fatalf("invalid worker settings: %+v", props)
			}
			for _, property := range []string{"repo", "subdir", "base_branch", "base_sha", "access_mode", "bridge"} {
				if tool.InputSchema.Properties[property].Type != "string" || slices.Contains(tool.InputSchema.Required, property) {
					t.Fatalf("invalid optional %s schema: %+v", property, tool.InputSchema)
				}
			}
		}
		switch tool.Name {
		case "update_board":
			schema := tool.InputSchema
			if !slices.Equal(schema.Required, []string{"content", "expected_version"}) || len(schema.Properties) != 3 ||
				schema.Properties["content"].Type != "string" || schema.Properties["expected_version"].Type != "integer" ||
				schema.Properties["title"].MaxLength != 120 {
				t.Fatalf("invalid board schema: %+v", schema)
			}
		case "project_library_promote_file":
			schema := tool.InputSchema
			if !slices.Equal(schema.Required, []string{"path", "title"}) || schema.Properties["path"].Type != "string" ||
				schema.Properties["title"].MaxLength != 200 || schema.Properties["caption"].MaxLength != 1000 ||
				schema.Properties["tags"].Items == nil || schema.Properties["tags"].Items.Type != "string" ||
				schema.Properties["supersedes_item_id"].Type != "string" {
				t.Fatalf("invalid file evidence schema: %+v", schema)
			}
		case "compare_workers":
			props := tool.InputSchema.Properties
			c := props["candidates"]
			if c.MinItems != 2 || c.MaxItems != 4 || c.Items == nil || c.Items.Properties["bridge"].Type != "string" || props["blind"].Default != false || props["strict_sandbox"].Default != false || props["require_diverse_families"].Default != false {
				t.Fatal(props)
			}
		case "list_worker_runtimes":
			props := tool.InputSchema.Properties
			if props["driver"].Type != "string" || props["include_unavailable"].Default != false || len(tool.InputSchema.Required) != 0 {
				t.Fatalf("invalid runtime discovery schema: %+v", tool.InputSchema)
			}
		case "land_worker_thread", "run_worker_check":
			if !slices.Equal(tool.InputSchema.Required, []string{"thread_id", "expected_head"}) {
				t.Fatalf("missing review pin for %s: %+v", tool.Name, tool.InputSchema)
			}
		case "get_worker_diff":
			props := tool.InputSchema.Properties
			if props["stat_only"].Default != false || props["paths"].Items == nil || props["paths"].Items.Type != "string" || props["paths"].MinItems != 1 {
				t.Fatalf("invalid diff filters: %+v", tool.InputSchema)
			}
		case "spawn_worker_thread", "message_worker_thread":
			if tool.InputSchema.Properties["user_message"].Type != "string" ||
				slices.Contains(tool.InputSchema.Required, "user_message") {
				t.Fatalf("invalid optional forwarded message schema for %s: %+v", tool.Name, tool.InputSchema)
			}
			if tool.Name == "message_worker_thread" {
				if tool.InputSchema.Properties["request_id"].Type != "string" {
					t.Fatal("missing worker handoff target")
				}
				if tool.InputSchema.Properties["context"].Type != "string" {
					t.Fatalf("missing follow-up context schema: %+v", tool.InputSchema)
				}
				if adopt := tool.InputSchema.Properties["adopt"]; adopt.Type != "boolean" || adopt.Default != false {
					t.Fatalf("invalid worker adoption schema: %+v", adopt)
				}
				mode := tool.InputSchema.Properties["mode"]
				if mode.Type != "string" || !slices.Equal(mode.Enum, []string{"steer", "queue"}) ||
					mode.Default != "steer" || slices.Contains(tool.InputSchema.Required, "mode") {
					t.Fatalf("invalid optional follow-up mode: %+v", tool.InputSchema)
				}
			}
		case "resolve_worker_thread":
			if tool.InputSchema.Properties["dismiss_request_id"].Type != "string" {
				t.Fatal("missing stale handoff target")
			}
		case "update_plan":
			steps := tool.InputSchema.Properties["steps"]
			if steps.Type != "array" || steps.MaxItems != 30 || steps.Items == nil ||
				steps.Items.Properties["title"].MaxLength != 120 || !slices.Contains(tool.InputSchema.Required, "steps") {
				t.Fatalf("invalid plan schema: %+v", tool.InputSchema)
			}
		case "list_coordinators":
			if prop := tool.InputSchema.Properties["include_resolved"]; prop.Type != "boolean" || prop.Default != false || slices.Contains(tool.InputSchema.Required, "include_resolved") {
				t.Fatalf("invalid directory schema: %+v", tool.InputSchema)
			}
		case "list_worker_threads":
			props := tool.InputSchema.Properties
			if props["status"].Default != nil || len(props["status"].Enum) != 8 ||
				props["include_resolved"].Default != false || props["cursor"].Type != "string" ||
				props["limit"].Default != float64(30) || props["limit"].Maximum != 100 {
				t.Fatalf("invalid worker page schema: %+v", props)
			}
			if scope := tool.InputSchema.Properties["scope"]; scope.Default != "owned" || !slices.Equal(scope.Enum, []string{"owned", "project"}) {
				t.Fatalf("invalid worker scope schema: %+v", scope)
			}
			filter := tool.InputSchema.Properties["thread_ids"]
			if filter.Type != "array" || filter.Items == nil || filter.Items.Type != "string" ||
				tool.InputSchema.Properties["include_brief"].Default != false {
				t.Fatalf("invalid worker filter schema: %+v", tool.InputSchema)
			}
		case "project_memory_list":
			props := tool.InputSchema.Properties
			if props["include_superseded"].Default != false || props["limit"].Default != float64(50) ||
				props["limit"].Maximum != 200 || props["cursor"].Default != float64(0) {
				t.Fatalf("invalid memory page schema: %+v", props)
			}
		case "read_worker_thread":
			props := tool.InputSchema.Properties
			if props["after_seq"].Type != "integer" || props["after_message_id"].Type != "string" ||
				props["include_brief"].Default != false || props["offset"].Type != "integer" || props["offset"].Default != nil ||
				props["max_chars"].Default != nil || props["max_chars"].Maximum != 16000 ||
				props["max_tool_calls"].Default != float64(20) || props["max_tool_calls"].Maximum != 50 {
				t.Fatalf("invalid worker read schema: %+v", props)
			}
		case "report_to_coordinator":
			assertWorkerReportSchema(t, tool.InputSchema)
		case "request_approval":
			preview := tool.InputSchema.Properties["preview"]
			if preview.Type != "object" || slices.Contains(tool.InputSchema.Required, "preview") {
				t.Fatalf("invalid optional preview schema: %+v", preview)
			}
			fields := preview.Properties["fields"]
			if preview.Properties["title"].MaxLength != 120 ||
				preview.Properties["body"].MaxLength != 4000 ||
				preview.Properties["diff"].MaxLength != 6000 ||
				fields.Type != "array" || fields.MaxItems != 8 || fields.Items == nil ||
				fields.Items.Properties["label"].MaxLength != 48 ||
				fields.Items.Properties["value"].MaxLength != 240 ||
				!slices.Equal(fields.Items.Required, []string{"label", "value"}) {
				t.Fatalf("invalid preview sub-schema: %+v", preview)
			}
		}
		if tool.Name == "read_worker_thread" &&
			(tool.InputSchema.Properties["full_content"].Default != nil || tool.InputSchema.Properties["last_n"].Default != float64(10) ||
				tool.InputSchema.Properties["include_tool_calls"].Default != false) {
			t.Fatalf("read_worker_thread schema defaults were changed: %+v", tool.InputSchema)
		}
	}
	if !reflect.DeepEqual(names, want) {
		t.Fatalf("tool list = %v, want %v", names, want)
	}
}

func TestRevocationCancelsAcceptedToolCall(t *testing.T) {
	registry := NewTokenRegistry()
	token := registry.Issue("project", "thread", "coordinator")
	entered := make(chan struct{})
	server := NewHubServer(filepath.Join(shortSocketDir(t), "hub.sock"), registry,
		func(ctx context.Context, _ Identity, _ string, _ map[string]any) (any, error) {
			close(entered)
			<-ctx.Done()
			return nil, ctx.Err()
		})
	if err := server.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { server.Close() })
	conn, err := net.DialTimeout("unix", server.path, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := json.NewEncoder(conn).Encode(map[string]any{"token": token, "tool": "project_memory_list"}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("handler did not start")
	}
	registry.Revoke(token)
	var response map[string]string
	if err := json.NewDecoder(conn).Decode(&response); err != nil || response["error"] != "context canceled" {
		t.Fatalf("accepted call after revocation = %v, %v", response, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := server.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
}

func assertWorkerReportSchema(t *testing.T, schema toolSchema) {
	t.Helper()
	for name, want := range map[string][]string{
		"status": {"progress", "blocked", "done"},
		"kind":   {"clarification", "authorization", "dependency", "review"},
		"owner":  {"coordinator", "sibling"},
	} {
		if got := schema.Properties[name].Enum; !slices.Equal(got, want) {
			t.Errorf("report_to_coordinator %s enum = %v, want %v", name, got, want)
		}
		if slices.Contains(schema.Required, name) != (name == "status") {
			t.Errorf("unexpected requirement for %s in report_to_coordinator: %v", name, schema.Required)
		}
	}
}

func TestToolCatalogRoles(t *testing.T) {
	for _, tool := range (bridgeEnv{role: "worker"}).toolsForRole() {
		if tool.Name == "report_to_coordinator" {
			assertWorkerReportSchema(t, tool.InputSchema)
		}
	}
	seen := map[string]bool{}
	for _, tool := range ToolCatalog() {
		key := tool.Role + "/" + tool.Name
		if seen[key] || tool.Description == "" {
			t.Fatal(key)
		}
		seen[key] = true
	}
	for _, key := range []string{
		"coordinator/compare_workers", "coordinator/get_comparison", "coordinator/resolve_comparison", "coordinator/list_worker_runtimes", "coordinator/spawn_worker_thread", "worker/report_to_coordinator",
		"coordinator/project_memory_list", "worker/project_memory_list",
		"coordinator/channel_no_reply", "coordinator/channel_send",
		"coordinator/read_board", "worker/read_board",
		"coordinator/update_board", "worker/update_board",
	} {
		if !seen[key] {
			t.Fatal(key)
		}
	}
	if seen["worker/compare_workers"] || seen["worker/get_comparison"] || seen["worker/resolve_comparison"] || seen["worker/list_worker_runtimes"] || seen["worker/spawn_worker_thread"] || seen["worker/channel_no_reply"] || seen["worker/channel_send"] {
		t.Fatal("role crossover")
	}
}

func TestBridgeBoundCapability(t *testing.T) {
	r := NewTokenRegistry()
	r.Restore("remote", Identity{BridgeID: "bridge-a", Role: "worker"})
	h := NewHubServer("", r, func(context.Context, Identity, string, map[string]any) (any, error) { return true, nil })
	line := []byte(`{"token":"remote","tool":"update_plan"}`)
	for _, id := range []string{"", "bridge-b", "bridge-a"} {
		if got := h.DispatchForBridge(t.Context(), id, line); (got == true) != (id == "bridge-a") {
			t.Fatalf("%q: %v", id, got)
		}
	}
	_, ctx, cancel, ok := r.bind(t.Context(), "remote", "bridge-a")
	if !ok {
		t.Fatal("bind")
	}
	defer cancel()
	r.RevokeBridge("bridge-a")
	if ctx.Err() == nil {
		t.Fatal("call not canceled")
	}
}

func TestReadOnlyWorkerToolCatalog(t *testing.T) {
	t.Setenv("TERRACE_ACCESS_MODE", "read_only")
	t.Setenv("TERRACE_THREAD_ROLE", "worker")
	var out bytes.Buffer
	if err := RunStdioBridge(strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`+"\n"), &out); err != nil {
		t.Fatal(err)
	}
	var reply struct {
		Result struct{ Tools []toolDefinition }
	}
	if err := json.Unmarshal(out.Bytes(), &reply); err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tool := range reply.Result.Tools {
		names = append(names, tool.Name)
		if tool.Name == "report_to_coordinator" && slices.Contains(tool.InputSchema.Properties["kind"].Enum, "authorization") {
			t.Fatal("authorization advertised")
		}
	}
	slices.Sort(names)
	if !slices.Equal(names, []string{"list_sibling_threads", "project_library_read", "project_library_search", "project_memory_list", "project_memory_search", "read_board", "report_to_coordinator", "update_plan"}) {
		t.Fatal(names)
	}
}

func TestChatCapabilitiesRejected(t *testing.T) {
	var tokens TokenRegistry
	if tokens.Issue("p", "t", "chat") != "" || tokens.Issue("prj_system_chat", "t", "worker") != "" {
		t.Fatal("issued chat token")
	}
	tokens.Restore("forged", Identity{Role: "chat"})
	if _, ok := tokens.Lookup("forged"); ok {
		t.Fatal("chat token restored")
	}
	if len((bridgeEnv{role: "chat"}).toolsForRole()) != 0 {
		t.Fatal("chat catalog")
	}
	tokens.tokens = make(map[string]capability)
	tokens.tokens["legacy"] = capability{identity: Identity{Role: "chat"}, ctx: context.Background()}
	h := NewHubServer("", &tokens, func(context.Context, Identity, string, map[string]any) (any, error) {
		t.Fatal("chat reached hub")
		return nil, nil
	})
	h.dispatch(t.Context(), []byte(`{"token":"legacy","tool":"read_board","args":{}}`))
}

func TestDisabledDriverSchemasConcurrent(t *testing.T) {
	var tokens TokenRegistry
	path := filepath.Join(shortSocketDir(t), "hub.sock")
	h := NewHubServer(path, &tokens, func(context.Context, Identity, string, map[string]any) (any, error) {
		t.Error("driver discovery dispatched a tool")
		return nil, nil
	})
	h.AvailableDrivers = func(project string) []string {
		if project == "remote" {
			return []string{"codex", "pi"}
		}
		return []string{"codex"}
	}
	h.LocalAvailableDrivers = func() []string { return []string{"codex"} }
	if err := h.Start(); err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	check := func(env bridgeEnv, workers, local []string) {
		count := 0
		verify := func(prop toolProperty, want []string) {
			count++
			if !slices.Equal(prop.Enum, want) || len(want) == 0 && prop.Description == "" {
				t.Errorf("got %+v, want %v", prop, want)
			}
		}
		for _, tool := range env.toolsForRole() {
			props := tool.InputSchema.Properties
			switch tool.Name {
			case "spawn_worker_thread":
				verify(props["driver"], workers)
			case "compare_workers":
				verify(props["candidates"].Items.Properties["driver"], workers)
			case "create_project_task":
				for _, role := range []string{"writer", "reviewer"} {
					verify(props[role].Properties["driver"], local)
				}
			}
		}
		if count != 4 {
			t.Errorf("missing schemas: %d", count)
		}
	}
	var wg sync.WaitGroup
	for _, project := range []string{"remote", "local"} {
		env := bridgeEnv{role: "coordinator", socketPath: path, token: tokens.Issue(project, "thread", "coordinator")}
		for range 8 {
			wg.Go(func() { check(env, h.AvailableDrivers(project), h.LocalAvailableDrivers()) })
		}
	}
	wg.Wait()
	check(bridgeEnv{role: "coordinator", socketPath: path, token: "revoked"}, nil, nil)
	if len(taskRuntime.Properties["driver"].Enum) != 0 {
		t.Fatal("changed global task template")
	}
	for _, tool := range coordinatorTools {
		if tool.Name == "compare_workers" && len(tool.InputSchema.Properties["candidates"].Items.Properties["driver"].Enum) != 0 {
			t.Fatal("changed global comparison template")
		}
	}
}
