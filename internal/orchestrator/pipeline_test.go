package orchestrator

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lyu-xg/terrace/internal/config"
	"github.com/lyu-xg/terrace/internal/mcp"
	"github.com/lyu-xg/terrace/internal/model"
	"github.com/lyu-xg/terrace/internal/worktree"
)

func TestPipelineNext(t *testing.T) {
	for _, tc := range []struct{ stage, result, next string }{
		{"implement", "passed", "check_cmd"}, {"fix", "passed", "check_cmd"}, {"check_cmd", "passed", "independent_review"},
		{"check_cmd", "failed", "fix"}, {"independent_review", "changes_requested", "fix"}, {"independent_review", "pass", "conflict_radar"}, {"conflict_radar", "disjoint", "ready_to_land"},
	} {
		d := Next(Task{State: "running", Stage: tc.stage, MaxFixRounds: 2}, Evidence{Outcome: tc.result})
		if d.Stage != tc.next {
			t.Fatal(tc, d)
		}
	}
	if Next(Task{State: "running", Stage: "check_cmd"}, Evidence{Outcome: "failed"}).Reason != fixExhausted {
		t.Fatal("unbounded loop")
	}
	if Next(Task{State: "waiting", Pending: []string{"unfinished"}}, Evidence{}).Reserve {
		t.Fatal("dependency bypass")
	}
	if Next(Task{State: "cancelled"}, Evidence{Outcome: "passed"}).State != "cancelled" {
		t.Fatal("late completion")
	}
}
func TestPipelineVerdict(t *testing.T) {
	head := strings.Repeat("a", 40)
	raw := `{"version":1,"head_sha":"` + head + `","verdict":"pass","findings":[]}`
	if _, err := parseVerdict(raw, head); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{raw + "{}", strings.Replace(raw, "pass", "done", 1), strings.Replace(raw, head, "stale", 1), strings.Replace(raw, "[]", "null", 1), strings.Replace(raw, "[]", `[{"severity":"blocking","path":"x","line":1,"summary":"bad"}]`, 1), strings.Replace(raw, "pass", "changes_requested", 1), strings.Replace(raw, "{", `{"unknown":0,`, 1), strings.Replace(raw, "{", `{"version":1,`, 1)} {
		if _, err := parseVerdict(bad, head); err == nil {
			t.Fatal(bad)
		}
	}
	a := ComparisonRuntime{Driver: "codex", Model: "gpt-5"}
	b := ComparisonRuntime{Driver: "agy", Model: "gemini-3-pro"}
	if reviewAllowed(a, b, false) || !reviewAllowed(a, b, true) || reviewAllowed(a, a, true) {
		t.Fatal("review policy")
	}
	for _, m := range []string{"auto", "default", "codex", "openai/claude-4", "gpt-5-gemini-3"} {
		if _, known := strictFamily(m); known {
			t.Fatal(m)
		}
	}
}
func TestPipelineYAML(t *testing.T) {
	raw := "version: 1\nname: test\nstages: [implement, check_cmd, independent_review, conflict_radar, ready_to_land]\n"
	if w, err := compileWorkflow(raw); err != nil || w.MaxFixRounds != 2 {
		t.Fatal(err, w)
	}
	for _, bad := range []string{raw + "run: sh", raw + "version: 1", raw + "include: /etc", raw + "max_fix_rounds: 6", raw + "---\n{}", strings.Replace(raw, "test", "../test", 1), strings.Replace(raw, "test", "\u007b\u007btest\u007d\u007d", 1), strings.Replace(raw, "implement, check_cmd", "&a implement, *a", 1), strings.Replace(raw, "independent_review", "sh", 1)} {
		if _, err := compileWorkflow(bad); err == nil {
			t.Fatal(bad)
		}
	}
}
func TestPipelineMCPRestrictions(t *testing.T) {
	o, store, _, _ := handoffFixture(t)
	parent, _ := coordinatorPair(t, store)
	id := mcp.Identity{Role: "coordinator", ProjectID: testProject, ThreadID: parent.ID}
	for _, tool := range []string{"create_project_task", "start_project_task", "list_project_tasks", "get_project_task", "resume_project_task", "cancel_project_task"} {
		for _, kind := range []string{"worker", "scheduled", "external", "restricted"} {
			actor := id
			input := turnInput{}
			switch kind {
			case "worker":
				actor.Role = "worker"
				actor.ThreadID = testWorker
			case "scheduled":
				input.hiddenContext = dailyBrief
			case "external":
				input.cause = &model.RoutingCause{ExternalOrigin: "remote", ExternalTrusted: true}
			case "restricted":
				input.cause = &model.RoutingCause{ApprovalFloor: model.ApprovalFloorChannelNonOwner}
			}
			o.mu.Lock()
			o.stateLocked(actor.ThreadID).active = &activeTurn{input: input}
			o.mu.Unlock()
			_, err := o.DispatchMCPTool(t.Context(), actor, tool, nil)
			o.mu.Lock()
			delete(o.threads, actor.ThreadID)
			o.mu.Unlock()
			if err == nil {
				t.Fatal(kind, tool)
			}
		}
	}
	if _, err := o.DispatchMCPTool(t.Context(), id, "list_project_tasks", nil); err != nil {
		t.Fatal(err)
	}
}

func TestPipelineUnattended(t *testing.T) {
	for _, mode := range []string{"strict", "dirty", "moved", "cooperative"} {
		t.Run(mode, func(t *testing.T) {
			o, store, driver, path := handoffFixture(t)
			repo := filepath.Dir(path)
			f := bridgeFixture{t: t, ctx: t.Context()}
			f.git(repo, "init", "-q", "-b", "main")
			f.git(repo, "config", "user.name", "Test")
			f.git(repo, "config", "user.email", "test@example.test")
			if err := os.WriteFile(filepath.Join(repo, ".gitignore"), []byte("projects.db*\nmemory/\n"), 0600); err != nil {
				t.Fatal(err)
			}
			f.git(repo, "add", ".gitignore")
			f.git(repo, "commit", "--allow-empty", "-qm", "base")
			m := &worktree.Manager{}
			o.worktrees = m
			o.branchWorktrees = m
			o.dirs.WorktreesDir = t.TempDir()
			yes := true
			cmd := "test -f fixed || { echo missing; exit 1; }"
			patch := model.ProjectPatch{CheckCmd: &cmd, AllowPipelineChecks: &yes, AllowCooperativeReadonlyReview: &yes}
			if mode == "cooperative" {
				owner, err := store.GetCoordinatorThread(testProject)
				if err != nil {
					t.Fatal(err)
				}
				b := bindTestChannel(t, o, owner, "queue")
				p := &model.ExecutionPolicy{EnvMode: "allowlist", EnvSet: map[string]string{"MODE": "isolated"}, Unrestricted: new(false)}
				if err := o.ConfigureChannel(testProject, b.ID, nil, nil, nil, false, p); err != nil {
					t.Fatal(err)
				}
				t.Setenv("FAKE_SECRET_TOKEN", "private")
				probe := `test -z "${FAKE_SECRET_TOKEN+x}" && test "$MODE" = isolated && test "$TERRACE_WORKTREE_DIR" = "$PWD" || exit 1`
				patch.WorktreeSetupCmd = &probe
				cmd = probe + "; " + cmd
			}
			_, err := store.UpdateProject(testProject, patch)
			if err != nil {
				t.Fatal(err)
			}
			if err = o.StartHubServer(); err != nil {
				t.Fatal(err)
			}
			events, unsubscribe := o.bus.Subscribe()
			defer unsubscribe()
			req := TaskRequest{Title: "Pipeline", Brief: "Add a file", Writer: ComparisonRuntime{Driver: "codex", Model: "gpt-5"}, Reviewer: ComparisonRuntime{Driver: "agy", Model: "gemini-3-pro"}}
			if mode == "strict" {
				req.Reviewer = ComparisonRuntime{Driver: "claude", Model: "claude-sonnet-4"}
			}
			task, err := o.CreateProjectTask(t.Context(), testProject, "", req)
			if err != nil {
				t.Fatal(err)
			}
			id := task.ID
			task, err = o.MutateProjectTask(t.Context(), testProject, id, "start", task.Revision)
			if err != nil {
				t.Fatal(err)
			}
			deadline := time.After(45 * time.Second)
			calls := 0
			writer := ""
			overlap := ""
			stale := false
			for {
				select {
				case <-deadline:
					current, _ := store.GetProjectTask(testProject, id)
					t.Fatalf("timeout, calls=%d state=%s stage=%s attempts=%+v", calls, current.State, current.Stage, current.Attempts)
				case run := <-driver.runs:
					calls++
					r := run.request
					if mode == "cooperative" && (!r.ExecPolicy.RestrictsExecution() || r.ExecPolicy.EnvMode != "allowlist" || r.ExecPolicy.EnvSet["MODE"] != "isolated") {
						t.Fatal("stage did not inherit owner policy")
					}
					if r.Role != "worker" {
						t.Fatal("Coordinator inference")
					}
					if calls <= 2 {
						if r.ReadOnly || calls == 2 && writer != r.ThreadID {
							t.Fatal("wrong writer")
						}
						writer = r.ThreadID
						file := "first"
						if calls == 2 {
							file = "fixed"
							if !strings.Contains(r.Prompt, "missing") {
								t.Fatal("no check evidence")
							}
						}
						if err := os.WriteFile(filepath.Join(r.Workdir, file), []byte("done"), 0600); err != nil {
							t.Fatal(err)
						}
						f.git(r.Workdir, "add", file)
						f.git(r.Workdir, "commit", "-qm", file)
						run.finish <- "Implemented"
					} else {
						if calls != 3 || !r.ReadOnly || r.RemoteSessionID != "" || r.ThreadID == writer {
							t.Fatal("review placement")
						}
						head := worktree.CurrentCommit(r.Workdir)
						if mode == "dirty" {
							if err := os.WriteFile(filepath.Join(r.Workdir, "junk"), []byte("dirty"), 0600); err != nil {
								t.Fatal(err)
							}
						}
						if mode == "moved" {
							f.git(r.Workdir, "commit", "--allow-empty", "-qm", "moved")
						}
						if mode == "strict" {
							peer, err := o.SpawnWorker(t.Context(), testProject, "Peer", "inspect", "worktree", "codex", nil, "", false, WorkerPlacement{})
							if err != nil {
								t.Fatal(err)
							}
							overlap = filepath.Join(peer.Workdir, "first")
							if err = os.WriteFile(overlap, []byte("collision"), 0600); err != nil {
								t.Fatal(err)
							}
						}
						run.finish <- string(receipt(reviewVerdict{Version: 1, HeadSHA: head, Verdict: "pass", Findings: []finding{}}))
					}
				case e := <-events:
					if e.Type != "task.updated" {
						continue
					}
					current, err := store.GetProjectTask(testProject, id)
					if err != nil {
						t.Fatal(err)
					}
					if current.State == "blocked" {
						if (mode == "dirty" || mode == "moved") && current.BlockedReason == "review checkout changed" {
							return
						}
						if current.BlockedReason == "overlap" && overlap != "" {
							if err = os.Remove(overlap); err != nil {
								t.Fatal(err)
							}
							overlap = ""
							if _, err = o.MutateProjectTask(t.Context(), testProject, id, "resume", current.Revision); err != nil {
								t.Fatal(err)
							}
							continue
						}
						data, _ := json.Marshal(current.Attempts)
						t.Fatalf("%s: %s: %s", current.Stage, current.BlockedReason, data)
					}
					if current.State == "ready_to_land" {
						if calls != 3 || current.FixRound != 1 || current.HeadSHA == current.BaseSHA {
							t.Fatal("handoff counts")
						}
						assertNoRun(t, driver)
						if mode == "strict" {
							options := LandOptions{ExpectedHead: current.HeadSHA, ExpectedBase: current.BaseSHA, Mode: "ff"}
							if !stale {
								peer, err := o.SpawnWorker(t.Context(), testProject, "Later peer", "inspect", "worktree", "codex", nil, "", false, WorkerPlacement{})
								if err != nil {
									t.Fatal(err)
								}
								if err := os.WriteFile(filepath.Join(peer.Workdir, "other"), []byte("other"), 0600); err != nil {
									t.Fatal(err)
								}
								if _, err = o.LandThread(t.Context(), writer, "tester", options); err != model.ErrTaskConflict {
									t.Fatalf("stale radar accepted: %v", err)
								}
								blocked, err := store.GetProjectTask(testProject, id)
								if err != nil || blocked.State != "blocked" || worktree.CurrentCommit(repo) != current.BaseSHA {
									t.Fatal("stale landing changed base")
								}
								if _, err = o.MutateProjectTask(t.Context(), testProject, id, "resume", blocked.Revision); err != nil {
									t.Fatal(err)
								}
								stale = true
								continue
							}
							_, err := o.LandThread(t.Context(), writer, "tester", options)
							if err != nil {
								t.Fatal(err)
							}
							landed, _ := store.GetProjectTask(testProject, id)
							if landed.State != "done" {
								t.Fatal(landed.State)
							}
						}
						return
					}
				}
			}
		})
	}
}

// Populate the same transaction boundaries the runner sees after a process
// restart. No test-only path decides whether an attempt succeeded.
func TestPipelineRecovery(t *testing.T) {
	o, store, driver, path := handoffFixture(t)
	repo := filepath.Dir(path)
	f := bridgeFixture{t: t, ctx: t.Context()}
	f.git(repo, "init", "-q", "-b", "main")
	f.git(repo, "config", "user.name", "Test")
	f.git(repo, "config", "user.email", "test@example.test")
	f.git(repo, "commit", "--allow-empty", "-qm", "base")
	m := &worktree.Manager{}
	o.worktrees = m
	o.branchWorktrees = m
	o.dirs.WorktreesDir = t.TempDir()
	yes := true
	cmd := "true"
	mustOK := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	_, err := store.UpdateProject(testProject, model.ProjectPatch{CheckCmd: &cmd, AllowPipelineChecks: &yes})
	mustOK(err)
	req := TaskRequest{Title: "Recovery", Brief: "Commit one change", Writer: ComparisonRuntime{Driver: "codex", Model: "gpt-5"}, Reviewer: ComparisonRuntime{Driver: "claude", Model: "claude-sonnet-4"}}
	get := func(id string) Task {
		t.Helper()
		task, err := store.GetProjectTask(testProject, id)
		mustOK(err)
		return *task
	}
	makeTask := func() Task {
		draft, err := o.CreateProjectTask(t.Context(), testProject, "", req)
		mustOK(err)
		task, err := o.MutateProjectTask(t.Context(), testProject, draft.ID, "start", draft.Revision)
		mustOK(err)
		o.reconcileTask(t.Context(), *task)
		return get(task.ID)
	}
	queue := func(task Task) Task {
		t.Helper()
		a := activeAttempt(task)
		w := model.Thread{ID: "thr_" + a.ID, ProjectID: testProject, ParentThreadID: &task.OwnerThreadID, Role: "worker", RepoID: &task.RepoID, RepoPath: repo, Title: req.Title, WorkspaceMode: "worktree", AccessMode: model.AccessWrite, Driver: req.Writer.Driver, Model: req.Writer.Model, PinRuntime: true}
		var err error
		w.Workdir, w.BranchName, w.BaseBranch, w.BaseSHA, err = m.CreateWorktreeAt(repo, o.workerWorktreeRoot(testProject), w.ID, w.Title, "main", task.BaseSHA)
		mustOK(err)
		w.CheckoutPath = w.Workdir
		a.State = "running"
		a.ThreadID = w.ID
		after := task
		after.WorkerThreadID = w.ID
		q := model.QueuedTurn{ID: a.ID, ProjectID: testProject, ThreadID: w.ID, SenderRole: "coordinator", AuthorLabel: "Pipeline", Mode: "queue", Content: stagePrompt(task), Cause: task.Cause}
		updated, err := store.ChangeTask(model.TaskChange{Before: task, After: after, Attempt: a, Worker: &w, Input: &q})
		mustOK(err)
		return *updated
	}
	cancel := func(task Task) {
		_, err := o.MutateProjectTask(t.Context(), testProject, task.ID, "cancel", task.Revision)
		mustOK(err)
	}
	for _, kind := range []string{"missing", "generic_done", "cancelled", "drift", "guard", "queued", "interrupted_check", "settled_check", "detached"} {
		if kind == "detached" {
			req.Writer.Model = "gpt-5.77"
		}
		task := queue(makeTask())
		a := activeAttempt(task)
		w, err := store.GetThread(a.ThreadID)
		mustOK(err)
		ids := []string{a.ID}
		input := model.Message{ThreadID: w.ID, Role: "coordinator", Content: stagePrompt(task), Cause: task.Cause}
		switch kind {
		case "guard":
			o.mu.Lock()
			o.stateLocked(task.WorkerThreadID).paused = true
			o.mu.Unlock()
			o.reconcileTask(t.Context(), task)
			o.mu.Lock()
			o.stateLocked(task.WorkerThreadID).paused = false
			o.mu.Unlock()
		case "drift":
			changed := "echo changed"
			_, err = store.UpdateProject(testProject, model.ProjectPatch{CheckCmd: &changed})
			mustOK(err)
			o.reconcileTask(t.Context(), task)
			_, err = store.UpdateProject(testProject, model.ProjectPatch{CheckCmd: &cmd})
			mustOK(err)
		case "missing":
			_, err = store.DeleteThread(w.ID)
			mustOK(err)
			o.reconcileTask(t.Context(), get(task.ID))
		case "generic_done":
			_, err = store.CreateMessage(input, ids)
			mustOK(err)
			_, err = store.CreateMessage(model.Message{ThreadID: w.ID, Role: "assistant", Status: "streaming", Content: "done"}, nil)
			mustOK(err)
			f.git(w.Workdir, "commit", "--allow-empty", "-qm", "unverified")
			mustOK(store.ResetRunningThreadsOnBoot())
			o.reconcileTask(t.Context(), get(task.ID))
		case "cancelled":
			cancel(task)
			msg, err := store.CreateMessage(model.Message{ThreadID: w.ID, Role: "assistant", Status: "done"}, nil)
			mustOK(err)
			done := "done"
			mustOK(store.UpdateMessage(msg.ID, model.MessagePatch{TaskAttemptID: a.ID, Status: &done, TaskTurnOK: true}))
			got := get(task.ID)
			if got.State != "cancelled" || got.Attempts[0].MessageID != msg.ID {
				t.Fatal("late completion advanced or lost evidence")
			}
			continue
		case "queued":
			o.reconcileTask(t.Context(), task)
			run := receive(t, driver.runs)
			if run.request.ThreadID != w.ID {
				t.Fatal("queue recreated worker")
			}
			o.reconcileTask(t.Context(), task)
			assertNoRun(t, driver)
			cancel(task)
			waitIdle(t, o, w.ID)
			continue
		case "interrupted_check", "settled_check":
			_, err = store.CreateMessage(input, ids)
			mustOK(err)
			f.git(w.Workdir, "commit", "--allow-empty", "-qm", "implementation")
			head := worktree.CurrentCommit(w.Workdir)
			msg, err := store.CreateMessage(model.Message{ThreadID: w.ID, Role: "assistant", Status: "done"}, nil)
			mustOK(err)
			done := "done"
			mustOK(store.UpdateMessage(msg.ID, model.MessagePatch{TaskAttemptID: a.ID, TaskTurnHead: head, Status: &done, TaskTurnOK: true}))
			o.reconcileTask(t.Context(), get(task.ID))
			task = get(task.ID)
			if task.Stage != "check_cmd" || task.HeadSHA != head {
				t.Fatalf("writer receipt lost: %+v", task)
			}
			o.reconcileTask(t.Context(), task)
			task = get(task.ID)
			a = activeAttempt(task)
			a.ThreadID = w.ID
			a.State = "running"
			_, err = store.ChangeTask(model.TaskChange{Before: task, After: task, Attempt: a})
			mustOK(err)
			check, err := store.StartThreadCheck(model.ThreadCheck{TaskAttemptID: a.ID, HeadSHA: head, Command: cmd, ThreadID: w.ID})
			mustOK(err)
			if kind == "settled_check" {
				check.Status = "passed"
				check.FinishedAt = check.StartedAt
				mustOK(store.FinishThreadCheck(*check))
			}
			mustOK(store.ResetRunningThreadsOnBoot())
			o.reconcileTask(t.Context(), get(task.ID))
			if kind == "settled_check" {
				got := get(task.ID)
				if got.Stage != "independent_review" || got.State != "ready" {
					t.Fatal(got.State, got.Stage)
				}
				cancel(got)
				continue
			}
		case "detached":
			manager, id, files := detachedFixtureFiles(t)
			f.git(w.Workdir, "commit", "--allow-empty", "-qm", "detached implementation")
			snapshot := detachedState{TaskAttempt: a.ID, Driver: w.Driver, Model: w.Model, Cause: task.Cause, SenderRole: "coordinator"}
			record := model.DetachedTurn{MessageID: id, ThreadID: w.ID, ControlPath: files.ControlPath(), SpoolPath: files.SpoolPath(), State: string(receipt(snapshot))}
			_, _, err = store.CreateDetachedMessage(model.Message{ID: id, ThreadID: w.ID, Role: "assistant", Status: "streaming"}, record, &input, ids)
			mustOK(err)
			spool := `{"seq":1,"start":{"pid":99999,"version":"fixture"}}
{"seq":2,"event":{"type":"done","data":{"response":"from spool"}}}
{"seq":3,"exit":{}}
`
			mustOK(os.WriteFile(files.SpoolPath(), []byte(spool), 0600))
			mustOK(store.ResetRunningThreadsOnBoot())
			// Reattach with a cold Codex listing. The writer receipt must
			// survive until the catalog can verify the pinned model.
			home := t.TempDir()
			t.Setenv("CODEX_HOME", home)
			bin := stubDriverBin(t)
			cfg := &config.Config{CodexBin: bin, ClaudeBin: bin}
			o.cachedDrivers = cfg.CachedDrivers
			o.validateWorkerModel = cfg.ValidateWorkerModel
			cold := make(chan struct{}, 1)
			o.listedModels = func(driver string) []config.ModelOption {
				models := cfg.ListedModels(driver)
				select {
				case cold <- struct{}{}:
				default:
				}
				return models
			}
			o.runner = manager
			mustOK(o.StartHubServer())
			receive(t, cold)
			waitIdle(t, o, w.ID)
			if got := get(task.ID); got.State != "running" || got.Attempts[0].MessageID != id {
				t.Fatalf("cold reattach: %s %s", got.State, got.BlockedReason)
			}
			mustOK(os.WriteFile(filepath.Join(home, "models_cache.json"), []byte(`{"models":[{"slug":"gpt-5.77","visibility":"list"}]}`), 0600))
			cfg.ListedModels("codex")
			o.wakeTasks()
			run := receive(t, driver.runs)
			if !run.request.ReadOnly || run.request.Role != "worker" || run.request.ThreadID == w.ID {
				t.Fatal("reattachment redispatched the writer")
			}
			got := get(task.ID)
			if got.Attempts[0].MessageID != id || got.Attempts[0].State != "passed" {
				t.Fatal("detached receipt lost")
			}
			cancel(got)
			continue
		}
		got := get(task.ID)
		if got.State != "blocked" {
			t.Fatalf("%s: state %s, stage %s", kind, got.State, got.Stage)
		}
		assertNoRun(t, driver)
	}
}
