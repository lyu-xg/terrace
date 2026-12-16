package driver

import (
	"path/filepath"
	"slices"
	"testing"

	"github.com/lyu-xg/terrace/internal/model"
)

func TestExplainPermissions(t *testing.T) {
	req := fixtureRequest(t)
	req.ThreadID, req.Role, req.UnrestrictedMode = model.ExplainWorkerPrefix+"fixture", "worker", true
	if codexSandboxMode(req) != "read-only" || codexSandboxPolicy(req)["type"] != "readOnly" {
		t.Fatal("Explain turn has a writable Codex sandbox")
	}
	if args := claudePermissions(req); !slices.Contains(args, "Read,Grep,Glob") || slices.Contains(args, "--dangerously-skip-permissions") {
		t.Fatal(args)
	}
	bridge, err := bridgeConfig(req)
	if err != nil || bridge.Env["TERRACE_EXPLAIN_WORKER"] != "true" {
		t.Fatalf("Explain tool catalog: %v", err)
	}
	writeFixture(t, filepath.Join(req.Workdir, "events.jsonl"), `{"event":"result","result":{"status":"SUCCESS","response":"Answer"}}`, 0600)
	runTurn(t, mockCLI(t, req, "agy", recordingCLI), req)
	args := recordedArgs(t, req)
	requireArg(t, args, "--mode", "plan")
	if slices.Contains(args, "--dangerously-skip-permissions") {
		t.Fatal("Explain turn bypassed agy permissions")
	}
}
