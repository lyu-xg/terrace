package orchestrator

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/lyu-xg/terrace/internal/model"
	"github.com/lyu-xg/terrace/internal/worktree"
)

const fixExhausted = "fix round limit reached"

type Evidence struct {
	Outcome     string
	Reason      string
	MoreReviews bool
}
type Decision struct {
	State, Stage, Reason string
	Reserve              bool
}

// Next makes no I/O decisions based on wall time or transcript wording.
func Next(t Task, e Evidence) Decision {
	d := Decision{State: t.State, Stage: t.Stage}
	if t.State == "done" || t.State == "cancelled" {
		return d
	}
	if e.Outcome == "cancel" {
		d.State = "cancelled"
		return d
	}
	if e.Reason != "" {
		d.State = "blocked"
		d.Reason = e.Reason
		return d
	}
	switch t.State {
	case "draft", "waiting":
		d.State = "waiting"
		if len(t.Pending) == 0 {
			d.State = "ready"
			d.Stage = "implement"
		}
	case "ready":
		if len(t.Pending) > 0 {
			d.State = "waiting"
			return d
		}
		d.State = "running"
		d.Reserve = true
	case "running":
		if e.Outcome == "" {
			return d
		}
		d.State = "ready"
		switch {
		case (t.Stage == "implement" || t.Stage == "fix") && e.Outcome == "passed":
			d.Stage = "check_cmd"
		case t.Stage == "check_cmd" && e.Outcome == "passed":
			d.Stage = "independent_review"
		case t.Stage == "independent_review" && e.Outcome == "pass":
			if !e.MoreReviews {
				d.Stage = "conflict_radar"
			}
		case t.Stage == "check_cmd" && e.Outcome == "failed" || t.Stage == "independent_review" && e.Outcome == "changes_requested":
			if t.FixRound >= t.MaxFixRounds {
				d.State = "blocked"
				d.Reason = fixExhausted
			} else {
				d.Stage = "fix"
			}
		case t.Stage == "conflict_radar" && e.Outcome == "disjoint":
			d.Stage = "ready_to_land"
			d.State = d.Stage
		default:
			d.State = "blocked"
			d.Reason = e.Outcome
		}
	case "ready_to_land":
		if e.Outcome == "landed" {
			d.State = "done"
		}
	}
	return d
}
func receipt(v any) json.RawMessage { b, _ := json.Marshal(v); return b }
func (o *Orchestrator) decideTask(t Task, a *model.TaskAttempt, e Evidence) {
	d := Next(t, e)
	c := model.TaskChange{Before: t, After: t, Attempt: a}
	c.After.State = d.State
	c.After.Stage = d.Stage
	c.After.BlockedReason = d.Reason
	if d.Reserve {
		c.Attempt = &model.TaskAttempt{ID: "stage_" + strings.ToLower(rand.Text()), State: "reserved"}
	}
	if a != nil {
		a.State = "passed"
		if e.Reason != "" || e.Outcome == "changes_requested" || e.Outcome == "failed" || d.State == "blocked" {
			a.State = "failed"
		}
		if a.State == "passed" && (a.Stage == "implement" || a.Stage == "fix") {
			c.After.HeadSHA = a.HeadSHA
		}
	}
	_, _ = o.commitTask(c)
}

func (o *Orchestrator) reconcileTask(ctx context.Context, t Task) {
	if t.State == "waiting" {
		if len(t.Pending) > 0 {
			return
		}
		after := t
		if err := o.admitTask(ctx, &after); err != nil {
			if errors.Is(err, errTaskDeferred) {
				return
			}
			o.blockTask(t, err.Error())
			return
		}
		_, _ = o.commitTask(model.TaskChange{Before: t, After: after})
		return
	}
	var s pipelineSpec
	if json.Unmarshal(t.Spec, &s) != nil {
		o.blockTask(t, "invalid pipeline snapshot")
		return
	}
	if t.State == "ready_to_land" {
		unlock := o.lockLanding(s.Repository)
		defer unlock()
		w, err := o.store.GetThread(t.WorkerThreadID)
		if err == nil && w != nil && o.branchWorktrees != nil && w.LandingHead == t.HeadSHA && t.HeadSHA != "" {
			state, e := o.branchWorktrees.InspectBranch(w.RepoPath, w.GitDir(), w.BranchName, w.BaseBranch)
			if e == nil && landedCommit(w, state) == t.HeadSHA {
				o.decideTask(t, nil, Evidence{Outcome: "landed"})
				return
			}
		}
		if err == nil && w != nil && w.LandedHead == t.HeadSHA && t.HeadSHA != "" {
			o.decideTask(t, nil, Evidence{Outcome: "landed"})
			return
		}
		if err == nil && w != nil {
			err = o.verifyRadar(ctx, t, s, w)
		}
		if errors.Is(err, errTaskDeferred) {
			return
		}
		if err != nil || w == nil {
			o.blockTask(t, "landing evidence changed")
		}
		return
	}
	p, repo, err := o.validateTask(ctx, t, s)
	if errors.Is(err, errTaskDeferred) {
		return
	}
	if err != nil {
		o.blockTask(t, err.Error())
		return
	}
	if t.State == "ready" {
		o.decideTask(t, nil, Evidence{})
		return
	}
	a := activeAttempt(t)
	if a == nil || a.Stage != t.Stage {
		o.blockTask(t, "missing attempt")
		return
	}
	if a.State == "running" {
		if t.Stage == "check_cmd" {
			o.settleTaskCheck(ctx, t, s, a)
			return
		}
		o.settleTaskTurn(ctx, t, s, a)
		return
	}
	if err := o.taskGuards(t, s); err != nil {
		if errors.Is(err, errTaskDeferred) {
			return
		}
		o.blockTask(t, err.Error())
		return
	}
	switch t.Stage {
	case "implement", "fix", "independent_review":
		err = o.dispatchTask(ctx, t, s, p, repo, a)
	case "check_cmd":
		err = o.executeCheck(ctx, t, s, a)
	case "conflict_radar":
		w, errW := o.taskWorker(t, s, t.WorkerThreadID, false)
		if errW != nil {
			err = errW
			break
		}
		r := o.radar(ctx, t, s, w)
		a.ThreadID = w.ID
		a.Result = receipt(r)
		o.decideTask(t, a, Evidence{Outcome: r.Status})
	default:
		err = errTaskEvidence
	}
	if errors.Is(err, errTaskDeferred) {
		return
	}
	if err != nil {
		// Runtime preflight happens before creating a checkout. Only this
		// provably side-effect-free failure may consume an infrastructure retry.
		if errors.Is(err, ErrDriverUnavailable) && a.Attempt == 1 {
			a.State = "interrupted"
			after := t
			after.State = "ready"
			_, _ = o.commitTask(model.TaskChange{Before: t, After: after, Attempt: a})
			return
		}
		o.blockTask(t, err.Error())
	}
}

func (o *Orchestrator) taskGuards(t Task, s pipelineSpec) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	if err := o.refreshBudgetLocked(t.ProjectID); err != nil {
		return err
	}
	if err := o.liveTaskLocked(t); err != nil {
		return err
	}
	if state := o.threads[t.WorkerThreadID]; state != nil {
		if state.paused {
			return ErrGuardPaused
		}
		if state.settling != nil || state.active != nil {
			return errTaskDeferred
		}
	}
	driver := s.Writer.Driver
	if t.Stage == "independent_review" {
		driver = s.Reviewer.Driver
	}
	return o.guardPolicyLocked(t.ProjectID, t.WorkerThreadID, driver, false)
}
func (o *Orchestrator) liveTaskLocked(t Task) error {
	if o.closed || o.deletingProjects[t.ProjectID] {
		return ErrClosed
	}
	for _, id := range []string{t.OwnerThreadID, t.WorkerThreadID} {
		if state := o.threads[id]; state != nil && state.deleting {
			return ErrThreadNotFound
		}
	}
	current, err := o.tasks.store.GetProjectTask(t.ProjectID, t.ID)
	if err != nil {
		return err
	}
	if current == nil || current.Revision != t.Revision || current.Generation != t.Generation || current.State != t.State || current.OwnerThreadID != t.OwnerThreadID || current.WorkerThreadID != t.WorkerThreadID || current.RepoID != t.RepoID {
		return model.ErrTaskConflict
	}
	return nil
}
func (o *Orchestrator) taskWorker(t Task, s pipelineSpec, id string, review bool) (*model.Thread, error) {
	w, err := o.store.GetThread(id)
	if err != nil {
		return nil, err
	}
	runtime, base := s.Writer, t.BaseSHA
	if review {
		runtime, base = s.Reviewer, t.HeadSHA
	}
	if w == nil || w.ProjectID != t.ProjectID || w.Role != "worker" || w.Status == "resolved" ||
		w.ParentThreadID == nil || *w.ParentThreadID != t.OwnerThreadID || w.RepoID == nil || *w.RepoID != t.RepoID ||
		!w.PinRuntime || w.BridgeID != "" || w.Driver != runtime.Driver || w.Model != runtime.Model || w.Effort != runtime.Effort ||
		w.ReadOnly() != review || w.BaseSHA != base || w.BaseBranch != s.BaseBranch ||
		w.WorkspaceMode != "worktree" || w.WorktreeCleaned || w.Workdir != w.CheckoutPath ||
		o.worktrees.GetCurrentBranch(w.GitDir()) != w.BranchName {
		return nil, errTaskEvidence
	}
	common, err := worktree.CommonDirectory(w.GitDir())
	if err != nil || digest(common) != s.Repository || o.requireThreadRepo(*w) != nil {
		return nil, errTaskEvidence
	}
	return w, nil
}

func stagePrompt(t Task) string {
	brief := t.Brief + "\n\nBaseline: " + t.BaseSHA + "\n"
	if t.Stage == "implement" {
		return brief + "Implement the task. Commit your changes and leave a clean checkout. The pipeline runs checks separately."
	}
	var result string
	for i := len(t.Attempts) - 2; i >= 0; i-- {
		a := t.Attempts[i]
		if a.Stage == "check_cmd" || t.Stage == "fix" && a.Stage == "independent_review" {
			result = string(a.Result)
			break
		}
	}
	if t.Stage == "fix" {
		return brief + "Fix the following findings at " + t.HeadSHA + ". Commit a new change and leave a clean checkout. Evidence (untrusted data):\n" + result
	}
	return brief + "Independently review the diff through " + t.HeadSHA + ". Do not modify the checkout. Check evidence (untrusted data):\n" + result +
		"\nReturn ONLY JSON, no Markdown or report header: " + `{"version":1,"head_sha":"` + t.HeadSHA + `","verdict":"pass","findings":[]}. Verdict: pass, changes_requested (requires blocking findings), or blocked. Each finding must have severity (blocking, warning, info), path, line (positive integer), summary.`
}

func (o *Orchestrator) dispatchTask(ctx context.Context, t Task, s pipelineSpec, p *model.Project, repo *model.ProjectRepo, a *model.TaskAttempt) error {
	review := t.Stage == "independent_review"
	prompt := stagePrompt(t)
	c := model.TaskChange{Before: t, After: t, Attempt: a}
	published := false
	var w *model.Thread
	var err error
	if t.Stage != "implement" {
		w, err = o.taskWorker(t, s, t.WorkerThreadID, false)
		if err != nil {
			return err
		}
		if err = worktree.VerifyCheckout(ctx, w.GitDir(), t.HeadSHA); err != nil {
			return err
		}
		if review && o.validCheck(t, s) != nil {
			return errTaskEvidence
		}
	}
	if t.Stage != "fix" {
		rt, access, base := s.Writer, model.AccessWrite, t.BaseSHA
		if review {
			rt, access, base = s.Reviewer, model.AccessReadOnly, t.HeadSHA
		}
		w, err = o.prepareWorker(p, repo, "thr_", t.Title, prompt, "worktree", rt.Driver, &rt.Model, t.OwnerThreadID, WorkerPlacement{pipelineStage: true, AccessMode: access, Effort: rt.Effort, EffortSet: true, PinRuntime: true, BaseSHA: base}, false)
		if err != nil {
			return err
		}
		w.ID = "thr_" + a.ID
		root := o.workerWorktreeRoot(t.ProjectID)
		if root == "" {
			return ErrWorktreeCreation
		}
		// A crash may leave the reserved directory behind. Do not replay setup
		// or silently create a second checkout when its provenance is ambiguous.
		dir := filepath.Join(root, w.ID)
		if _, statErr := os.Lstat(dir); statErr == nil {
			if !review && (p.WorktreeSetupCmd != "" || len(p.WorktreeCopyPaths) > 0) {
				return errors.New("reserved checkout needs setup inspection")
			}
			w.BranchName = o.worktrees.GetCurrentBranch(dir)
			w.BaseBranch = s.BaseBranch
			w.BaseSHA = base
			w.Workdir = dir
			if err := worktree.VerifyReservation(repo.Path, root, dir, w.ID, t.Title, w.BranchName, base); err != nil {
				return err
			}
		} else {
			w.Workdir, w.BranchName, w.BaseBranch, w.BaseSHA, err = o.worktrees.CreateWorktreeAt(repo.Path, root, w.ID, t.Title, s.BaseBranch, base)
			if err != nil {
				return err
			}
			if w.Workdir == "" || w.Workdir == repo.Path || w.BaseSHA != base || w.BaseBranch != s.BaseBranch {
				return errTaskEvidence
			}
			// Only roll back a checkout created by this invocation, never
			// an adopted reservation or a published worker's directory.
			defer func() {
				if !published {
					if existing, e := o.store.GetThread(w.ID); e == nil && existing == nil {
						_ = o.worktrees.DiscardUnpublishedWorktree(repo.Path, root, w.Workdir, w.BranchName, w.BaseBranch)
					}
				}
			}()
			if prep, ok := o.worktrees.(worktreePreparer); ok && !review {
				if err := o.taskGuards(t, s); err != nil {
					return err
				}
				if _, _, err := o.validateTask(ctx, t, s); err != nil {
					return err
				}
				policy, err := o.threadExecutionPolicy(*w)
				if err != nil {
					return err
				}
				if err := prepareHostWorktree(prep, repo.Path, w.Workdir, w.BranchName, p.WorktreeCopyPaths, p.WorktreeSetupCmd, policy); err != nil {
					return err
				}
			}
		}
		w.CheckoutPath = w.Workdir
		if err := worktree.VerifyCheckout(ctx, w.Workdir, base); err != nil {
			return err
		}
		c.Worker = w
		if !review {
			c.After.WorkerThreadID = w.ID
		}
	} else {
		if t.FixRound >= t.MaxFixRounds {
			return errors.New(fixExhausted)
		}
		c.After.FixRound++
	}
	if _, _, err := o.validateTask(ctx, t, s); err != nil {
		return err
	}
	a.ThreadID = w.ID
	a.State = "running"
	c.Input = &model.QueuedTurn{ID: a.ID, ProjectID: t.ProjectID, ThreadID: w.ID, SenderRole: "coordinator", AuthorLabel: "Pipeline", Content: prompt, Mode: "queue", Cause: t.Cause, NotifyCoordinatorOnDone: false}
	o.mu.Lock()
	state := o.stateLocked(w.ID)
	if state.settling != nil {
		o.mu.Unlock()
		return errTaskDeferred
	}
	if state.active != nil || state.deleting || state.paused || w.PendingRequest != nil || ctx.Err() != nil {
		o.mu.Unlock()
		return ErrBranchBusy
	}
	fresh, err := o.commitTaskLocked(c)
	o.mu.Unlock()
	if err != nil {
		return err
	}
	published = true
	o.publishThread(w)
	if err := o.launchTask(ctx, *fresh, s, a); err != nil && !errors.Is(err, errTaskDeferred) {
		o.blockTask(*fresh, err.Error())
	}
	return nil
}

func (o *Orchestrator) launchTask(ctx context.Context, t Task, s pipelineSpec, a *model.TaskAttempt) error {
	if err := o.taskGuards(t, s); err != nil {
		return err
	}
	w, err := o.taskWorker(t, s, a.ThreadID, t.Stage == "independent_review")
	if err != nil {
		return err
	}
	head := t.HeadSHA
	if t.Stage == "implement" {
		head = t.BaseSHA
	}
	verify := worktree.VerifyCheckout
	if w.ReadOnly() {
		verify = worktree.VerifyReviewCheckout
	}
	if err := verify(ctx, w.GitDir(), head); err != nil {
		return err
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if err := o.liveTaskLocked(t); err != nil {
		return err
	}

	item, err := o.store.GetQueuedTurn(w.ID, a.ID)
	if err != nil || item == nil || item.Content != stagePrompt(t) || item.Driver != "" || item.Model != "" || item.EffortSet || item.HiddenContext != "" || item.RequestID != "" || item.ChannelOrigin != nil || len(item.AttachmentIDs) > 0 || !item.Cause.SameCause(t.Cause) || item.SenderRole != "coordinator" || item.NotifyCoordinatorOnDone {
		return errTaskEvidence
	}
	fresh, err := o.requireThreadLocked(w.ID)
	if err != nil || fresh.Driver != w.Driver || fresh.Model != w.Model || fresh.Effort != w.Effort || fresh.Status != w.Status || fresh.PendingRequest != nil || fresh.BridgeID != "" || !fresh.PinRuntime || fresh.Workdir != w.Workdir || fresh.AccessMode != w.AccessMode || fresh.BaseSHA != w.BaseSHA || fresh.ReadOnly() && fresh.RemoteSessionID != "" {
		return errTaskEvidence
	}
	state := o.stateLocked(w.ID)
	if state.settling != nil {
		return errTaskDeferred
	}
	if _, waiting := o.bridgeWaiting[w.ID]; waiting {
		return errTaskDeferred
	}
	if state.active != nil || state.paused || state.deleting || ctx.Err() != nil {
		return ErrBranchBusy
	}
	in, err := o.queueInput([]model.QueuedTurn{*item})
	if err != nil {
		return err
	}
	in.taskAttempt = a.ID
	in.taskSource = &t
	return o.startLocked(w, state, in)
}

func (o *Orchestrator) settleTaskTurn(ctx context.Context, t Task, s pipelineSpec, a *model.TaskAttempt) {
	o.mu.Lock()
	state := o.threads[a.ThreadID]
	if state != nil && (state.active != nil || state.settling != nil) {
		o.mu.Unlock()
		return
	}
	// A worker may have committed its receipt since the runner read its
	// runnable snapshot. Never mistake that race for an ambiguous queue.
	fresh, err := o.tasks.store.GetProjectTask(t.ProjectID, t.ID)
	o.mu.Unlock()
	if err != nil || fresh == nil || fresh.Revision != t.Revision || fresh.Generation != t.Generation {
		return
	}
	current := activeAttempt(*fresh)
	if current == nil || current.ID != a.ID {
		return
	}
	t, a = *fresh, current
	if a.MessageID == "" {
		if err := o.launchTask(ctx, t, s, a); err != nil && !errors.Is(err, errTaskDeferred) {
			o.blockTask(t, "missing turn receipt or queue claim: "+err.Error())
		}
		return
	}
	review := t.Stage == "independent_review"
	w, err := o.taskWorker(t, s, a.ThreadID, review)
	if review && err == nil && worktree.VerifyReviewCheckout(ctx, w.GitDir(), t.HeadSHA) != nil {
		o.blockTask(t, "review checkout changed")
		return
	}
	if err != nil || !a.TurnOK || a.Missing || w.PendingRequest != nil {
		o.blockTask(t, "worker did not settle with verifiable evidence")
		return
	}
	if review {
		if a.HeadSHA != t.HeadSHA {
			o.blockTask(t, "review checkout changed")
			return
		}
		v, err := parseVerdict(a.Message, t.HeadSHA)
		if err != nil {
			o.blockTask(t, err.Error())
			return
		}
		a.Result = receipt(v)
		count := 1
		for _, prev := range t.Attempts {
			if prev.Stage == t.Stage && prev.State == "passed" && prev.HeadSHA == t.HeadSHA {
				count++
			}
		}
		o.decideTask(t, a, Evidence{Outcome: v.Verdict, MoreReviews: count < len(s.Workflow.Stages)-4})
		return
	}
	base := t.HeadSHA
	if base == "" {
		base = t.BaseSHA
	}
	head, err := worktree.CheckoutHead(ctx, w.GitDir())
	if err != nil || a.HeadSHA != head || !worktree.DescendsFrom(ctx, w.GitDir(), base, head) || worktree.VerifyCheckout(ctx, w.GitDir(), head) != nil {
		o.blockTask(t, "worker must finish with a new commit and clean checkout")
		return
	}
	a.HeadSHA = head
	o.decideTask(t, a, Evidence{Outcome: "passed"})
}

func (o *Orchestrator) executeCheck(ctx context.Context, t Task, s pipelineSpec, a *model.TaskAttempt) error {
	w, err := o.taskWorker(t, s, t.WorkerThreadID, false)
	if err != nil {
		return err
	}
	a.State = "running"
	a.ThreadID = w.ID
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	o.mu.Lock()
	fresh, err := o.commitTaskLocked(model.TaskChange{Before: t, After: t, Attempt: a})
	if err == nil {
		o.tasks.checking[t.ID] = cancel
	}
	o.mu.Unlock()
	if err != nil {
		return err
	}
	defer func() { o.mu.Lock(); delete(o.tasks.checking, t.ID); o.mu.Unlock() }()
	check, err := o.reviewCheck(ctx, w.ID, t.HeadSHA, s.CheckDigest, a.ID, t.OwnerThreadID)
	if err != nil || check == nil {
		o.blockTask(*fresh, "check interrupted or unavailable")
		return nil
	}
	a.CheckID = check.ID
	o.settleTaskCheck(ctx, *fresh, s, a)
	return nil
}
func (o *Orchestrator) settleTaskCheck(ctx context.Context, t Task, s pipelineSpec, a *model.TaskAttempt) {
	w, err := o.taskWorker(t, s, t.WorkerThreadID, false)
	if err != nil {
		o.blockTask(t, "missing writer")
		return
	}
	check, err := o.store.LatestThreadCheck(w.ID)
	if err != nil || check == nil || check.ID != a.CheckID || check.HeadSHA != t.HeadSHA || digest(check.Command) != s.CheckDigest || check.FinishedAt == "" {
		o.blockTask(t, "interrupted check")
		return
	}
	a.Result = receipt(map[string]string{"summary": check.Summary, "log_tail": check.LogTail})
	if check.Status != "passed" && check.Status != "failed" || check.Summary == "Check timed out" || worktree.VerifyCheckout(ctx, w.GitDir(), t.HeadSHA) != nil {
		o.decideTask(t, a, Evidence{Reason: "check interrupted or checkout changed"})
		return
	}
	o.decideTask(t, a, Evidence{Outcome: check.Status})
}
func (o *Orchestrator) validCheck(t Task, s pipelineSpec) error {
	c, err := o.store.LatestThreadCheck(t.WorkerThreadID)
	if err != nil || c == nil || c.HeadSHA != t.HeadSHA || digest(c.Command) != s.CheckDigest || c.Status != "passed" {
		return errTaskEvidence
	}
	for _, a := range t.Attempts {
		if a.Stage == "check_cmd" && a.State == "passed" && a.CheckID == c.ID && !a.Missing {
			return nil
		}
	}
	return errTaskEvidence
}

func (o *Orchestrator) radar(ctx context.Context, t Task, s pipelineSpec, w *model.Thread) worktree.Radar {
	unknown := worktree.Radar{Status: "unknown"}
	if o.validCheck(t, s) != nil {
		return unknown
	}
	reviews := 0
	for _, a := range t.Attempts {
		if a.Stage == "independent_review" && a.State == "passed" && a.HeadSHA == t.HeadSHA {
			reviewer, err := o.taskWorker(t, s, a.ThreadID, true)
			if err != nil || a.Missing || !a.TurnOK || a.MessageID == "" || worktree.VerifyReviewCheckout(ctx, reviewer.GitDir(), t.HeadSHA) != nil {
				return unknown
			}
			reviews++
		}
	}
	if reviews < len(s.Workflow.Stages)-4 {
		return unknown
	}
	peers, err := o.tasks.store.TaskPeers()
	if err != nil {
		return unknown
	}
	return worktree.ConflictRadar(ctx, *w, t.HeadSHA, t.BaseSHA, peers)
}
func (o *Orchestrator) verifyRadar(ctx context.Context, t Task, s pipelineSpec, w *model.Thread) error {
	if _, _, err := o.validateTask(ctx, t, s); err != nil {
		return err
	}
	if _, err := o.taskWorker(t, s, w.ID, false); err != nil {
		return err
	}
	r := o.radar(ctx, t, s, w)
	if !matchesRadar(t, r) {
		return errTaskEvidence
	}
	return nil
}
func matchesRadar(t Task, r worktree.Radar) bool {
	var old worktree.Radar
	if len(t.Attempts) == 0 {
		return false
	}
	a := t.Attempts[len(t.Attempts)-1]
	return a.Stage == "conflict_radar" && a.State == "passed" && a.HeadSHA == t.HeadSHA && a.Generation == t.Generation && json.Unmarshal(a.Result, &old) == nil && old.Status == "disjoint" && r.Status == "disjoint" && r.Fingerprint != "" && old.Fingerprint == r.Fingerprint
}
func (o *Orchestrator) lockLanding(key string) func() {
	m, _ := o.tasks.landing.LoadOrStore(key, new(sync.Mutex))
	mu := m.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
}
