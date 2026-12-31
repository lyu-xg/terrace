package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"github.com/lyu-xg/terrace/internal/config"
	"github.com/lyu-xg/terrace/internal/model"
	"github.com/lyu-xg/terrace/internal/orchestrator"
	"github.com/lyu-xg/terrace/internal/worktree"
)

type threadView struct {
	model.Thread
	IsRunning   bool    `json:"is_running"`
	CurrentTool *string `json:"current_tool"`
	LivePreview string  `json:"live_preview"`
}

func sanitizeThreadContext(t *model.Thread) {
	if t != nil {
		t.SanitizeContext()
	}
}

func (s *Server) threadView(t model.Thread) threadView {
	sanitizeThreadContext(&t)
	view := threadView{Thread: t}
	activity := s.orch.WorkerActivity(t.ID)
	view.IsRunning, _ = activity["is_running"].(bool)
	view.LivePreview, _ = activity["live_preview"].(string)
	if tool, ok := activity["current_tool"].(string); ok {
		view.CurrentTool = &tool
	}
	return view
}

func (s *Server) listThreads(_ http.ResponseWriter, r *http.Request) (any, error) {
	if _, err := s.project(r); err != nil {
		return nil, err
	}
	threads, err := s.store.ListThreads(projectID(r))
	if err == nil {
		err = s.maskThreadList(projectID(r), threads)
	}
	for i := range threads {
		sanitizeThreadContext(&threads[i])
	}
	return response{"threads": threads}, err
}

func (s *Server) listRecentThreads(_ http.ResponseWriter, r *http.Request) (any, error) {
	params := r.URL.Query()
	resolved := params.Get("include_resolved")
	if resolved != "" && resolved != "0" && resolved != "1" {
		return nil, badRequest("include_resolved must be 0 or 1")
	}
	limit := 15
	if raw := params.Get("limit"); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 1 || parsed > 100 {
			return nil, badRequest("Recent threads limit must be between 1 and 100")
		}
		limit = parsed
	}
	excludeProjectID := strings.TrimSpace(params.Get("exclude_project_id"))
	threads, err := s.store.ListRecentThreads(excludeProjectID, resolved == "1", limit)
	if err == nil {
		labels, e := s.orch.BlindComparisonLabels("", "")
		if e != nil {
			return nil, e
		}
		maskRecent(threads, labels)
	}
	return response{"threads": threads}, err
}

func (s *Server) createCoordinator(w http.ResponseWriter, r *http.Request) (any, error) {
	var body struct {
		Title string `json:"title"`
	}
	if err := decodeBody(w, r, &body, jsonLimit, false); err != nil {
		return nil, err
	}
	title := strings.TrimSpace(body.Title)
	if title == "" || utf8.RuneCountInString(title) > 160 {
		return nil, badRequest("Coordinator title must contain 1 to 160 characters")
	}
	thread, err := s.orch.CreateCoordinator(projectID(r), title)
	return response{"thread": thread}, err
}

func (s *Server) createThread(w http.ResponseWriter, r *http.Request) (any, error) {
	p, err := s.project(r)
	if err != nil {
		return nil, err
	}
	var body struct {
		Title         string  `json:"title"`
		Brief         string  `json:"brief"`
		WorkspaceMode string  `json:"workspace_mode"`
		Driver        string  `json:"driver"`
		Model         *string `json:"model"`
		Effort        *string `json:"effort"`
		AutoStart     *bool   `json:"auto_start"`
		Repo          string  `json:"repo"`
		Subdir        string  `json:"subdir"`
		BaseBranch    string  `json:"base_branch"`
		BaseSHA       string  `json:"base_sha"`
		AccessMode    string  `json:"access_mode"`
		PinRuntime    bool    `json:"pin_runtime"`
		ReuseExisting bool    `json:"reuse_existing"`
		BridgeID      string  `json:"bridge_id"`
	}
	if err := decodeBody(w, r, &body, jsonLimit, false); err != nil {
		return nil, err
	}
	body.Title = strings.TrimSpace(body.Title)
	if body.Title == "" || utf8.RuneCountInString(body.Title) > 160 {
		return nil, badRequest("Thread title must contain 1 to 160 characters")
	}
	if body.BridgeID != "" {
		if _, err := s.bridgeActor(r); err != nil {
			return nil, err
		}
		if body.ReuseExisting {
			return nil, badRequest("Cannot reuse a worker when assigning a bridge")
		}
	}
	if body.ReuseExisting {
		unlock := s.lockProjectThreads(p.ID)
		defer unlock()
		threads, err := s.store.ListThreads(p.ID)
		if err != nil {
			return nil, err
		}
		if existing := findReusableThreadByTitle(threads, body.Title); existing != nil {
			if body.AccessMode != "" && body.AccessMode != existing.AccessMode ||
				body.PinRuntime && !existing.PinRuntime ||
				body.BaseSHA != "" && (existing.WorkspaceMode != "worktree" || !strings.EqualFold(body.BaseSHA, existing.BaseSHA)) {
				return nil, badRequest("Existing worker does not match the requested access mode, runtime pin or starting commit")
			}
			sanitizeThreadContext(existing)
			return s.browserThreadData(existing.ID, response{"thread": existing, "reused": true})
		}
	}
	if body.Driver = strings.TrimSpace(body.Driver); body.Driver == "" {
		body.Driver = p.WorkerDriver
	}
	// SpawnWorker checks the effective runner's advertised runtime.
	local := body.BridgeID == "" && !p.ExecPolicy.RequiresBridge()
	if local {
		if err := s.validateDriver(body.Driver); err != nil {
			return nil, err
		}
	}
	var effort string
	var effortSet bool
	if body.Effort != nil {
		effort = strings.ToLower(strings.TrimSpace(*body.Effort))
		effortSet = true
		if local && body.Model != nil {
			if !s.cfg.IsValidModelEffort(body.Driver, *body.Model, effort) {
				return nil, orchestrator.ErrInvalidEffort
			}
		} else if local && !config.IsValidEffort(body.Driver, effort) {
			return nil, orchestrator.ErrInvalidEffort
		}
	}
	thread, err := s.orch.SpawnWorker(r.Context(), p.ID, body.Title, body.Brief, body.WorkspaceMode, body.Driver, body.Model, "", defaultBool(body.AutoStart), orchestrator.WorkerPlacement{
		BridgeID: body.BridgeID, Repo: body.Repo, Subdir: body.Subdir, BaseBranch: body.BaseBranch,
		AccessMode: body.AccessMode, BaseSHA: body.BaseSHA, PinRuntime: body.PinRuntime, Effort: effort, EffortSet: effortSet,
	})
	var preparation *worktree.PreparationError
	if errors.As(err, &preparation) {
		fields := response{"code": "worktree_preparation_failed", "step": preparation.Step}
		if preparation.Path != "" {
			fields["path"] = preparation.Path
		}
		return nil, &apiError{status: http.StatusConflict, detail: err.Error(), fields: fields}
	}
	return response{"thread": thread}, err
}

func (s *Server) lockProjectThreads(projectID string) func() {
	s.threadMu.Lock()
	if s.projectThreadMu == nil {
		s.projectThreadMu = make(map[string]*sync.Mutex)
	}
	mu := s.projectThreadMu[projectID]
	if mu == nil {
		mu = &sync.Mutex{}
		s.projectThreadMu[projectID] = mu
	}
	s.threadMu.Unlock()
	mu.Lock()
	return mu.Unlock
}

func findReusableThreadByTitle(threads []model.Thread, title string) *model.Thread {
	var fallback *model.Thread
	for i := range threads {
		t := &threads[i]
		if t.Role == "coordinator" || t.Title != title || t.WorktreeCleaned {
			continue
		}
		if t.Status != "resolved" {
			return t
		}
		if fallback == nil {
			fallback = t
		}
	}
	return fallback
}

const (
	defaultThreadMessageLimit = 40
	maxThreadMessageLimit     = 200
)

func parseThreadMessageLimit(r *http.Request) int {
	limit := defaultThreadMessageLimit
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		if parsed, parseErr := strconv.Atoi(raw); parseErr == nil && parsed > 0 {
			limit = min(parsed, maxThreadMessageLimit)
		}
	}
	return limit
}

func (s *Server) getThread(_ http.ResponseWriter, r *http.Request) (any, error) {
	t, err := s.thread(r)
	if err != nil {
		return nil, err
	}
	limit := parseThreadMessageLimit(r)
	includeToolCalls := r.URL.Query().Get("include_tool_calls") == "1"
	messages, err := s.orch.ListThreadMessages(t.ID, limit+1, includeToolCalls)
	if err != nil {
		return nil, err
	}
	previous := ""
	if len(messages) > limit {
		previous, messages = messages[0].ID, messages[1:]
	}
	queue, err := s.orch.ListQueuePublic(t.ID)
	if err != nil {
		return nil, err
	}
	choices, err := s.store.ListThreadChoices(t.ID)
	if err != nil {
		return nil, err
	}
	approvals, err := s.store.ListThreadApprovals(t.ID)
	if err != nil {
		return nil, err
	}
	result := response{
		"thread":              s.threadView(*t),
		"messages":            messages,
		"previous_message_id": previous,
		"has_more":            previous != "",
		"queue":               queue,
		"approvals":           append([]model.Approval{}, approvals...),
		"choices":             append([]model.ThreadRequest{}, choices...),
	}
	if origin := r.URL.Query().Get("peer_origin"); origin != "" {
		result["pending_peer_exchanges"], err = s.orch.PendingPeerCount(t.ID, origin)
		if err != nil {
			return nil, err
		}
	}
	if id := r.URL.Query().Get("message_id"); id != "" && !slices.ContainsFunc(messages, func(m model.Message) bool {
		return m.ID == id
	}) {
		result["earlier_messages"], err = s.store.ListMessageContext(t.ID, id, includeToolCalls)
	}
	return result, err
}

func (s *Server) listThreadMessages(_ http.ResponseWriter, r *http.Request) (any, error) {
	t, err := s.thread(r)
	if err != nil {
		return nil, err
	}
	return s.messagePage(r, t.ID)
}

func (s *Server) messagePage(r *http.Request, id string) (any, error) {
	var err error
	limit := parseThreadMessageLimit(r)
	includeToolCalls := r.URL.Query().Get("include_tool_calls") == "1"
	before := strings.TrimSpace(r.URL.Query().Get("before"))
	var messages []model.Message
	if before != "" {
		messages, err = s.orch.ListThreadMessagesBefore(id, before, limit+1, includeToolCalls)
	} else {
		messages, err = s.orch.ListThreadMessages(id, limit+1, includeToolCalls)
	}
	if err != nil {
		return nil, err
	}
	previous := ""
	if len(messages) > limit {
		previous, messages = messages[0].ID, messages[1:]
	}
	return response{
		"thread_id":           id,
		"messages":            messages,
		"previous_message_id": previous,
		"has_more":            previous != "",
	}, nil
}

func (s *Server) markThreadRead(w http.ResponseWriter, r *http.Request) (any, error) {
	var body struct {
		MessageID *string `json:"message_id"`
		Force     bool    `json:"force"`
	}
	if err := decodeBody(w, r, &body, jsonLimit, true); err != nil {
		return nil, err
	}
	thread, err := s.orch.MarkThreadRead(threadID(r), body.MessageID, body.Force)
	thread, err = require(thread, err, "Thread not found")
	sanitizeThreadContext(thread)
	return response{"thread": thread}, err
}

func (s *Server) patchThread(w http.ResponseWriter, r *http.Request) (any, error) {
	var body struct {
		Handle  json.RawMessage `json:"handle"`
		Charter json.RawMessage `json:"charter"`
		Title   *string         `json:"title"`
		Driver  *string         `json:"driver"`
		Model   *string         `json:"model"`
		Effort  *string         `json:"effort"`
		Status  *string         `json:"status"`
	}
	if err := decodeBody(w, r, &body, jsonLimit, false); err != nil {
		return nil, err
	}
	if body.Driver != nil {
		*body.Driver = strings.TrimSpace(*body.Driver)
		if remote, err := s.orch.ThreadBridge(threadID(r)); err != nil {
			return nil, err
		} else if remote == nil {
			if err := s.validateDriver(*body.Driver); err != nil {
				return nil, err
			}
		}
	}
	var handle *string
	if body.Handle != nil {
		if err := json.Unmarshal(body.Handle, &handle); err != nil || handle == nil {
			return nil, badRequest("handle must be a string")
		}
	}
	var charter *string
	if body.Charter != nil {
		if err := json.Unmarshal(body.Charter, &charter); err != nil || charter == nil {
			return nil, badRequest("charter must be a string")
		}
	}
	t, err := s.orch.PatchThreadSettings(threadID(r), model.ThreadPatch{
		Charter: charter, Handle: handle, Title: body.Title, Driver: body.Driver, Model: body.Model, Effort: body.Effort, Status: body.Status,
	})
	t, err = require(t, err, "Thread not found")
	sanitizeThreadContext(t)
	return response{"thread": t}, err
}

func (s *Server) sendMessage(w http.ResponseWriter, r *http.Request) (any, error) {
	t, err := s.thread(r)
	if err != nil {
		return nil, err
	}
	var body struct {
		Content       string          `json:"content"`
		Driver        string          `json:"driver"`
		Model         *string         `json:"model"`
		Effort        *string         `json:"effort"`
		AttachmentIDs []string        `json:"attachment_ids"`
		Mode          string          `json:"mode"`
		RequestID     *string         `json:"request_id"`
		ReplyTo       *model.ReplyRef `json:"reply_to"`
	}
	body.Mode = "auto"
	if err := decodeBody(w, r, &body, jsonLimit, false); err != nil {
		return nil, err
	}
	if body.Mode != "auto" && body.Mode != "queue" && body.Mode != "steer" {
		return nil, badRequest("Invalid message mode")
	}
	if body.Model != nil && body.Driver == "" {
		body.Driver = t.Driver
	}
	workerModel := value(body.Model)
	remote, err := s.orch.ThreadBridge(t.ID)
	if err != nil {
		return nil, err
	}
	if body.Driver != "" {
		if remote == nil {
			if err := s.validateDriver(body.Driver); err != nil {
				return nil, err
			}
		}
		if body.Model == nil {
			workerModel = t.Model
			if body.Driver != t.Driver {
				if remote == nil {
					workerModel = s.cfg.DefaultModelForDriver(body.Driver)
				} else {
					workerModel = ""
				}
			}
		}
	}
	var effort *string
	if body.Effort != nil {
		normalized := strings.ToLower(strings.TrimSpace(*body.Effort))
		targetDriver := t.Driver
		targetModel := t.Model
		if body.Driver != "" {
			targetDriver = body.Driver
			targetModel = workerModel
		}
		if remote == nil && !s.cfg.IsValidModelEffort(targetDriver, targetModel, normalized) {
			return nil, orchestrator.ErrInvalidEffort
		}
		effort = &normalized
	}
	attachments, err := s.store.GetAttachmentsByIDs(t.ProjectID, body.AttachmentIDs)
	if err != nil {
		return nil, err
	}
	if len(attachments) != len(body.AttachmentIDs) {
		return nil, conflict("A message attachment is no longer available")
	}
	content := strings.TrimSpace(body.Content)
	if content == "" && len(attachments) == 0 {
		return nil, badRequest("Message text or at least one attachment is required")
	}
	replyTo, err := s.resolveReplyTo(t.ID, body.ReplyTo)
	if err != nil {
		return nil, err
	}
	user, _ := s.auth.identity(r)
	actor, _ := s.approvalActor(r)
	result, err := s.orch.SubmitUserMessageWithOptions(r.Context(), t.ID, orchestrator.UserMessageOptions{
		SSOSubject:  actor.Subject,
		Prompt:      content,
		AuthorLabel: user,
		Attachments: attachments,
		Driver:      body.Driver,
		Model:       workerModel,
		Effort:      effort,
		Mode:        body.Mode,
		RequestID:   body.RequestID,
		ReplyTo:     replyTo,
	})
	if err == nil {
		// Older servers treat every POST /cancel as unconditional.
		result["conditional_cancel"] = true
	}
	return result, err
}

func (s *Server) resolveThread(w http.ResponseWriter, r *http.Request) (any, error) {
	var body struct {
		CleanupWorktree bool `json:"cleanup_worktree"`
	}
	if err := decodeBody(w, r, &body, jsonLimit, true); err != nil {
		return nil, err
	}
	thread, cleanup, err := s.orch.ResolveUserThread(r.Context(), threadID(r), body.CleanupWorktree)
	if err != nil {
		return nil, err
	}
	if thread == nil {
		return nil, badRequest("Cannot resolve thread (not found or default coordinator)")
	}
	sanitizeThreadContext(thread)
	result := response{"thread": thread}
	if cleanup != nil {
		result["cleanup"] = cleanup
	}
	return result, nil
}

func (s *Server) resolveDone(_ http.ResponseWriter, r *http.Request) (any, error) {
	threads, err := s.orch.ResolveDone(projectID(r))
	if err == nil {
		err = s.maskThreadList(projectID(r), threads)
	}
	for i := range threads {
		sanitizeThreadContext(&threads[i])
	}
	return response{"threads": threads}, err
}

func (s *Server) dismissRequest(_ http.ResponseWriter, r *http.Request) (any, error) {
	id := threadID(r)
	thread, err := s.orch.DismissRequest(r.Context(), id, r.PathValue("request_id"))
	if err != nil {
		return nil, err
	}
	sanitizeThreadContext(thread)
	queue, err := s.orch.ListQueuePublic(id)
	if err != nil {
		return nil, err
	}
	return response{"thread": thread, "queue": queue}, nil
}

func (s *Server) getThreadMessage(_ http.ResponseWriter, r *http.Request) (any, error) {
	thread, err := s.thread(r)
	if err != nil {
		return nil, err
	}
	id := r.PathValue("message_id")
	message := s.orch.LiveMessage(thread.ID)
	if message == nil || message.ID != id {
		message, err = s.store.GetThreadMessage(thread.ID, id)
	}
	message, err = require(message, err, "Message not found")
	return response{"message": message}, err
}

func (s *Server) getThreadToolCalls(_ http.ResponseWriter, r *http.Request) (any, error) {
	thread, err := s.thread(r)
	if err != nil {
		return nil, err
	}
	id := r.PathValue("message_id")
	tools, err := s.store.GetThreadToolCalls(thread.ID, id)
	if err != nil {
		return nil, err
	}
	if tools == nil {
		return nil, notFound("Message not found")
	}
	return response{"message_id": id, "thread_id": thread.ID, "tool_calls_count": model.ToolCallCount(tools), "tool_calls": tools}, nil
}

func (s *Server) listQueue(_ http.ResponseWriter, r *http.Request) (any, error) {
	if _, err := s.thread(r); err != nil {
		return nil, err
	}
	items, err := s.orch.ListQueuePublic(threadID(r))
	return response{"queue": items}, err
}

func (s *Server) updateQueue(w http.ResponseWriter, r *http.Request) (any, error) {
	var body struct {
		Content string `json:"content"`
	}
	if err := decodeBody(w, r, &body, jsonLimit, false); err != nil {
		return nil, err
	}
	return s.orch.UpdateQueuedItem(r.Context(), threadID(r), r.PathValue("queue_id"), body.Content)
}

func (s *Server) deleteQueue(_ http.ResponseWriter, r *http.Request) (any, error) {
	return s.orch.DeleteQueuedItem(r.Context(), threadID(r), r.PathValue("queue_id"))
}

func (s *Server) steerQueue(_ http.ResponseWriter, r *http.Request) (any, error) {
	return s.orch.PromoteQueuedItemToSteer(r.Context(), threadID(r), r.PathValue("queue_id"))
}

func (s *Server) runQueue(_ http.ResponseWriter, r *http.Request) (any, error) {
	return s.orch.RunNextQueuedItem(r.Context(), threadID(r))
}

func (s *Server) cancelThread(w http.ResponseWriter, r *http.Request) (any, error) {
	var body struct {
		Expected *orchestrator.CancelExpectation `json:"expected"`
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, jsonLimit))
	if err != nil {
		return nil, err
	}
	// Legacy Stop requests send either an empty body or JSON null.
	if len(bytes.TrimSpace(raw)) != 0 && json.Unmarshal(raw, &body) != nil {
		return nil, badRequest("Invalid JSON request body")
	}
	var expected []orchestrator.CancelExpectation
	if body.Expected != nil {
		if (body.Expected.MessageID == "") == (body.Expected.QueueID == "") {
			return nil, badRequest("Expected exactly one message_id or queue_id")
		}
		expected = append(expected, *body.Expected)
	}
	ok, err := s.orch.CancelThread(r.Context(), threadID(r), expected...)
	return response{"ok": ok}, err
}

func lifecycle(update func(context.Context, string) (*model.Thread, error), missing error) endpoint {
	return func(_ http.ResponseWriter, r *http.Request) (any, error) {
		t, err := update(r.Context(), threadID(r))
		if t == nil && err == nil {
			err = missing
		}
		sanitizeThreadContext(t)
		return response{"thread": t}, err
	}
}

func (s *Server) deleteThread(_ http.ResponseWriter, r *http.Request) (any, error) {
	ok, err := s.orch.DeleteThreadAndCleanup(r.Context(), threadID(r))
	if !ok && err == nil {
		err = badRequest("Cannot delete thread (not found or default coordinator)")
	}
	return response{"ok": ok}, err
}

func (s *Server) exportThread(w http.ResponseWriter, r *http.Request) (any, error) {
	t, err := s.thread(r)
	if err != nil {
		return nil, err
	}
	project, err := s.store.GetProject(t.ProjectID)
	if err != nil {
		return nil, err
	}
	messages, err := s.store.ListMessages(t.ID, 1000)
	if err != nil {
		return nil, err
	}
	labels, err := s.orch.BlindComparisonLabels("", t.ID)
	if err != nil {
		return nil, err
	}
	if label := labels[t.ID]; label != "" {
		masked := blindThread(*t, label)
		t = &masked
		for i, m := range messages {
			messages[i] = blindMessage(m, label)
		}
	}
	name := t.ProjectID
	if project != nil {
		name = project.Name
	}
	var document strings.Builder
	role := "Worker"
	if t.Role == "coordinator" {
		role = "Coordinator"
	}
	fmt.Fprintf(&document, "# %s (%s)\n\n- **Project:** %s\n- **Runtime:** `%s:%s`\n- **Workspace:** `%s`\n",
		t.Title, role, name, t.Driver, t.Model, t.Workdir)
	if t.BranchName != "" {
		fmt.Fprintf(&document, "- **Branch:** `%s` (base `%s`)\n", t.BranchName, t.BaseBranch)
	}
	document.WriteByte('\n')
	for _, m := range messages {
		author := m.AuthorLabel
		if author == "" {
			author = m.Role
		}
		fmt.Fprintf(&document, "## %s · `%s`\n\n", author, m.CreatedAt)
		if len(m.Attachments) != 0 {
			names := make([]string, 0, len(m.Attachments))
			for _, a := range m.Attachments {
				names = append(names, "`"+a.Filename+"`")
			}
			fmt.Fprintf(&document, "Attachments: %s\n\n", strings.Join(names, ", "))
		}
		if len(m.ToolCalls) != 0 {
			fmt.Fprintf(&document, "*%d tool call(s) executed*\n\n", model.ToolCallCount(m.ToolCalls))
		}
		fmt.Fprintf(&document, "%s\n\n", m.Content)
	}
	slug := strings.Trim(strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsNumber(r) || r == '_' {
			return unicode.ToLower(r)
		}
		return '-'
	}, t.Title), "-")
	if slug == "" {
		slug = t.ID
	}
	setFileHeaders(w, "attachment", slug+".md", "text/markdown; charset=utf-8")
	fmt.Fprint(w, document.String())
	return nil, nil
}

func (s *Server) diffThread(w http.ResponseWriter, r *http.Request) (any, error) {
	if r.URL.Query().Get("stat") == "1" {
		return s.diffStatThread(w, r)
	}
	t, err := s.thread(r)
	if err != nil {
		return nil, err
	}
	dir, err := s.orch.ThreadGitDir(*t)
	if err != nil {
		return nil, err
	}
	return s.worktrees.GetDiffSummary(dir, t.BaseBranch, model.DiffOptions{MaxChars: 20000}), nil
}

func (s *Server) diffStatThread(_ http.ResponseWriter, r *http.Request) (any, error) {
	t, err := s.thread(r)
	if err != nil {
		return nil, err
	}
	dir, err := s.orch.ThreadGitDir(*t)
	if err != nil {
		return nil, err
	}
	if dir == "" {
		return model.DiffStat{
			IsGit:        false,
			Branch:       t.BranchName,
			BaseBranch:   t.BaseBranch,
			WorktreeMode: t.WorkspaceMode,
		}, nil
	}
	stat := s.worktrees.GetDiffStat(dir, t.BaseBranch)
	stat.WorktreeMode = t.WorkspaceMode
	if stat.BaseBranch == "" && t.BaseBranch != "" {
		stat.BaseBranch = t.BaseBranch
	}
	return stat, nil
}

type gitAction struct {
	CommitMessage string `json:"commit_message"`
}

func (s *Server) commitThread(w http.ResponseWriter, r *http.Request) (any, error) {
	t, err := s.thread(r)
	if err != nil {
		return nil, err
	}
	var body gitAction
	if err := decodeBody(w, r, &body, jsonLimit, true); err != nil {
		return nil, err
	}
	if body.CommitMessage == "" {
		body.CommitMessage = "WIP: " + t.Title
	}
	if t.WorkspaceMode == "worktree" && t.BranchName != "" {
		result, err := s.orch.CommitBranch(r.Context(), t.ID, body.CommitMessage)
		return result, branchActionError(err)
	}
	dir, err := s.orch.ThreadGitDir(*t)
	if err != nil {
		return nil, err
	}
	if dir == "" {
		return model.GitActionResult{Error: "Worker Git checkout is unavailable"}, nil
	}
	return s.worktrees.CommitWorktree(dir, body.CommitMessage), nil
}

func (s *Server) forkCoordinator(w http.ResponseWriter, r *http.Request) (any, error) {
	var body struct {
		Title string `json:"title"`
		UpTo  string `json:"up_to_message_id"`
	}
	if err := decodeBody(w, r, &body, jsonLimit, true); err != nil {
		return nil, err
	}
	title := strings.TrimSpace(body.Title)
	if utf8.RuneCountInString(title) > 160 {
		return nil, badRequest("Coordinator title must contain at most 160 characters")
	}
	peer, count, err := s.orch.ForkCoordinator(r.Context(), threadID(r), title, body.UpTo)
	if err != nil {
		return nil, err
	}
	mode := "history"
	if peer.RemoteSessionID != "" {
		mode = "native"
	}
	return response{"thread": s.threadView(*peer), "fork_mode": mode, "copied_messages": count}, nil
}

func (s *Server) answerChoice(w http.ResponseWriter, r *http.Request) (any, error) {
	var body struct {
		SelectedIDs []string `json:"selected_ids"`
		OtherText   string   `json:"other_text"`
	}
	if err := decodeBody(w, r, &body, jsonLimit, false); err != nil {
		return nil, err
	}
	user, _ := s.auth.identity(r)
	if user == "" {
		user = "You"
	}
	req, err := s.orch.AnswerChoice(r.Context(), threadID(r), r.PathValue("request_id"), model.ChoiceAnswer{
		SelectedIDs: body.SelectedIDs, OtherText: body.OtherText, AnsweredBy: user,
	})
	if err != nil {
		return nil, err
	}
	return response{"request": req}, nil
}

func (s *Server) compactThread(w http.ResponseWriter, r *http.Request) (any, error) {
	var body struct {
		Focus string `json:"focus"`
	}
	if err := decodeBody(w, r, &body, jsonLimit, true); err != nil {
		return nil, err
	}
	focus := strings.TrimSpace(body.Focus)
	if utf8.RuneCountInString(focus) > 500 {
		return nil, badRequest("Focus must be at most 500 characters")
	}
	t, err := s.orch.CompactThread(threadID(r), focus)
	if err != nil {
		return nil, err
	}
	sanitizeThreadContext(t)
	return response{"ok": true, "thread": t}, nil
}
