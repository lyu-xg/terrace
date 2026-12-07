package execrun

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/lyu-xg/terrace/internal/config"
	"github.com/lyu-xg/terrace/internal/model"
	"github.com/lyu-xg/terrace/internal/orchestrator"
)

func TestExecPeerRoundTrip(t *testing.T) {
	for _, server := range []bool{false, true} {
		for _, persona := range []bool{false, true} {
			t.Run(fmt.Sprintf("server=%t/persona=%t", server, persona), func(t *testing.T) {
				drv := &mockDriver{name: "codex", run: func(ctx context.Context, req model.TurnRequest, emit func(model.DriverEvent)) error {
					reply := "Ready."
					switch {
					case req.Prompt == "Ask about the release":
						projects := callRealMCP(t, req.HubSock, req.MCPToken, "list_peer_projects", nil)["projects"].([]any)
						target := projects[0].(map[string]any)
						dir := callRealMCP(t, req.HubSock, req.MCPToken, "list_coordinators", map[string]any{"project": target["id"]})
						entries := dir["coordinators"].([]any)
						if len(entries) != 1 || entries[0].(map[string]any)["handle"] != "coordinator" {
							return fmt.Errorf("wrong directory: %v", dir)
						}
						callRealMCP(t, req.HubSock, req.MCPToken, "message_project_coordinator", map[string]any{"project_id": target["id"], "message": "When do we ship?"})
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
			callRealMCP(t, req.HubSock, req.MCPToken, "message_project_coordinator", map[string]any{"project_id": projects[0].(map[string]any)["id"], "message": "When do we ship?"})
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
