package driver

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/lyu-xg/terrace/internal/model"
)

func TestSVPBriefDriverPermissions(t *testing.T) {
	for _, unrestricted := range []bool{true, false} {
		req := model.TurnRequest{SVP: true, ScheduledBrief: true, UnrestrictedMode: unrestricted}
		if got := claudePermissions(req); !slices.Equal(got, []string{"--strict-mcp-config", "--tools", "", "--permission-mode", "plan", "--allowedTools", "mcp__project_hub__svp_overview", "mcp__project_hub__svp_detail"}) {
			t.Fatalf("Claude: %q", got)
		}
		if codexSandboxMode(req) != "read-only" || !reflect.DeepEqual(codexSandboxPolicy(req), object{"type": "readOnly", "networkAccess": false}) {
			t.Fatal("Codex sandbox")
		}
		dir := t.TempDir()
		args, err := (&piDriver{}).piArgs(req, dir, dir)
		if err != nil {
			t.Fatal(err)
		}
		if len(args) < 6 || !slices.Equal(args[6:], []string{"--no-approve", "--no-extensions", "--extension", "builtin:mcp", "--tools", "read,grep,find,ls,mcp__project_hub__svp_overview,mcp__project_hub__svp_detail"}) {
			t.Fatalf("pi: %q", args)
		}
		if err := (agyDriver{}).RunTurn(context.Background(), req, nil); err == nil || !strings.Contains(err.Error(), "no read-only mode") {
			t.Fatalf("agy: %v", err)
		}
	}
}
