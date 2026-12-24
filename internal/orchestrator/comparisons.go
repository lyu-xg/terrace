package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/lyu-xg/terrace/internal/bridge"
	"github.com/lyu-xg/terrace/internal/model"
	"github.com/lyu-xg/terrace/internal/worktree"
)

type comparisonStore interface {
	BlindComparisonLabels(string, string) (map[string]string, error)
	CreateComparison(model.WorkerComparison, []model.Thread) (*model.WorkerComparison, error)
	GetComparison(string, bool) (*model.WorkerComparison, error)
	ComparisonForThread(string) (*model.WorkerComparison, error)
	ListComparisons(string, bool) ([]model.WorkerComparison, error)
	FinishComparisonCandidate(string, string, string, func(model.WorkerComparison) string) (*model.WorkerComparison, error)
	RevealComparison(string) (*model.WorkerComparison, error)
	ResolveComparison(string, string, string, bool) (*model.WorkerComparison, error)
	CancelComparison(string) (*model.WorkerComparison, error)
}

type ComparisonRuntime struct {
	Driver string `json:"driver"`
	Model  string `json:"model"`
	Effort string `json:"effort"`
	Bridge string `json:"bridge"`
}

type ComparisonRequest struct {
	Prompt                 string              `json:"prompt"`
	Title                  string              `json:"title"`
	Mode                   string              `json:"mode"`
	Blind                  *bool               `json:"blind"`
	StrictSandbox          bool                `json:"strict_sandbox"`
	RequireDiverseFamilies bool                `json:"require_diverse_families"`
	Candidates             []ComparisonRuntime `json:"candidates"`
	Repo                   string              `json:"repo"`
	Subdir                 string              `json:"subdir"`
	BaseSHA                string              `json:"base_sha"`
}

type ComparisonResolution struct {
	WinnerCandidateID string `json:"winner_candidate_id"`
	Summary           string `json:"summary"`
	ResolveThreads    *bool  `json:"resolve_threads"`
}

// Bridge and multi-provider drivers can host a model from another family.
func comparisonFamily(driver, name string) string {
	name = strings.ToLower(name)
	switch {
	case strings.Contains(name, "claude"), strings.HasPrefix(name, "opus"), strings.HasPrefix(name, "sonnet"), strings.HasPrefix(name, "haiku"):
		return "anthropic"
	case strings.Contains(name, "gemini"), strings.Contains(name, "gemma"):
		return "google"
	case strings.Contains(name, "gpt"), strings.Contains(name, "codex"), strings.HasPrefix(name, "o3"), strings.HasPrefix(name, "o4"):
		return "openai"
	}
	if provider, _, ok := strings.Cut(name, "/"); ok {
		return provider
	}
	switch driver {
	case "claude":
		return "anthropic"
	case "agy":
		return "google"
	case "codex":
		return "openai"
	}
	return driver
}

func (o *Orchestrator) CompareWorkers(ctx context.Context, projectID, parentID string, req ComparisonRequest) (*model.WorkerComparison, error) {
	if o.comparisonDB == nil {
		return nil, errors.New("comparison storage unavailable")
	}
	if req.Mode != "" && req.Mode != model.AccessReadOnly {
		return nil, fmt.Errorf("%w: only read_only comparisons are supported", model.ErrComparisonInvalid)
	}
	if strings.TrimSpace(req.Prompt) == "" {
		return nil, fmt.Errorf("%w: prompt cannot be empty", model.ErrComparisonInvalid)
	}
	if len(req.Candidates) < 2 || len(req.Candidates) > 4 {
		return nil, fmt.Errorf("%w: provide 2 to 4 candidates", model.ErrComparisonInvalid)
	}
	title := strings.TrimSpace(req.Title)
	if title == "" {
		title = "Worker comparison"
	}
	if utf8.RuneCountInString(title) > 160 {
		return nil, fmt.Errorf("%w: comparison title exceeds 160 characters", model.ErrComparisonInvalid)
	}
	project, err := o.availableProject(projectID)
	if err != nil {
		return nil, err
	}
	// Web comparisons belong to the default Coordinator and do not inherit
	// routing from an unrelated turn it may currently be processing.
	web := parentID == ""
	if web {
		parent, err := o.store.GetCoordinatorThread(projectID)
		if err != nil {
			return nil, err
		}
		if parent == nil {
			return nil, ErrThreadNotFound
		}
		parentID = parent.ID
	}
	repo, err := o.selectWorkerRepo(projectID, req.Repo)
	if err != nil {
		return nil, err
	}
	if err := verifyWorkerRepo(repo.Path); err != nil {
		return nil, err
	}
	subdir := strings.TrimSpace(req.Subdir)
	dir, err := workerDirectory(repo.Path, subdir)
	if err != nil {
		return nil, err
	}
	base := worktree.CurrentCommit(dir)
	if req.BaseSHA != "" && !strings.EqualFold(req.BaseSHA, base) {
		return nil, fmt.Errorf("%w: base_sha must match the shared checkout HEAD", model.ErrComparisonInvalid)
	}
	g := model.WorkerComparison{ProjectID: projectID, ParentThreadID: parentID, Title: title, Prompt: req.Prompt, RepoID: repo.ID, Subdir: subdir, BaseSHA: base, Blind: web}
	if req.Blind != nil {
		g.Blind = *req.Blind
	}
	seen := map[ComparisonRuntime]bool{}
	families := map[string]bool{}
	workers := make([]model.Thread, len(req.Candidates))
	for i, r := range req.Candidates {
		r.Driver, r.Model = strings.TrimSpace(r.Driver), strings.TrimSpace(r.Model)
		if r.Driver == "" || r.Model == "" {
			return nil, fmt.Errorf("%w: candidate %d requires driver and model", model.ErrComparisonInvalid, i+1)
		}
		if req.StrictSandbox && driverReadOnlyHardness(r.Driver) != "strict" {
			return nil, fmt.Errorf("%w: %s does not support strict_sandbox", model.ErrComparisonInvalid, r.Driver)
		}
		bridgeID, err := o.workerBridge(project, strings.TrimSpace(r.Bridge))
		if err != nil {
			return nil, err
		}
		placement := WorkerPlacement{AccessMode: model.AccessReadOnly, PinRuntime: true, BaseSHA: base, BridgeID: bridgeID, Effort: r.Effort, EffortSet: true}
		w, err := o.prepareWorker(project, repo, "thr_", title, g.Prompt, "shared", r.Driver, &r.Model, parentID, placement, true)
		if err != nil {
			return nil, fmt.Errorf("candidate %d: %w", i+1, err)
		}
		w.Workdir, w.BaseSHA = dir, base
		if bridgeID != "" {
			b, err := o.bridgeDB.GetBridge(bridgeID)
			if err != nil {
				return nil, err
			}
			if b == nil || b.Status != "online" || o.standalone || o.detachedStore == nil || o.bridges == nil || o.bridges.Session(bridgeID) == nil {
				return nil, fmt.Errorf("%w: comparison requires an online Agent Bridge", model.ErrComparisonInvalid)
			}
			if b.Mode == "runner" && !bridge.LocalWorkspace(*w) {
				if _, err := bridge.SharedReadOnlyBranch(ctx, *w); err != nil {
					return nil, fmt.Errorf("%w: %w", model.ErrComparisonInvalid, err)
				}
			}
		}
		key := ComparisonRuntime{Driver: w.Driver, Model: w.Model, Effort: w.Effort, Bridge: w.BridgeID}
		if seen[key] {
			return nil, fmt.Errorf("%w: duplicate comparison runtime", model.ErrComparisonInvalid)
		}
		seen[key] = true
		family := comparisonFamily(w.Driver, w.Model)
		if req.RequireDiverseFamilies && families[family] {
			return nil, fmt.Errorf("%w: require_diverse_families requires distinct model families (repeated %s)", model.ErrComparisonInvalid, family)
		}
		families[family] = true
		workers[i] = *w
	}
	if g.Blind {
		rand.Shuffle(len(workers), func(i, j int) { workers[i], workers[j] = workers[j], workers[i] })
	}
	g.Snapshot.Context, err = o.BuildTurnSnapshot(*project, workers[0], req.Prompt)
	if err != nil {
		return nil, err
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if _, err = o.availableProjectLocked(projectID); err != nil {
		return nil, err
	}
	if owner := o.threads[parentID]; owner != nil && owner.settling != nil {
		return nil, model.ErrCoordinatorInUse
	}
	author, err := o.coordinatorTitle(parentID)
	if err != nil {
		return nil, err
	}
	if !web {
		g.Snapshot.Origin = o.activeDeliveryLocked(parentID)
		g.Snapshot.Cause = o.activeCauseLocked(parentID)
	}
	if g.Snapshot.Cause == nil {
		g.Snapshot.Cause = model.NewRoutingCause()
	}
	for i := range workers {
		workers[i].Title = fmt.Sprintf("%s · Candidate %c", truncate(title, 145), 'A'+i)
	}
	group, err := o.comparisonDB.CreateComparison(g, workers)
	if err != nil {
		return nil, err
	}
	o.publishComparison(*group)
	for i := range workers {
		w := &workers[i]
		o.bus.Publish("thread.created", map[string]any{"project_id": projectID, "thread": *w})
		state := o.stateLocked(w.ID)
		input := turnInput{senderRole: "coordinator", authorLabel: author, prompt: g.Prompt, origin: g.Snapshot.Origin, cause: g.Snapshot.Cause}
		if err := o.startLocked(w, state, input); err != nil {
			o.pruneLocked(w.ID, state)
			o.failComparisonStartLocked(*w, err)
		}
	}
	return o.GetComparison(projectID, group.ID, false)
}

func (o *Orchestrator) failComparisonStartLocked(w model.Thread, cause error) {
	status, note := "error", cause.Error()
	updated, err := o.store.UpdateThread(w.ID, model.ThreadPatch{Status: &status, LastSummary: &note})
	logTurnError(w.ID, "mark comparison start failure", err)
	if updated != nil {
		o.publishThread(updated)
	}
	o.finishComparisonLocked(w, status)
}

// A rejected or expired offer has no assistant message and never reaches
// finishLocked. Capacity waits and restart replay still use the normal queue.
func (o *Orchestrator) endComparisonOfferLocked(bt *bridgeTurn, cause error) bool {
	t := bt.thread
	if o.closed || o.comparisonDB == nil || !t.ReadOnly() || !t.PinRuntime || errors.Is(cause, errBridgeCapacity) || bt.session == nil && bt.turn.reason == "" {
		return false
	}
	g, err := o.comparisonDB.ComparisonForThread(t.ID)
	if err != nil || g == nil || g.Status != "running" {
		return false
	}
	for _, id := range bt.turn.input.queueIDs {
		_, err := o.store.DeleteQueuedTurn(t.ID, id)
		logTurnError(t.ID, "remove comparison offer", err)
	}
	if bt.turn.reason != "" {
		o.finishComparisonLocked(t, "cancelled")
	} else {
		o.failComparisonStartLocked(t, cause)
	}
	o.releaseReservedTurnLocked(&t, bt.state, bt.turn, false)
	return true
}

// An empty frozen context is meaningful. Never rebuild it from live memory,
// or use a later parent message to choose a different language hint.
func (o *Orchestrator) turnSnapshot(project model.Project, t model.Thread, in turnInput) (intent, snapshot string, err error) {
	if o.comparisonDB != nil && t.PinRuntime && t.ReadOnly() {
		group, e := o.comparisonDB.ComparisonForThread(t.ID)
		if e != nil {
			return "", "", e
		}
		if group != nil && group.Status == "running" {
			if in.externalReadOnly() {
				return group.Prompt, "", nil
			}
			return group.Prompt, group.Snapshot.Context, nil
		}
	}
	intent, err = o.latestUserIntent(t)
	if err != nil || in.scheduledKind() == model.ScheduledBrief || in.externalReadOnly() {
		return intent, "", err
	}
	query := intent
	if in.senderRole == "coordinator" && in.prompt != "" {
		query = in.prompt
	}
	snapshot, err = o.BuildTurnSnapshot(project, t, query)
	return
}

func (o *Orchestrator) BlindComparisonLabels(projectID, threadID string) (map[string]string, error) {
	if o.comparisonDB == nil {
		return nil, nil
	}
	return o.comparisonDB.BlindComparisonLabels(projectID, threadID)
}

func (o *Orchestrator) blindWorkers(projectID string) (map[string]bool, error) {
	ids, err := o.BlindComparisonLabels(projectID, "")
	if err != nil {
		return nil, err
	}
	hidden := make(map[string]bool, len(ids))
	for id := range ids {
		hidden[id] = true
	}
	return hidden, nil
}

func maskWorkerRuntime(summary map[string]any) {
	for _, key := range []string{"driver", "model", "effort", "runtime_notice"} {
		delete(summary, key)
	}
}

func comparisonView(g model.WorkerComparison, metadata bool) model.WorkerComparison {
	g.Snapshot = model.ComparisonSnapshot{}
	g.Candidates = slices.Clone(g.Candidates)
	if metadata {
		g.Prompt, g.ResolutionSummary = "", ""
	}
	for i := range g.Candidates {
		c := &g.Candidates[i]
		if metadata {
			c.RawOutput = nil
		}
		if !g.Blind || g.RevealedAt != "" {
			c.Bridge = c.BridgeID
			if c.Bridge == "" {
				c.Bridge = "local"
			}
		} else {
			c.Driver, c.Model, c.Effort, c.BridgeID, c.Bridge = "", "", "", "", ""
			if n := c.RuntimeNotice; n != nil {
				// A free-form error may identify the runtime.
				reason := "runtime_notice"
				if n.Reason == "pinned" || n.Reason == "quota_exhausted" {
					reason = n.Reason
				}
				if n.WorkspaceChanged {
					reason = "workspace_changed"
				}
				c.RuntimeNotice = &model.ComparisonNotice{Reason: reason, WorkspaceChanged: n.WorkspaceChanged}
			}
		}
	}
	return g
}

func (o *Orchestrator) publishComparison(g model.WorkerComparison) {
	o.bus.Publish("comparison.updated", map[string]any{"project_id": g.ProjectID, "comparison": comparisonView(g, true)})
}

func (o *Orchestrator) GetComparison(projectID, id string, outputs bool) (*model.WorkerComparison, error) {
	if o.comparisonDB == nil {
		return nil, model.ErrComparisonNotFound
	}
	g, err := o.comparisonDB.GetComparison(id, outputs)
	if err != nil {
		return nil, err
	}
	if projectID != "" && projectID != g.ProjectID {
		return nil, model.ErrComparisonNotFound
	}
	view := comparisonView(*g, false)
	return &view, nil
}

func (o *Orchestrator) ListComparisons(projectID string) ([]model.WorkerComparison, error) {
	if _, err := o.availableProject(projectID); err != nil {
		return nil, err
	}
	if o.comparisonDB == nil {
		return nil, model.ErrComparisonNotFound
	}
	groups, err := o.comparisonDB.ListComparisons(projectID, false)
	for i, g := range groups {
		groups[i] = comparisonView(g, true)
	}
	return groups, err
}

func (o *Orchestrator) RevealComparison(id string) (*model.WorkerComparison, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.comparisonDB == nil {
		return nil, model.ErrComparisonNotFound
	}
	g, err := o.comparisonDB.RevealComparison(id)
	if err != nil {
		return nil, err
	}
	o.publishComparison(*g)
	for _, c := range g.Candidates {
		t, err := o.store.GetThread(c.ThreadID)
		logTurnError(c.ThreadID, "reload revealed comparison worker", err)
		if t != nil {
			o.publishThreadWithRunningStateLocked(t)
		}
	}
	return o.GetComparison("", id, true)
}

func (o *Orchestrator) ResolveComparison(projectID, id string, req ComparisonResolution) (*model.WorkerComparison, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	g, err := o.GetComparison(projectID, id, false)
	if err != nil {
		return nil, err
	}
	resolve := req.ResolveThreads == nil || *req.ResolveThreads
	if resolve {
		for _, c := range g.Candidates {
			if s := o.threads[c.ThreadID]; s != nil && (s.active != nil || s.settling != nil || s.deleting) {
				return nil, model.ErrComparisonState
			}
		}
	}
	g, err = o.comparisonDB.ResolveComparison(id, req.WinnerCandidateID, req.Summary, resolve)
	if err != nil {
		return nil, err
	}
	if resolve {
		for _, c := range g.Candidates {
			t, err := o.store.GetThread(c.ThreadID)
			logTurnError(c.ThreadID, "reload resolved comparison worker", err)
			if t != nil {
				o.publishThread(t)
			}
		}
	}
	o.publishComparison(*g)
	view := comparisonView(*g, false)
	return &view, nil
}

func (o *Orchestrator) CancelComparison(id string) (*model.WorkerComparison, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	before, err := o.GetComparison("", id, false)
	if err != nil {
		return nil, err
	}
	g, err := o.comparisonDB.CancelComparison(id)
	if err != nil {
		return nil, err
	}
	for _, c := range before.Candidates {
		if c.Status != "running" {
			continue
		}
		delete(o.bridgeWaiting, c.ThreadID)
		if s := o.threads[c.ThreadID]; s != nil {
			err = errors.Join(err, o.cancelLocked(s, "stop"))
		}
	}
	o.publishComparison(*g)
	view := comparisonView(*g, false)
	return &view, err
}

func comparisonReport(group model.WorkerComparison) string {
	g := comparisonView(group, true)
	var body strings.Builder
	fmt.Fprintf(&body, "[Comparison ready] comparison_id=%s\n", g.ID)
	for _, c := range g.Candidates {
		label := c.BlindLabel
		if c.Driver != "" {
			label += fmt.Sprintf(" (%s %s, effort=%q, bridge=%s)", c.Driver, c.Model, c.Effort, c.Bridge)
		}
		fmt.Fprintf(&body, "%s %s: %s input_tokens=%d output_tokens=%d cache_read_tokens=%d cache_creation_tokens=%d cost_usd=%g worked_ms=%d", label, c.ID, c.Status, c.InputTokens, c.OutputTokens, c.CacheReadTokens, c.CacheCreationTokens, c.CostUSD, c.WorkedMS)
		if n := c.RuntimeNotice; n != nil && n.WorkspaceChanged {
			body.WriteString(" workspace_changed")
		}
		body.WriteByte('\n')
	}
	fmt.Fprintf(&body, "Call get_comparison(comparison_id=%q) for verbatim outputs.", g.ID)
	return body.String()
}

func (o *Orchestrator) workerComparison(t model.Thread) (*model.WorkerComparison, error) {
	if o.comparisonDB == nil || !t.PinRuntime || !t.ReadOnly() {
		return nil, nil
	}
	return o.comparisonDB.ComparisonForThread(t.ID)
}

func (o *Orchestrator) finishComparisonLocked(t model.Thread, status string) {
	g, err := o.workerComparison(t)
	if err == nil && g != nil && g.Status == "running" {
		err = o.settleComparisonLocked(g.ID, t.ID, status)
	}
	logTurnError(t.ID, "finish comparison", err)
}

func (o *Orchestrator) settleComparisonLocked(id, threadID, status string) error {
	changed, err := o.comparisonDB.FinishComparisonCandidate(id, threadID, status, comparisonReport)
	if err != nil || changed == nil {
		return err
	}
	o.publishComparison(*changed)
	if changed.Status == "ready" {
		return o.drainCoordinatorLocked(changed.ProjectID)
	}
	return nil
}

func comparisonStatus(status string) string {
	switch status {
	case "done", "resolved":
		return "done"
	case "interrupted", "cancelled":
		return "cancelled"
	default:
		return "error"
	}
}

// Reattachment runs first. Only orphaned turns are reconciled here. The
// regular outbox replay below delivers both new and previously staged reports.
func (o *Orchestrator) recoverComparisonsLocked(projectID string) error {
	if o.comparisonDB == nil || o.standalone {
		return nil
	}
	groups, err := o.comparisonDB.ListComparisons(projectID, true)
	if err != nil {
		return err
	}
	for _, g := range groups {
		for _, c := range g.Candidates {
			if c.Status != "running" {
				continue
			}
			if s := o.threads[c.ThreadID]; s != nil && s.active != nil {
				continue
			}
			t, err := o.store.GetThread(c.ThreadID)
			if err != nil {
				return err
			}
			if t == nil || t.PendingRequest != nil {
				continue
			}
			if t.BridgeID != "" {
				queued, err := o.store.PeekNextQueuedTurn(t.ID)
				if err != nil {
					return err
				}
				if queued != nil {
					state := o.stateLocked(t.ID)
					if _, err := o.startNextLocked(t, state, nil); err != nil {
						o.failComparisonStartLocked(*t, err)
					}
					continue
				}
			}
			status := t.Status
			messages, err := o.store.ListMessagesSummary(c.ThreadID, 1)
			if err != nil {
				return err
			}
			if len(messages) > 0 && messages[0].Role == "assistant" {
				status = messages[0].Status
			}
			updated, err := o.comparisonDB.FinishComparisonCandidate(g.ID, t.ID, comparisonStatus(status), comparisonReport)
			if err != nil {
				return err
			}
			if updated != nil {
				o.publishComparison(*updated)
			}
		}
		updated, err := o.comparisonDB.FinishComparisonCandidate(g.ID, "", "", comparisonReport)
		if err != nil {
			return err
		}
		if updated != nil {
			o.publishComparison(*updated)
		}
	}
	return nil
}
