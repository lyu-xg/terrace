package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lyu-xg/terrace/internal/mcp"
	"github.com/lyu-xg/terrace/internal/model"
)

const (
	testProject = "proj_test"
	testCoord   = "thr_coord"
	testWorker  = "thr_worker"
)

type memoryStore struct {
	model.Store
	mu       sync.Mutex
	project  model.Project
	threads  map[string]model.Thread
	messages map[string][]model.Message
	queue    map[string][]model.QueuedTurn
	library  []model.LibraryItem
	outbox   []model.PendingCoordinatorUpdate
	deferred map[string]model.PendingCoordinatorUpdate
	serial   int
}

func (s *memoryStore) ListProjects() ([]model.Project, error) {
	return []model.Project{s.project}, nil
}

func (s *memoryStore) ListCoordinatorUpdates(targetID string) ([]model.PendingCoordinatorUpdate, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.DeleteFunc(slices.Clone(s.outbox), func(u model.PendingCoordinatorUpdate) bool {
		return u.TargetThreadID != targetID
	}), nil
}

func (s *memoryStore) ListCoordinatorUpdateTargets(projectID string) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var ids []string
	for _, update := range s.outbox {
		if update.ProjectID == projectID && !slices.Contains(ids, update.TargetThreadID) {
			ids = append(ids, update.TargetThreadID)
		}
	}
	return ids, nil
}

func (s *memoryStore) addUpdateLocked(update model.PendingCoordinatorUpdate) {
	update.TargetThreadID = testCoord
	if parent := s.threads[update.WorkerThreadID].ParentThreadID; parent != nil {
		update.TargetThreadID = *parent
	}
	s.outbox = append(s.outbox, update)
}

func (s *memoryStore) UpsertThreadRequest(req model.ThreadRequest, update model.PendingCoordinatorUpdate) (*model.Thread, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	thread := s.threads[req.ThreadID]
	req.ID, req.Status = s.nextID("req"), "pending"
	thread.PendingRequest, thread.LastSummary = &req, req.Question
	thread.Status = "running"
	if req.NeedsUserInput() {
		thread.Status = "waiting_user"
	}
	s.threads[thread.ID] = thread
	update.ID, update.RequestID = s.nextID("update"), req.ID
	s.addUpdateLocked(update)
	return &thread, nil
}

func (s *memoryStore) FinishPendingRequest(threadID, requestID, status, nextThreadStatus, summary string) (*model.Thread, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	thread := s.threads[threadID]
	thread.PendingRequest = nil
	if thread.Status == "waiting_user" {
		thread.Status = nextThreadStatus
	}
	s.threads[threadID] = thread
	return &thread, nil
}

func (s *memoryStore) GetProject(id string) (*model.Project, error) {
	if s.project.ID != id {
		return nil, nil
	}
	project := s.project
	return &project, nil
}

func (s *memoryStore) GetThread(id string) (*model.Thread, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	thread, exists := s.threads[id]
	if !exists {
		return nil, nil
	}
	return &thread, nil
}

func (s *memoryStore) GetCoordinatorThread(string) (*model.Thread, error) {
	return s.GetThread(testCoord)
}

func (s *memoryStore) ListCoordinatorThreads(projectID string) ([]model.Thread, error) {
	threads, err := s.ListThreads(projectID)
	return slices.DeleteFunc(threads, func(t model.Thread) bool { return t.Role != "coordinator" }), err
}

func (s *memoryStore) ListThreads(projectID string) ([]model.Thread, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var threads []model.Thread
	for _, thread := range s.threads {
		if thread.ProjectID == projectID {
			threads = append(threads, thread)
		}
	}
	return threads, nil
}

func (s *memoryStore) CreateThread(thread model.Thread) (*model.Thread, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.threads[thread.ID] = thread
	return &thread, nil
}

func (s *memoryStore) UpdateThread(id string, patch model.ThreadPatch) (*model.Thread, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	thread, exists := s.threads[id]
	if !exists {
		return nil, nil
	}
	setIf(&thread.Status, patch.Status)
	setIf(&thread.Driver, patch.Driver)
	setIf(&thread.Model, patch.Model)
	setIf(&thread.Effort, patch.Effort)
	setIf(&thread.RemoteSessionID, patch.RemoteSessionID)
	setIf(&thread.UnreadCount, patch.UnreadCount)
	setIf(&thread.LastReadMessageID, patch.LastReadMessageID)
	if patch.LastReadMessageID != nil {
		thread.ReadWatermarkSet = true
	}
	setIf(&thread.LastSummary, patch.LastSummary)
	setIf(&thread.WorktreeCleaned, patch.WorktreeCleaned)
	setIf(&thread.ContextTokens, patch.ContextTokens)
	setIf(&thread.ContextWindow, patch.ContextWindow)
	s.threads[id] = thread
	return &thread, nil
}

func setIf[T any](field, newValue *T) {
	if newValue != nil {
		*field = *newValue
	}
}

func (s *memoryStore) MarkThreadRead(id string, messageID *string, _ bool) (*model.Thread, error) {
	unread := 0
	return s.UpdateThread(id, model.ThreadPatch{UnreadCount: &unread, LastReadMessageID: messageID})
}

func (s *memoryStore) IncrementUnread(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	thread := s.threads[id]
	thread.UnreadCount++
	s.threads[id] = thread
	return nil
}

func (s *memoryStore) AddThreadTokens(id string, input, output int) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	thread := s.threads[id]
	thread.TotalInputTokens += input
	thread.TotalOutputTokens += output
	s.threads[id] = thread
	return nil
}

func (s *memoryStore) DeleteThread(id string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, exists := s.threads[id]
	delete(s.threads, id)
	delete(s.messages, id)
	delete(s.queue, id)
	return exists, nil
}

func (s *memoryStore) nextID(prefix string) string {
	s.serial++
	return fmt.Sprintf("%s_%d", prefix, s.serial)
}

func (s *memoryStore) ListMessages(id string, limit int) ([]model.Message, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	messages := s.messages[id]
	if limit > 0 && len(messages) > limit {
		messages = messages[len(messages)-limit:]
	}
	return slices.Clone(messages), nil
}

func (s *memoryStore) ListMessagesBefore(id, beforeID string, limit int, _ bool) ([]model.Message, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	messages := s.messages[id]
	idx := slices.IndexFunc(messages, func(m model.Message) bool { return m.ID == beforeID })
	if idx < 0 {
		return nil, errors.New("Message not found in thread")
	}
	older := messages[:idx]
	if limit > 0 && len(older) > limit {
		older = older[len(older)-limit:]
	}
	return slices.Clone(older), nil
}

func (s *memoryStore) LatestUserIntent(id string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, m := range slices.Backward(s.messages[id]) {
		if m.Role == "user" && m.HiddenContext == "" ||
			m.Role == "coordinator" && m.ForwardedUserIntent != nil && *m.ForwardedUserIntent {
			if strings.TrimSpace(m.Content) != "" {
				return m.Content, nil
			}
		}
	}
	return "", nil
}

func (s *memoryStore) GetThreadMessage(threadID, messageID string) (*model.Message, error) {
	messages, _ := s.ListMessages(threadID, 0)
	for _, message := range messages {
		if message.ID == messageID {
			return &message, nil
		}
	}
	return nil, nil
}

func (s *memoryStore) CreateMessage(message model.Message, queueIDs []string) (*model.Message, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	items := s.queue[message.ThreadID]
	var contents []string
	for _, id := range queueIDs {
		index := queueIndex(items, id)
		if index < 0 {
			return nil, fmt.Errorf("missing queue item %s", id)
		}
		if items[index].Content != "" {
			contents = append(contents, items[index].Content)
		}
		if message.ReplyTo == nil && items[index].ReplyTo != nil {
			message.ReplyTo = items[index].ReplyTo.Clone()
		}
	}
	if len(queueIDs) > 0 {
		message.Content = strings.Join(contents, "\n\n")
		s.queue[message.ThreadID] = slices.DeleteFunc(items, func(item model.QueuedTurn) bool {
			return slices.Contains(queueIDs, item.ID)
		})
	}
	message.ID = s.nextID("msg")
	for i := range s.outbox {
		if slices.Contains(message.CoordinatorUpdateIDs, s.outbox[i].ID) {
			s.outbox[i].DeliveryMessageID = message.ID
		}
	}
	s.messages[message.ThreadID] = append(s.messages[message.ThreadID], cloneMessage(message))
	return &message, nil
}

func (s *memoryStore) CreateSteerMessage(message model.Message, queueIDs []string, split *model.SteerSplit) (*model.Message, error) {
	created, err := s.CreateMessage(message, queueIDs)
	if err != nil || split == nil {
		return created, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	messages := s.messages[message.ThreadID]
	index := slices.IndexFunc(messages, func(m model.Message) bool { return m.ID == split.LiveID })
	if index < 0 || messages[index].Status != "streaming" {
		split.Before = nil
		return created, nil
	}
	live := cloneMessage(split.Live)
	live.CreatedAt = time.Now().UTC().Format(time.RFC3339Nano)
	messages = slices.Delete(messages, index, index+1)
	if split.Before != nil {
		before := cloneMessage(*split.Before)
		before.ID = s.nextID("msg")
		messages = slices.Insert(messages, index, before)
		split.Before = &before
	}
	s.messages[message.ThreadID] = append(messages, live)
	split.Live = live
	return created, nil
}

func (s *memoryStore) UpdateMessage(id string, patch model.MessagePatch) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, messages := range s.messages {
		for i := range messages {
			message := &messages[i]
			if message.ID == id {
				setIf(&message.Content, patch.Content)
				setIf(&message.Status, patch.Status)
				setIf(&message.ToolCalls, patch.ToolCalls)
				setIf(&message.WorkTrace, patch.WorkTrace)
				setIf(&message.WorkedMS, patch.WorkedMS)
				setIf(&message.Usage, patch.Usage)
				if patch.DeferredQueueID != "" {
					if s.deferred == nil {
						s.deferred = make(map[string]model.PendingCoordinatorUpdate)
					}
					s.deferred[id] = *patch.CoordinatorUpdate
				} else if patch.CoordinatorUpdate != nil {
					s.addUpdateLocked(*patch.CoordinatorUpdate)
				}
				s.outbox = slices.DeleteFunc(s.outbox, func(update model.PendingCoordinatorUpdate) bool {
					return slices.Contains(patch.CoordinatorUpdateAcks, update.ID)
				})
				if thread, ok := s.threads[message.ThreadID]; ok && patch.RequestAsk != "" {
					if req := thread.PendingRequest; req != nil && req.SourceMessageID == id && req.Status == "pending" &&
						req.Owner == "user" && req.Approval == nil {
						asked := *req
						asked.Question = patch.RequestAsk
						if thread.LastSummary == req.Question {
							thread.LastSummary = asked.Question
						}
						thread.PendingRequest = &asked
						s.threads[message.ThreadID] = thread
					}
				}
				return nil
			}
		}
	}
	return errors.New("unknown message")
}

func (s *memoryStore) SettleDeferredWorkerReport(id string, notify bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if update, ok := s.deferred[id]; ok && notify {
		s.addUpdateLocked(update)
	}
	delete(s.deferred, id)
	return nil
}

func (s *memoryStore) EnqueueQueuedTurn(item model.QueuedTurn) (*model.QueuedTurn, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if item.AssignmentCoordinatorID != "" {
		worker := s.threads[item.ThreadID]
		worker.ParentThreadID = &item.AssignmentCoordinatorID
		s.threads[item.ThreadID] = worker
	}
	item.ID = s.nextID("q")
	s.queue[item.ThreadID] = append(s.queue[item.ThreadID], item)
	return &item, nil
}

func (s *memoryStore) ListQueuedTurns(id string) ([]model.QueuedTurn, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.queue[id]), nil
}

func queueIndex(items []model.QueuedTurn, id string) int {
	return slices.IndexFunc(items, func(item model.QueuedTurn) bool { return item.ID == id })
}

func (s *memoryStore) GetQueuedTurn(threadID, id string) (*model.QueuedTurn, error) {
	items, _ := s.ListQueuedTurns(threadID)
	if i := queueIndex(items, id); i >= 0 {
		return &items[i], nil
	}
	return nil, nil
}

func (s *memoryStore) UpdateQueuedTurn(threadID, id, content string) (*model.QueuedTurn, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	items := s.queue[threadID]
	if i := queueIndex(items, id); i >= 0 {
		items[i].Content = content
		item := items[i]
		return &item, nil
	}
	return nil, nil
}

func (s *memoryStore) DeleteQueuedTurn(threadID, id string) (*model.QueuedTurn, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	items := s.queue[threadID]
	if i := queueIndex(items, id); i >= 0 {
		item := items[i]
		s.queue[threadID] = slices.Delete(items, i, i+1)
		return &item, nil
	}
	return nil, nil
}

func (s *memoryStore) PeekNextQueuedTurn(threadID string) (*model.QueuedTurn, error) {
	items, _ := s.ListQueuedTurns(threadID)
	if len(items) > 0 {
		return &items[0], nil
	}
	return nil, nil
}

func (s *memoryStore) ListProjectRepos(string) ([]model.ProjectRepo, error) {
	return []model.ProjectRepo{{ID: "repo_test", ProjectID: s.project.ID, Name: "Default", Path: s.project.WorkspacePath, IsDefault: true}}, nil
}

func (s *memoryStore) ListMemory(string, string) ([]model.MemoryItem, error) {
	return nil, nil
}

func (s *memoryStore) ListLibrary(string) ([]model.LibraryItem, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.library), nil
}

func (s *memoryStore) AddLibraryItem(item model.LibraryItem) (*model.LibraryItem, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	item.ID = s.nextID("lib")
	s.library = append(s.library, item)
	return &item, nil
}

type failingWorktrees struct{ model.WorktreeOps }

func (failingWorktrees) CreateWorktree(string, string, string, string, ...string) (string, string, string, error) {
	return "", "", "", errors.New("Git refused worktree")
}

type driverRun struct {
	emit    func(model.DriverEvent)
	request model.TurnRequest
	finish  chan string
}

type testDriver struct {
	runs  chan driverRun
	steer func(context.Context, string, string) (bool, error)
}

func (*testDriver) Name() string { return "test" }

func (d *testDriver) SupportsNativeSteer() bool { return d.steer != nil }

func (d *testDriver) SteerActiveTurn(ctx context.Context, threadID, prompt string) (bool, error) {
	return d.steer(ctx, threadID, prompt)
}

func (d *testDriver) RunTurn(ctx context.Context, request model.TurnRequest, emit func(model.DriverEvent)) error {
	for _, event := range []model.DriverEvent{
		{Type: "session_id", Data: map[string]any{"session_id": "fake-session"}},
		{Type: "text_delta", Data: map[string]any{"delta": "Preparing results"}},
		{Type: "tool_start", Data: map[string]any{"id": "tool1", "name": "inspect"}},
	} {
		emit(event)
	}
	run := driverRun{emit: emit, request: request, finish: make(chan string, 1)}
	d.runs <- run
	select {
	case result := <-run.finish:
		emit(model.DriverEvent{Type: "tool_done", Data: map[string]any{"id": "tool1", "output": "ok"}})
		emit(model.DriverEvent{Type: "usage", Data: map[string]any{"input_tokens": 5, "output_tokens": 2}})
		emit(model.DriverEvent{Type: "done", Data: map[string]any{"response": result}})
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func testOrchestrator(t *testing.T, steer func(context.Context, string, string) (bool, error)) (*Orchestrator, *memoryStore, *testDriver) {
	t.Helper()
	workspace := t.TempDir()
	db := &memoryStore{
		project: model.Project{
			ID: testProject, Name: "Test Project", WorkspacePath: workspace, WorkerDriver: "test", WorkerModel: "default",
			CustomInstructions: "Keep decisions in the project memory.",
		},
		threads: map[string]model.Thread{
			testCoord: {
				ID: testCoord, ProjectID: testProject, Role: "coordinator", IsDefault: true, Title: "Coordinator",
				Driver: "test", Model: "default", Status: "idle", Workdir: workspace,
			},
			testWorker: {
				ID: testWorker, ProjectID: testProject, Role: "worker", Title: "Worker [A]",
				Driver: "test", Model: "default", Status: "idle", Workdir: workspace, UnreadCount: 3,
			},
		},
		messages: make(map[string][]model.Message),
		queue:    make(map[string][]model.QueuedTurn),
	}
	driver := &testDriver{runs: make(chan driverRun, 32), steer: steer}
	o := New(Options{
		Store: db, Worktrees: failingWorktrees{}, Drivers: func(string) (model.AgentDriver, error) { return driver, nil },
		DataDirs: DataDirs{CtxDir: filepath.Join(workspace, "ctx"), LibraryDir: filepath.Join(workspace, "library"),
			WorktreesDir: filepath.Join(workspace, "worktrees"), UploadsDir: filepath.Join(workspace, "uploads")},
		MCPBridgeCmd: []string{"terrace", "mcp-bridge"}, UnrestrictedAgents: true,
	})
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := o.StopHubServer(ctx); err != nil {
			t.Error(err)
		}
	})
	return o, db, driver
}

func receive[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case value := <-ch:
		return value
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for test event")
		var zero T
		return zero
	}
}

func waitIdle(t *testing.T, o *Orchestrator, id string) {
	t.Helper()
	for {
		o.mu.Lock()
		state := o.threads[id]
		if state == nil || state.active == nil {
			o.mu.Unlock()
			return
		}
		done := state.active.done
		o.mu.Unlock()
		receive(t, done)
	}
}

func userSend(t *testing.T, o *Orchestrator, id, text, mode, action string) map[string]any {
	t.Helper()
	result, err := o.SubmitUserMessage(context.Background(), id, text, "", nil, "", "", mode)
	if err != nil || result["action"] != action {
		t.Fatalf("submit %q got %v, %v; want %q", text, result, err, action)
	}
	return result
}

func toolCall(t *testing.T, o *Orchestrator, thread, role, tool string, args map[string]any) map[string]any {
	t.Helper()
	result, err := o.DispatchMCPTool(context.Background(), mcp.Identity{ProjectID: testProject, ThreadID: thread, Role: role}, tool, args)
	if err != nil {
		t.Fatalf("%s: %v", tool, err)
	}
	return result.(map[string]any)
}

func assertNoRun(t *testing.T, driver *testDriver) {
	t.Helper()
	select {
	case got := <-driver.runs:
		t.Fatalf("unexpected driver turn for %q", got.request.Prompt)
	default:
	}
}
