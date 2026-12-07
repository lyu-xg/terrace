package execrun

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/lyu-xg/terrace/internal/config"
	"github.com/lyu-xg/terrace/internal/db"
	"github.com/lyu-xg/terrace/internal/model"
	"github.com/lyu-xg/terrace/internal/orchestrator"
	"path/filepath"
)

func TestExecPeerRoundTrip(t *testing.T) {
	for _, server := range []bool{false, true} {
		for _, persona := range []bool{false, true} {
			t.Run(fmt.Sprintf("server=%t/persona=%t", server, persona), func(t *testing.T) {
				drv := &mockDriver{name: "codex", run: func(ctx context.Context, req model.TurnRequest, emit func(model.DriverEvent)) error {
					reply := "Ready."
					switch {
					case req.Prompt == "Prepare release":
						callRealMCP(t, req.HubSock, req.MCPToken, "set_my_charter", map[string]any{"text": "Coordinate release timing and sign-off."})
						callRealMCP(t, req.HubSock, req.MCPToken, "update_project_description", map[string]any{"text": ""})
						// The activity timestamp needs a measured turn duration (millisecond precision).
						time.Sleep(2 * time.Millisecond)
						reply = "The release checklist is ready."
					case req.Prompt == "Ask about the release":
						projects := callRealMCP(t, req.HubSock, req.MCPToken, "list_peer_projects", nil)["projects"].([]any)
						target := projects[0].(map[string]any)
						dir := callRealMCP(t, req.HubSock, req.MCPToken, "list_coordinators", map[string]any{"project": target["id"]})
						entries := dir["coordinators"].([]any)
						if len(entries) != 1 {
							return fmt.Errorf("missing release Coordinator: %v", dir)
						}
						entry := entries[0].(map[string]any)
						if entry["handle"] != "coordinator" || entry["charter"] != "Coordinate release timing and sign-off." ||
							entry["current"] != "The release checklist is ready." || entry["last_active_at"] == nil ||
							target["description"] != entry["charter"] {
							return fmt.Errorf("wrong directory: %v", dir)
						}
						sample, err := json.Marshal(dir)
						if err != nil {
							return err
						}
						t.Logf("list_coordinators = %s", sample)
						callRealMCP(t, req.HubSock, req.MCPToken, "message_coordinator", map[string]any{"to": target["id"], "message": "When do we ship?"})
						reply = "Checking."
					case strings.Contains(req.TurnContext, "message from another project]"):
						if strings.Contains(req.SystemContext, "source-only instructions") {
							return fmt.Errorf("source prompt reached peer")
						}
						time.Sleep(250 * time.Millisecond) // exceed the settle window
						reply = "Friday."
					case strings.Contains(req.TurnContext, "reply from another project]"):
						if !strings.Contains(req.Prompt, "Friday.") {
							return fmt.Errorf("missing answer")
						}
						if persona && !strings.Contains(req.SystemContext, "exchange itself out of the user-facing synthesis") {
							return fmt.Errorf("missing persona output rule")
						}
						reply = "We ship Friday."
					}
					emit(model.DriverEvent{Type: "done", Data: map[string]any{"response": reply}})
					return nil
				}}
				dir, err := os.MkdirTemp("/tmp", "peer-exec-")
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { os.RemoveAll(dir) })
				opts := baseTestOptions(t, drv)
				opts.DataDir = dir
				opts.Persona = persona
				opts.Driver = "codex"
				if server {
					srv := startRemoteTestServer(t, drv, func(_ *config.Config, o *orchestrator.Orchestrator) {
						if o != nil {
							o.SetHeadlessPersona(persona, "")
						}
					}, false)
					opts.DataDir = ""
					opts.Persona = false
					opts.Server = "unix://" + srv.sockPath
				}
				var stdout, stderr bytes.Buffer
				opts.Stdout = &stdout
				opts.Stderr = &stderr
				opts.OutputFormat = OutputText
				opts.WaitWorkers = persona
				opts.ProjectKey = "Release"
				opts.Prompt = "Prepare release"
				if _, err := Run(context.Background(), opts); err != nil {
					t.Fatal(err)
				}
				opts.Cwd = t.TempDir()
				opts.ProjectKey = "Planning"
				opts.Prompt = "Ask about the release"
				if !server {
					opts.SystemPrompt = "source-only instructions"
				}
				stdout.Reset()
				result, err := Run(context.Background(), opts)
				if err != nil || result.Reply != "We ship Friday." || strings.TrimSpace(stdout.String()) != "We ship Friday." {
					t.Fatalf("result=%+v stdout=%q stderr=%q err=%v", result, stdout.String(), stderr.String(), err)
				}
			})
		}
	}
}

func TestConcurrentExecPeerAnswerOwnership(t *testing.T) {
	received, release := make(chan struct{}), make(chan struct{})
	drv := &mockDriver{name: "codex", run: func(ctx context.Context, req model.TurnRequest, emit func(model.DriverEvent)) error {
		reply := "Ready."
		switch {
		case req.Prompt == "Ask Release":
			projects := callRealMCP(t, req.HubSock, req.MCPToken, "list_peer_projects", nil)["projects"].([]any)
			callRealMCP(t, req.HubSock, req.MCPToken, "message_coordinator", map[string]any{"to": projects[0].(map[string]any)["id"], "message": "When do we ship?"})
			reply = "Checking."
		case strings.Contains(req.TurnContext, "message from another project]"):
			close(received)
			select {
			case <-release:
			case <-ctx.Done():
				return ctx.Err()
			}
			reply = "Friday."
		case strings.Contains(req.TurnContext, "reply from another project]"):
			reply = "We ship Friday."
		case req.Prompt == "Read my own note":
			reply = "Your note is blue."
		}
		emit(model.DriverEvent{Type: "done", Data: map[string]any{"response": reply}})
		return nil
	}}
	srv := startRemoteTestServer(t, drv, nil, false)
	call := func(project, prompt string) (string, error) {
		opts := Options{Server: "unix://" + srv.sockPath, ProjectKey: project, Prompt: prompt, Driver: "codex", WaitWorkers: false,
			Timeout: 8 * time.Second, Stdout: &bytes.Buffer{}, Stderr: &bytes.Buffer{}}
		r, err := Run(t.Context(), opts)
		if err != nil {
			return "", err
		}
		return r.Reply, nil
	}
	if _, err := call("Release", "Prepare"); err != nil {
		t.Fatal(err)
	}
	first := make(chan string, 1)
	go func() {
		reply, err := call("Planning", "Ask Release")
		if err != nil {
			reply = err.Error()
		}
		first <- reply
	}()
	select {
	case <-received:
	case <-time.After(5 * time.Second):
		t.Fatal("peer did not start")
	}
	reply, err := call("Planning", "Read my own note")
	close(release)
	if err != nil || reply != "Your note is blue." {
		t.Fatalf("second call: %q %v", reply, err)
	}
	if answer := <-first; answer != "We ship Friday." {
		t.Fatalf("wrong synthesis: %q", answer)
	}
}

func TestStandaloneNotifyReturnsWithDurableDelivery(t *testing.T) {
	var recipient string
	drv := &mockDriver{name: "codex", run: func(ctx context.Context, req model.TurnRequest, emit func(model.DriverEvent)) error {
		if req.Prompt == "Notify release" {
			result := callRealMCP(t, req.HubSock, req.MCPToken, "message_coordinator", map[string]any{"to": "Release", "message": "FYI", "expect_reply": false})
			if result["status"] != "queued" {
				return fmt.Errorf("receipt: %v", result)
			}
			recipient = result["recipient_thread_id"].(string)
		}
		if strings.Contains(req.TurnContext, "no reply requested") {
			return fmt.Errorf("one-shot CLI claimed a background notification")
		}
		emit(model.DriverEvent{Type: "done", Data: map[string]any{"response": "Done"}})
		return nil
	}}
	dir, err := os.MkdirTemp("/tmp", "notify-exec-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	opts := baseTestOptions(t, drv)
	opts.Driver = "codex"
	opts.DataDir = dir
	opts.WaitWorkers = false
	opts.Stdout = io.Discard
	opts.Stderr = io.Discard
	for _, task := range [][2]string{{"Release", "Prepare release"}, {"Planning", "Notify release"}} {
		opts.ProjectKey, opts.Prompt = task[0], task[1]
		if _, err := Run(context.Background(), opts); err != nil {
			t.Fatal(err)
		}
	}
	store, err := db.Open(filepath.Join(dir, "projects.db"), "")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	rows, err := store.PeerDeliveries(recipient)
	if err != nil || len(rows) != 1 || !rows[0].Notify || rows[0].Started {
		t.Fatal(rows, err)
	}
}
