package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/lyu-xg/terrace/internal/model"
	"github.com/lyu-xg/terrace/internal/worktree"
)

const reviewTTL = 8 * time.Second

type branchWorktrees interface {
	ReviewBranch(repo, dir, branch, base string) (worktree.BranchState, error)
	InspectBranch(repo, dir, branch, base string) (worktree.BranchState, error)
	BranchCommitsAhead(repo, branch, base string) (bool, error)
	GetDiffSummaryAt(dir, branch, base string, state worktree.BranchState, opts model.DiffOptions) model.DiffSummary
	HasRetainedIgnoredFiles(repo, dir string, copyPaths []string) (bool, error)
	PrepareLand(repo, dir, branch, base, head, baseSHA, mode string) (worktree.BranchState, error)
	FinishLand(repo, dir, branch, base string, reviewed worktree.BranchState) error
	CleanupLanded(repo, root, dir, branch, base, landedHead string, copyPaths ...string) error
}

type ReviewSnapshot struct {
	worktree.BranchState
	ThreadID       string             `json:"thread_id"`
	Branch         string             `json:"branch"`
	Base           string             `json:"base"`
	Ready          bool               `json:"ready"`
	Blocker        string             `json:"blocker,omitempty"`
	CheckCmd       string             `json:"check_cmd"`
	CheckStatus    string             `json:"check_status"`
	Check          *model.ThreadCheck `json:"check,omitempty"`
	Landed         bool               `json:"landed"`
	Cleanup        bool               `json:"cleanup"`
	CleanupBlocker string             `json:"cleanup_blocker,omitempty"`
	CanCheck       bool               `json:"can_check"`
}

type gitReview struct {
	repo, dir, branch, base string
	expires                 time.Time
	state                   worktree.BranchState
	err                     error
}

// reviewRepository is the single project-to-repository resolution seam for
// review, check, land and cleanup. Legacy workers may lack a repository snapshot.
func reviewRepository(project *model.Project, thread *model.Thread) string {
	return threadRepoPath(project, *thread)
}

// Resolve the effective command for both the initial review and the final
// landing check. Re-read it under the settings lock to detect changes.
func (o *Orchestrator) reviewProjectLocked(t *model.Thread) (*model.Project, error) {
	project, err := o.availableProjectLocked(t.ProjectID)
	if err != nil || t.RepoID == nil {
		return project, err
	}
	repos, err := o.store.ListProjectRepos(t.ProjectID)
	if err != nil {
		return nil, err
	}
	for _, repo := range repos {
		if repo.ID == *t.RepoID && repo.Path == t.RepoPath && strings.TrimSpace(repo.CheckCmd) != "" {
			effective := *project
			effective.CheckCmd = repo.CheckCmd
			return &effective, nil
		}
	}
	return project, nil
}

func reviewable(t *model.Thread) bool {
	return t.Role == "worker" && t.WorkspaceMode == "worktree" && t.BranchName != "" && t.BaseBranch != ""
}

func (o *Orchestrator) forgetReview(threadID string) {
	o.reviewMu.Lock()
	defer o.reviewMu.Unlock()
	delete(o.reviews, threadID)
}

func (o *Orchestrator) gitReview(p *model.Project, t *model.Thread, refresh bool) (worktree.BranchState, error) {
	if o.branchWorktrees == nil {
		return worktree.BranchState{}, ErrReviewUnavailable
	}
	repo := reviewRepository(p, t)
	o.reviewMu.Lock()
	entry := o.reviews[t.ID]
	if !refresh && entry != nil && time.Now().Before(entry.expires) &&
		entry.repo == repo && entry.dir == t.GitDir() && entry.branch == t.BranchName && entry.base == t.BaseBranch {
		state, err := entry.state, entry.err
		o.reviewMu.Unlock()
		return state, err
	}
	entry = &gitReview{repo: repo, dir: t.GitDir(), branch: t.BranchName, base: t.BaseBranch}
	o.reviews[t.ID] = entry
	o.reviewMu.Unlock()

	state, err := o.branchWorktrees.ReviewBranch(repo, t.GitDir(), t.BranchName, t.BaseBranch)
	o.reviewMu.Lock()
	defer o.reviewMu.Unlock()
	if o.reviews[t.ID] == entry {
		entry.state, entry.err, entry.expires = state, err, time.Now().Add(reviewTTL)
	}
	return state, err
}

func (o *Orchestrator) ReviewThread(id string, refresh bool) (*ReviewSnapshot, error) {
	o.mu.Lock()
	t, err := o.requireThreadLocked(id)
	if err != nil {
		o.mu.Unlock()
		return nil, err
	}
	if !reviewable(t) {
		o.mu.Unlock()
		return nil, nil
	}
	p, err := o.reviewProjectLocked(t)
	state := o.threads[id]
	busy := state != nil && (state.active != nil || state.settling != nil)
	o.mu.Unlock()
	if err != nil {
		return nil, err
	}
	r := &ReviewSnapshot{ThreadID: id, Base: t.BaseBranch, Branch: t.BranchName, CheckCmd: p.CheckCmd}
	if t.WorktreeCleaned {
		r.Landed, r.HeadSHA = t.LandedHead != "", t.LandedHead
		r.Check, err = o.store.LatestThreadCheck(id)
		r.CheckStatus = checkStatus(p.CheckCmd, r.HeadSHA, r.Check)
		return r, err
	}
	if o.requireThreadRepo(*t) != nil {
		r.Blocker, r.CheckStatus = "git_state", checkStatus(p.CheckCmd, "", nil)
		return r, nil
	}
	r.BranchState, err = o.gitReview(p, t, refresh)
	var checkErr error
	r.Check, checkErr = o.store.LatestThreadCheck(id)
	if checkErr != nil {
		return nil, checkErr
	}
	r.CheckStatus = checkStatus(p.CheckCmd, r.HeadSHA, r.Check)
	r.Landed = err == nil && landedCommit(t, r.BranchState) != ""
	// A prior cleanup can remove the checkout before deleting the branch ref.
	if err != nil && t.LandedHead != "" && r.HeadSHA == "" {
		if _, statErr := os.Lstat(t.GitDir()); errors.Is(statErr, os.ErrNotExist) {
			r.Landed = true
		}
	}
	r.Cleanup = r.Landed && !busy && t.PendingRequest == nil && !r.Dirty
	if r.Cleanup && err == nil {
		ignored, ignoredErr := o.branchWorktrees.HasRetainedIgnoredFiles(reviewRepository(p, t), t.GitDir(), p.WorktreeCopyPaths)
		if ignoredErr != nil {
			r.Cleanup, r.CleanupBlocker = false, "git_state"
		} else if ignored {
			r.Cleanup, r.CleanupBlocker = false, "cleanup_files"
		}
	}
	if r.Landed && r.Dirty {
		r.CleanupBlocker = "worker_dirty"
	}
	r.CanCheck = err == nil && !busy && t.Status != "running" && !r.Dirty && p.CheckCmd != "" && !r.Landed && t.Status != "resolved"
	switch {
	case err != nil:
		r.Blocker = "git_state"
	case busy || t.Status == "running":
		r.Blocker = "thread_busy"
	case t.PendingRequest != nil || t.Status == "waiting_user":
		r.Blocker = "open_request"
	case r.Dirty:
		r.Blocker = "worker_dirty"
	case r.BaseDirty:
		r.Blocker = "base_dirty"
	case r.Ahead == 0:
		r.Blocker = "no_commits"
	case t.Status == "resolved":
		r.Blocker = "resolved"
	case r.Rebase == "conflict":
		r.Blocker = "rebase_conflict"
	case r.Rebase == "merge_history":
		r.Blocker = "merge_history"
	default:
		r.Ready = true
	}
	if o.tasks.store != nil && strings.HasPrefix(t.ID, "thr_stage_") && !r.Landed {
		task, err := o.tasks.store.TaskForWorker(t.ID)
		if err != nil {
			return nil, err
		}
		if task == nil || task.State != "ready_to_land" || task.HeadSHA != r.HeadSHA || task.BaseSHA != r.BaseSHA {
			r.Ready = false
			r.CanCheck = false
			r.Blocker = "pipeline"
		}
	}
	return r, nil
}

func landedCommit(t *model.Thread, state worktree.BranchState) string {
	if state.HeadSHA == "" || state.BaseSHA == "" || state.Ahead != 0 {
		return ""
	}
	if state.HeadSHA == t.LandedHead || state.HeadSHA == t.LandingHead {
		return state.HeadSHA
	}
	return ""
}

func checkStatus(command, head string, check *model.ThreadCheck) string {
	switch {
	case command == "":
		return "off"
	case check == nil:
		return "unknown"
	case check.HeadSHA != head || check.Command != command:
		return "stale"
	default:
		return check.Status
	}
}

// ProjectReviews evaluates idle worktrees with bounded parallelism.
func (o *Orchestrator) ProjectReviews(ctx context.Context, projectID string) ([]ReviewSnapshot, error) {
	threads, err := o.store.ListThreads(projectID)
	if err != nil {
		return nil, err
	}
	indices := make(chan int)
	results := make([]*ReviewSnapshot, len(threads))
	readErrors := make([]error, len(threads))
	var wg sync.WaitGroup
	for range min(4, len(threads)) {
		wg.Go(func() {
			for i := range indices {
				results[i], readErrors[i] = o.ReviewThread(threads[i].ID, false)
			}
		})
	}
	for i, t := range threads {
		if t.Status != "resolved" && reviewable(&t) && ctx.Err() == nil {
			indices <- i
		}
	}
	close(indices)
	wg.Wait()
	reviews := []ReviewSnapshot{}
	for i, result := range results {
		if err := readErrors[i]; err != nil && !errors.Is(err, ErrThreadNotFound) {
			return nil, err
		}
		if result != nil {
			reviews = append(reviews, *result)
		}
	}
	return reviews, ctx.Err()
}

type BranchActionError string

func (e BranchActionError) Error() string { return string(e) }

const (
	ErrReviewUnavailable  BranchActionError = "git_state"
	ErrBranchBusy         BranchActionError = "thread_busy"
	ErrCheckRequired      BranchActionError = "check_required"
	ErrCheckConfiguration BranchActionError = "check_unconfigured"
	ErrNoCommits          BranchActionError = "no_commits"
	ErrResolvedReview     BranchActionError = "resolved"
)

// branchSubmissionError runs under the scheduler lock. A branch operation
// refuses new turns instead of accepting work it might be unable to drain.
func (o *Orchestrator) branchSubmissionError(t *model.Thread) error {
	if t.WorktreeCleaned {
		return ErrWorktreeCleaned
	}
	if state := o.threads[t.ID]; state != nil && state.branchAction {
		return ErrBranchBusy
	}
	return nil
}

func (o *Orchestrator) reserveBranch(ctx context.Context, id string, allowRequest, allowResolved bool) (*model.Thread, *model.Project, func(), error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	t, err := o.requireThreadLocked(id)
	if err != nil {
		return nil, nil, nil, err
	}
	p, err := o.reviewProjectLocked(t)
	if err != nil {
		return nil, nil, nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, nil, err
	}
	if !reviewable(t) || o.branchWorktrees == nil || t.WorktreeCleaned {
		return nil, nil, nil, ErrReviewUnavailable
	}
	if err := o.requireThreadRepo(*t); err != nil {
		return nil, nil, nil, err
	}
	if !allowResolved && t.Status == "resolved" {
		return nil, nil, nil, ErrResolvedReview
	}
	state := o.threads[id]
	if t.Status == "running" || (state != nil && (state.active != nil || state.settling != nil)) {
		return nil, nil, nil, ErrBranchBusy
	}
	if !allowRequest && (t.PendingRequest != nil || t.Status == "waiting_user") {
		return nil, nil, nil, ErrOpenRequest
	}
	state = o.stateLocked(id)
	state.settling = make(chan struct{})
	state.branchAction = true
	release := func() {
		o.mu.Lock()
		defer o.mu.Unlock()
		close(state.settling)
		state.settling = nil
		state.branchAction = false
		o.pruneLocked(id, state)
		fresh, err := o.store.GetThread(id)
		if err == nil && fresh != nil {
			o.publishThread(fresh)
		}
	}
	return t, p, release, nil
}

// CommitBranch keeps browser commits out of an in-progress check or land
// and invalidates the review snapshot for every connected client.
func (o *Orchestrator) CommitBranch(ctx context.Context, id, message string) (model.GitActionResult, error) {
	t, _, release, err := o.reserveBranch(ctx, id, true, true)
	if err != nil {
		return model.GitActionResult{}, err
	}
	defer release()
	defer o.forgetReview(id)
	if o.worktrees.GetCurrentBranch(t.GitDir()) != t.BranchName {
		return model.GitActionResult{Error: "Worker worktree is not on its registered branch"}, nil
	}
	return o.worktrees.CommitWorktree(t.GitDir(), message), nil
}

func (o *Orchestrator) RunReviewCheck(ctx context.Context, id, expectedHead string) (*model.ThreadCheck, error) {
	return o.reviewCheck(ctx, id, expectedHead, "", "", "")
}
func (o *Orchestrator) reviewCheck(ctx context.Context, id, expectedHead, requiredDigest, attemptID, actor string) (*model.ThreadCheck, error) {
	t, p, release, err := o.reserveBranch(ctx, id, true, false)
	if err != nil {
		return nil, err
	}
	defer release()
	if p.CheckCmd == "" {
		return nil, ErrCheckConfiguration
	}
	s, err := o.branchWorktrees.InspectBranch(reviewRepository(p, t), t.GitDir(), t.BranchName, t.BaseBranch)
	if err != nil {
		return nil, err
	}
	if s.HeadSHA != expectedHead {
		return nil, worktree.ErrHeadChanged
	}
	if s.Dirty {
		return nil, worktree.ErrWorkerDirty
	}
	if requiredDigest != "" {
		o.mu.Lock()
		current, err := o.reviewProjectLocked(t)
		o.mu.Unlock()
		if err != nil || !current.AllowPipelineChecks || digest(current.CheckCmd) != requiredDigest || current.CheckCmd != p.CheckCmd || ctx.Err() != nil {
			return nil, ErrCheckConfiguration
		}
	}
	return o.runReviewCheck(ctx, t, p.CheckCmd, s.HeadSHA, attemptID, actor)
}

func (o *Orchestrator) runReviewCheck(ctx context.Context, t *model.Thread, command, head, attemptID, actor string) (*model.ThreadCheck, error) {
	policy, err := o.worktreeExecutionPolicy(*t, actor)
	if err != nil {
		return nil, err
	}
	if err := policy.ValidateLocalExecution(); err != nil {
		return nil, err
	}
	c, err := o.store.StartThreadCheck(model.ThreadCheck{TaskAttemptID: attemptID, ThreadID: t.ID, Command: command, HeadSHA: head})
	if err != nil {
		return nil, err
	}
	o.publishThread(t)
	c.Status, c.Summary, c.LogTail = worktree.RunBranchCheck(ctx, t.GitDir(), head, command, policy)
	c.FinishedAt = time.Now().UTC().Format(time.RFC3339Nano)
	err = o.store.FinishThreadCheck(*c)
	if err == nil {
		o.publishThread(t)
	}
	return c, err
}

type LandOptions struct {
	Mode          string  `json:"mode"`
	ExpectedHead  string  `json:"expected_head"`
	ExpectedBase  string  `json:"expected_base"`
	Force         bool    `json:"force"`
	ExpectedCheck *string `json:"expected_check"`
}

type workerLanding struct {
	Landed          bool            `json:"landed"`
	BaseBranch      string          `json:"base_branch"`
	OldHead         string          `json:"old_head"`
	NewHead         string          `json:"new_head"`
	Mode            string          `json:"mode"`
	WorktreeCleaned bool            `json:"worktree_cleaned"`
	CleanupError    string          `json:"cleanup_error,omitempty"`
	ReviewSnapshot  *ReviewSnapshot `json:"review_snapshot"`
	Thread          *model.Thread   `json:"-"`
}

func (o *Orchestrator) LandThread(ctx context.Context, id, user string, options LandOptions) (*model.Thread, error) {
	if options.Force && options.ExpectedCheck == nil {
		return nil, worktree.ErrBaseChanged
	}
	landing, err := o.landThread(ctx, id, user, options, false)
	if err != nil {
		return nil, err
	}
	return landing.Thread, nil
}

func (o *Orchestrator) landThread(ctx context.Context, id, actor string, options LandOptions, cleanup bool) (*workerLanding, error) {
	t, p, release, err := o.reserveBranch(ctx, id, false, false)
	if err != nil {
		return nil, err
	}
	defer release()
	repo := reviewRepository(p, t)
	if strings.HasPrefix(t.ID, "thr_stage_") && t.ReadOnly() {
		return nil, model.ErrTaskConflict
	}
	common, identityErr := worktree.CommonDirectory(repo)
	if identityErr != nil {
		common = repo
	}
	unlock := o.lockLanding(digest(common))
	defer unlock()
	var task *Task
	var spec pipelineSpec
	if o.tasks.store != nil {
		task, err = o.tasks.store.TaskForWorker(id)
		if err != nil {
			return nil, err
		}
		if task != nil {
			if task.State != "ready_to_land" || identityErr != nil || options.Force || options.ExpectedHead != task.HeadSHA || options.ExpectedBase != "" && options.ExpectedBase != task.BaseSHA || json.Unmarshal(task.Spec, &spec) != nil {
				return nil, model.ErrTaskConflict
			}
			options.ExpectedBase = task.BaseSHA
			if err = o.verifyRadar(ctx, *task, spec, t); err != nil {
				if errors.Is(err, errTaskDeferred) {
					return nil, model.ErrTaskConflict
				}
				o.blockTask(*task, "landing evidence changed")
				return nil, model.ErrTaskConflict
			}
		}
	}
	if options.ExpectedCheck != nil && *options.ExpectedCheck != p.CheckCmd {
		return nil, worktree.ErrBaseChanged
	}
	// MCP may omit the reviewed head and uses the current local base. Capture
	// both under the branch reservation before checking or mutating either ref.
	if options.ExpectedBase == "" {
		state, err := o.branchWorktrees.InspectBranch(repo, t.GitDir(), t.BranchName, t.BaseBranch)
		if err != nil {
			return nil, err
		}
		if options.ExpectedHead != "" && options.ExpectedHead != state.HeadSHA {
			return nil, worktree.ErrHeadChanged
		}
		options.ExpectedHead, options.ExpectedBase = state.HeadSHA, state.BaseSHA
	}
	if p.CheckCmd != "" && !options.Force {
		c, err := o.store.LatestThreadCheck(id)
		if err != nil {
			return nil, err
		}
		if checkStatus(p.CheckCmd, options.ExpectedHead, c) != "passed" {
			return nil, ErrCheckRequired
		}
	}
	if options.Force {
		slog.Warn("Requested landing with check override", "thread_id", id, "actor", actor,
			"head_sha", options.ExpectedHead, "base", t.BaseBranch, "mode", options.Mode)
	}
	s, err := o.branchWorktrees.PrepareLand(repo, t.GitDir(), t.BranchName, t.BaseBranch,
		options.ExpectedHead, options.ExpectedBase, options.Mode)
	if err != nil {
		return nil, err
	}
	if s.Ahead == 0 && landedCommit(t, s) == "" {
		return nil, ErrNoCommits
	}
	if p.CheckCmd != "" && s.HeadSHA != options.ExpectedHead && !options.Force {
		check, err := o.runReviewCheck(ctx, t, p.CheckCmd, s.HeadSHA, "", actor)
		if err != nil {
			return nil, err
		}
		if check.Status != "passed" {
			return nil, ErrCheckRequired
		}
	}
	o.tasks.policy.RLock()
	defer o.tasks.policy.RUnlock()
	if task != nil {
		err = o.verifyRadar(ctx, *task, spec, t)
		if errors.Is(err, errTaskDeferred) {
			return nil, model.ErrTaskConflict
		}
		if s.HeadSHA != task.HeadSHA || err != nil {
			o.blockTask(*task, "landing evidence changed")
			return nil, model.ErrTaskConflict
		}
	}
	updated, err := o.finishLanding(ctx, t, p, s, task)
	if err != nil {
		return nil, err
	}
	if task != nil {
		o.decideTask(*task, nil, Evidence{Outcome: "landed"})
	}
	landing := &workerLanding{Landed: true, BaseBranch: t.BaseBranch, OldHead: s.BaseSHA,
		NewHead: s.HeadSHA, Mode: options.Mode, Thread: updated}
	if cleanup {
		cleaned, err := o.cleanupLandedWorktree(p, updated, s.HeadSHA)
		if err != nil {
			// Local integration succeeded even if the checkout must be kept.
			landing.CleanupError = err.Error()
		} else {
			landing.Thread, landing.WorktreeCleaned = cleaned, true
		}
	}
	slog.Info("Landed worker branch locally", "thread_id", id, "actor", actor, "head_sha", s.HeadSHA,
		"base", t.BaseBranch, "mode", options.Mode, "force", options.Force)
	return landing, nil
}

func (o *Orchestrator) finishLanding(ctx context.Context, t *model.Thread, p *model.Project, s worktree.BranchState, task *Task) (*model.Thread, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// Validate the current command again. Settings can change while a check runs.
	o.mu.Lock()
	defer o.mu.Unlock()
	current, err := o.reviewProjectLocked(t)
	if err != nil {
		return nil, err
	}
	id, repo := t.ID, reviewRepository(p, t)
	if reviewRepository(current, t) != repo || current.CheckCmd != p.CheckCmd || o.requireThreadRepo(*t) != nil {
		return nil, worktree.ErrBaseChanged
	}
	if task != nil {
		if err := o.liveTaskLocked(*task); err != nil {
			return nil, err
		}
	}
	if s.Ahead != 0 {
		// Persist intent before the ref update. A concurrent read or retry can
		// recover the landing only after Git confirms the commit is in the base.
		if _, err := o.store.UpdateThread(id, model.ThreadPatch{LandingHead: &s.HeadSHA}); err != nil {
			return nil, err
		}
		// The branch reservation, repository lock and settings read lock
		// remain held while Git runs. Other projects can keep scheduling.
		o.mu.Unlock()
		err = o.branchWorktrees.FinishLand(repo, t.GitDir(), t.BranchName, t.BaseBranch, s)
		o.mu.Lock()
		if err != nil {
			return nil, err
		}
		fresh, err := o.requireThreadLocked(id)
		if err != nil {
			return nil, err
		}
		if fresh.LandingHead != s.HeadSHA || fresh.BranchName != t.BranchName || fresh.GitDir() != t.GitDir() || fresh.ProjectID != t.ProjectID || o.closed {
			return nil, worktree.ErrHeadChanged
		}
		if task != nil {
			if err := o.liveTaskLocked(*task); err != nil {
				return nil, err
			}
		}
	}
	status, empty := "done", ""
	updated, err := o.store.UpdateThread(id, model.ThreadPatch{LandedHead: &s.HeadSHA, LandingHead: &empty, Status: &status})
	if err != nil {
		slog.Error("Git advanced the base but the thread update failed", "thread_id", id, "head_sha", s.HeadSHA, "error", err)
		return nil, fmt.Errorf("Git advanced the base to %s, but Terrace could not update the thread: %w", s.HeadSHA, err)
	}
	o.reviewMu.Lock()
	for id, entry := range o.reviews {
		if entry.repo == repo {
			delete(o.reviews, id)
		}
	}
	o.reviewMu.Unlock()
	return updated, nil
}

func (o *Orchestrator) CleanupLanded(ctx context.Context, id string) (*model.Thread, error) {
	t, p, release, err := o.reserveBranch(ctx, id, false, true)
	if err != nil {
		return nil, err
	}
	defer release()
	head, empty := t.LandedHead, ""
	if t.LandingHead != "" {
		state, err := o.branchWorktrees.InspectBranch(reviewRepository(p, t), t.GitDir(), t.BranchName, t.BaseBranch)
		if err == nil && landedCommit(t, state) == t.LandingHead {
			head = t.LandingHead
			// Persist recovered landing before any removal so cleanup remains
			// retryable if its final database write fails.
			if _, err := o.store.UpdateThread(id, model.ThreadPatch{LandedHead: &head, LandingHead: &empty}); err != nil {
				return nil, err
			}
		}
	}
	return o.cleanupLandedWorktree(p, t, head)
}

func (o *Orchestrator) cleanupLandedWorktree(p *model.Project, t *model.Thread, head string) (*model.Thread, error) {
	if head == "" {
		return nil, worktree.ErrUnmerged
	}
	if o.dirs.WorktreesDir == "" || !validProjectComponent(p.ID) {
		return nil, ErrReviewUnavailable
	}
	root := filepath.Join(o.dirs.WorktreesDir, p.ID)
	if err := o.branchWorktrees.CleanupLanded(reviewRepository(p, t), root, t.GitDir(), t.BranchName, t.BaseBranch, head, p.WorktreeCopyPaths...); err != nil {
		return nil, err
	}
	cleaned := true
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.store.UpdateThread(t.ID, model.ThreadPatch{WorktreeCleaned: &cleaned})
}
