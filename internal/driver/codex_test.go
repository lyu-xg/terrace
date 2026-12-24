package driver

import (
	"strings"
	"testing"

	"github.com/lyu-xg/terrace/internal/model"
)

func TestCodexResumePreservesLongDeveloperInstructions(t *testing.T) {
	standing := strings.Repeat("项目规则\n", 1800) + "\n" + model.ProjectContextHeading + "\n- Working directory: /workspace\n"
	req := model.TurnRequest{SystemContext: standing}
	first := codexDeveloperInstructions(req)
	req.RemoteSessionID = "resumed"
	if first != standing || codexDeveloperInstructions(req) != first {
		t.Fatal("resume changed the standing instructions or workspace")
	}

	// Pre-split requests can still have a volatile suffix. Bound only that
	// suffix, including when the standing instructions alone exceed the limit.
	legacy := standing + "\n\n" + model.ProjectSnapshotHeading + "\n- Complete row"
	req.SystemContext = legacy + "\n- " + strings.Repeat("文", resumeContextLimit)
	if codexDeveloperInstructions(req) != legacy {
		t.Fatal("legacy snapshot was not bounded at the last complete row")
	}
}
