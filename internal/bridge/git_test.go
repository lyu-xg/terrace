package bridge

import (
	"bufio"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/lyu-xg/terrace/internal/model"
)

type readOnlyGitHooks struct {
	Hooks
	job *Job
}

func (h readOnlyGitHooks) BridgeJob(*Session, string) *Job { return h.job }

func TestReadOnlyBridgeGit(t *testing.T) {
	dir := t.TempDir()
	if _, err := git(t.Context(), dir, "init", "-q", "-b", "main"); err != nil {
		t.Fatal(err)
	}
	if _, err := git(t.Context(), dir, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "--allow-empty", "-qm", "base"); err != nil {
		t.Fatal(err)
	}
	worker := model.Thread{ID: "thr_test", WorkspaceMode: "worktree", Workdir: dir, BranchName: "main", AccessMode: model.AccessReadOnly}
	job, err := Prepare(t.Context(), "runner", "turn", worker, nil)
	if err != nil {
		t.Fatal(err)
	}
	shared := worker
	shared.WorkspaceMode, shared.BranchName, shared.PinRuntime, shared.BaseSHA = "shared", "", true, job.Base
	pinned, err := Prepare(t.Context(), "runner", "turn", shared, nil)
	if err != nil || pinned.Mode != "git" || pinned.Base != job.Base {
		t.Fatalf("shared base: %v", err)
	}
	shared.BaseSHA = strings.Repeat("0", 40)
	if _, err := Prepare(t.Context(), "runner", "turn", shared, nil); err == nil {
		t.Fatal("accepted a different shared base")
	}
	shared.BaseSHA, shared.AccessMode = job.Base, model.AccessWrite
	if local, err := Prepare(t.Context(), "runner", "turn", shared, nil); err != nil || local.Mode != "local" || local.Finish(nil) != "synced" {
		t.Fatal("writable shared worker must stay local")
	}
	for name, j := range map[string]*Job{"comparison": pinned, "prepared": job, "restored": Restore(t.Context(), worker, job.Workspace, nil, nil)} {
		t.Run(name, func(t *testing.T) {
			session := &Session{Mode: "runner", ready: true, ctx: t.Context(), pong: time.Now(), token: "test"}
			s := &Server{hooks: readOnlyGitHooks{job: j}, sessions: map[string]*Session{"runner": session}}
			request := func(method, path, body string, status int) string {
				t.Helper()
				r := httptest.NewRequest(method, "/bridge/v1/turns/turn/git/"+path, strings.NewReader(body))
				r.Header.Set("X-Terrace-Bridge-ID", "runner")
				r.Header.Set("Authorization", "Bearer test")
				w := httptest.NewRecorder()
				s.bulk(w, r)
				if w.Code != status {
					t.Fatalf("%s %s: got %d, want %d", method, path, w.Code, status)
				}
				return w.Body.String()
			}
			refs := request("GET", "info/refs?service=git-upload-pack", "", http.StatusOK)
			if !strings.Contains(refs, j.Base+" refs/heads/main") {
				t.Fatal("upload-pack did not advertise the assigned commit")
			}
			want := "want " + j.Base + "\n"
			pack := request("POST", "git-upload-pack", fmt.Sprintf("%04x%s00000009done\n", len(want)+4, want), http.StatusOK)
			if !strings.Contains(pack, "PACK") {
				t.Fatal("upload-pack did not serve the requested objects")
			}
			request("GET", "info/refs?service=git-receive-pack", "", http.StatusForbidden)
			create := strings.Repeat("0", 40) + " " + j.Base + " " + j.Ref + "\x00report-status\n"
			request("POST", "git-receive-pack", fmt.Sprintf("%04x%s0000", len(create)+4, create), http.StatusForbidden)
		})
	}
}

func TestBridgeBindAndPushBoundaries(t *testing.T) {
	for addr, want := range map[string]bool{"127.0.0.1:9443": true, "[::1]:9443": true, "100.99.0.1:9443": true, "[fd7a:115c:a1e0::1]:443": true, "0.0.0.0:80": false, "192.0.2.1:90": false, "localhost:80": false} {
		if validAddress(addr) != want {
			t.Fatal(addr)
		}
	}
	ref := "refs/terrace/runners/brg_1/thr_2/msg_3"
	zero, sha := strings.Repeat("0", 40), strings.Repeat("a", 40)
	for _, tc := range []struct {
		old, new, ref, flush string
		valid                bool
	}{
		{zero, sha, ref, "0000", true}, {zero, sha, ref, "0040", false}, {zero, sha, "refs/heads/main", "0000", false}, {zero, sha, ref + "/other", "0000", false}, {sha, sha, ref, "0000", false}, {zero, zero, ref, "0000", false},
	} {
		line := tc.old + " " + tc.new + " " + tc.ref + "\x00report-status"
		body := fmt.Sprintf("%04x%s%s", len(line)+4, line, tc.flush)
		if (checkPush(bufio.NewReader(strings.NewReader(body)), ref) == nil) != tc.valid {
			t.Fatalf("unexpected accept for %+v", tc)
		}
	}
}
