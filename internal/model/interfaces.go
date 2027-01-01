package model

import (
	"context"
	"errors"
	"os"
	"time"
)

var (
	ErrCoordinatorInUse      = errors.New("Coordinator has active workers, open requests, undelivered updates or pending project messages")
	ErrDefaultCoordinator    = errors.New("the default Coordinator cannot be resolved or deleted")
	ErrMemoryConflict        = errors.New("memory update conflict: updated_at changed")
	ErrMemoryNotFound        = errors.New("memory item not found")
	ErrRepoConflict          = errors.New("repository name or path is already in use")
	ErrRepoInUse             = errors.New("repository is in use by non-resolved workers")
	ErrDefaultRepo           = errors.New("choose another default repository before removing this one")
	ErrRepoChanged           = errors.New("repository changed while creating the worker")
	ErrWorktreeCleaned       = errors.New("worker worktree has been cleaned up; create a new worker to continue")
	ErrWorkerRepoUnavailable = errors.New("worker repository was removed or its path changed")
)

var ErrRequestUnavailable = errors.New("The thread request is no longer available for a reply or dismissal")

// ProjectPatch specifies optional fields for updating a project.
type ProjectPatch struct {
	ExecPolicy                                                                    *ExecutionPolicy
	AllowPipelineChecks, AllowCooperativeReadonlyReview, AllowRepositoryPipelines *bool
	DefaultBridgeID                                                               *string
	CoordinatorFallback, WorkerFallback                                           *FallbackPolicy
	Name                                                                          *string
	Description                                                                   *string
	WorkspacePath                                                                 *string
	ExtraDirs                                                                     *[]string
	CustomInstructions                                                            *string
	WorkerPlaybook                                                                *string
	CoordinatorDriver                                                             *string
	CoordinatorModel                                                              *string
	CoordinatorEffort                                                             *string
	WorkerDriver                                                                  *string
	WorkerModel                                                                   *string
	WorkerEffort                                                                  *string
	WorktreeCopyPaths                                                             *[]string
	WorktreeSetupCmd                                                              *string
	CheckCmd                                                                      *string
	Pinned                                                                        *bool
	ApprovalMode                                                                  *string
	CoordinatorRunningMode                                                        *string
	ThemeColor                                                                    *string
}

// IdleCompactGuard is checked at selection, reservation and commit.
type IdleCompactGuard struct {
	IdleBefore time.Time
	MinTokens  int
	MinRatio   float64
}

// ThreadPatch specifies optional fields for updating a thread.
type ThreadPatch struct {
	// Optional final transactional check for housekeeping resolutions.
	Hygiene      *HygieneGuard
	TopicHygiene *TopicHygieneGuard

	// An exact stale worker request may be closed by the parent or explicitly by HTTP.
	DismissRequestID, DismissCoordinatorID string
	DismissByUser                          bool

	RuntimeNotice     **RuntimeNotice
	HistoryAfter      *string
	Charter           *string
	Handle            *string
	Title             *string
	Brief             *string
	Status            *string
	Driver            *string
	Model             *string
	Effort            *string
	AccessMode        *string
	BaseSHA           *string
	PinRuntime        *bool
	WorkspaceMode     *string
	Workdir           *string
	BranchName        *string
	BaseBranch        *string
	RemoteSessionID   *string
	UnreadCount       *int
	LastReadMessageID *string
	TotalInputTokens  *int
	TotalOutputTokens *int
	ContextTokens     *int
	ContextWindow     *int
	LastSummary       *string
	LandedHead        *string
	LandingHead       *string
	WorktreeCleaned   *bool
	Plan              *ThreadPlan
}

// MessagePatch specifies optional fields for updating a message.
type MessagePatch struct {
	TaskAttemptID string
	TaskTurnHead  string
	TaskTurnOK    bool
	// OutboundSeenSeq is the highest outbound row actually provided to this turn.
	OutboundSeenSeq     int64
	ChannelOrigin       *ChannelOrigin
	RuntimeNotice       *RuntimeNotice
	AuthorLabel         *string
	ChannelInterruption *DetachedContinuation
	ChannelFinish       *ChannelFinish
	Content             *string
	ToolCalls           *[]ToolCall
	WorkTrace           *[]WorkTraceItem
	WorkedMS            *int64
	Usage               *map[string]any
	Status              *string

	// Request completion is committed with the final assistant message.
	RequestResolution *RequestResolution
	// RequestAsk replaces the question of the open user request raised by
	// this message (not an approval) with the decision from its report header.
	RequestAsk            string
	DeferredQueueID       string
	DeferredNotify        bool
	CoordinatorUpdate     *PendingCoordinatorUpdate
	CoordinatorUpdateAcks []string
	PeerCompletion        *PeerCompletion
	DetachedFinish        *DetachedFinish
}

// ErrSteerDeliveryUnknown means a complete prompt went over the wire but
// the transport failed before confirmation. Record the input with the
// failed turn and never automatically replay it.
var ErrSteerDeliveryUnknown = errors.New("steer delivery unconfirmed after send, not retried")

// SteerAcceptedEvent is the driver event that marks where in a turn's output
// the CLI accepted a native steer.
const SteerAcceptedEvent = "steer_accepted"

// SteerSplit keeps a transcript chronological when input is accepted into a
// running turn. The output streamed before the input moves to Before, which
// takes the live row's place along with its requests. The live row keeps
// its ID for runtime references and moves after the accepted input.
type SteerSplit struct {
	LiveID        string
	Before        *Message       // the store also creates this for requests without output
	RequestIDs    []string       // requests moved to Before by the store
	ChannelFinish *ChannelFinish // enqueue Before in the split transaction
	Live          Message        // the live row's remaining state; the store sets CreatedAt
}

func (s *SteerSplit) Applied() bool {
	return s != nil && s.Live.CreatedAt != ""
}

// RequestResolution settles an answer, or reopens the question after failure.
type RequestResolution struct {
	RequestID, ExpectedStatus, Status, Summary string
	Update                                     *PendingCoordinatorUpdate
}

// Store defines the persistence contract implemented by internal/db.Database.
type Store interface {
	ChatStore
	HygieneProjectIDs(context.Context, string) ([]string, error)
	StaleTopics(context.Context, string, time.Time) ([]TopicCandidate, error)
	DoneWorkers(context.Context, string, time.Time) ([]HygieneCandidate, error)
	HygieneReport(context.Context, HygieneOptions, time.Time) (HygieneReport, error)
	SVPSnapshot(context.Context, string, string, string, int) (any, error)
	ChannelStore
	Close() error

	// Projects
	ListProjects() ([]Project, error)
	ListPeerProjects(excludeProject string) ([]PeerProject, error)
	ReorderProjects(projectIDs []string) ([]Project, error)
	GetProject(projectID string) (*Project, error)
	GetProjectBoard(projectID string) (Board, error)
	UpdateProjectBoard(projectID string, in BoardUpdate) (Board, bool, error)
	CreateOrReuseProject(p Project, reuse bool) (*Project, *Thread, bool, error)
	CreateProject(p Project) (*Project, *Thread, error)
	UpdateProject(projectID string, patch ProjectPatch) (*Project, error)
	UpdateAllProjectsApprovalMode(mode string) ([]Project, error)
	ProjectRuntimeDefaults() ([]ProjectRuntime, error)
	UpdateProjectRuntimeDefaults(runtime ProjectRuntime, confirmed []RuntimeTarget, setDefault bool) (RuntimeUpdate, error)
	UpdateProjectWithCoordinators(projectID string, patch ProjectPatch, changes map[string]ThreadPatch) (*Project, []Thread, error)
	DeleteProject(projectID string) (bool, error)
	ListProjectRepos(projectID string) ([]ProjectRepo, error)
	CreateProjectRepo(repo ProjectRepo) (*ProjectRepo, error)
	UpdateProjectRepo(projectID, repoID string, patch ProjectRepoPatch, idleCoordinatorIDs []string) (*ProjectRepo, error)
	DeleteProjectRepo(projectID, repoID string) (bool, error)

	// Threads
	ListThreads(projectID string) ([]Thread, error)
	ListRecentThreads(excludeProjectID string, includeResolved bool, limit int) ([]RecentThread, error)
	TasksOverview(recentDoneLimit int, extraRunningIDs []string) (TasksOverview, error)
	GetThread(threadID string) (*Thread, error)
	GetCoordinatorThread(projectID string) (*Thread, error)
	ListCoordinatorThreads(projectID string) ([]Thread, error)
	ListCoordinatorDirectoryWithOptions(project string, includeResolved bool) (CoordinatorDirectory, error)
	CheckCoordinatorLifecycle(threadID string) error
	CreateThread(t Thread) (*Thread, error)
	CoordinatorForkHead(threadID string) (head string, settled bool, err error)
	ForkCoordinator(source Thread, title, upTo string, native *ForkSession) (*Thread, int, error)
	UpdateThread(threadID string, patch ThreadPatch) (*Thread, error)
	MarkMissingWorktreeCleaned(t Thread) (bool, error)
	RecordTurnUsage(threadID, messageID, driver string, data map[string]any) (map[string]any, error)
	IncrementUnread(threadID string) error
	MarkThreadRead(threadID string, messageID *string, force bool) (*Thread, error)
	DeleteThread(threadID string) (bool, error)
	ResetRunningThreadsOnBoot() error

	// Branch checks
	LatestThreadCheck(threadID string) (*ThreadCheck, error)
	StartThreadCheck(check ThreadCheck) (*ThreadCheck, error)
	FinishThreadCheck(check ThreadCheck) error

	// Worker handoffs and their Coordinator outbox
	UpsertThreadRequest(request ThreadRequest, update PendingCoordinatorUpdate) (*Thread, error)
	FinishPendingRequest(threadID, requestID, status, nextThreadStatus, summary string) (*Thread, error)
	ReopenRequestAnswer(threadID, requestID string) (*Thread, error)
	ListCoordinatorUpdateTargets(projectID string) ([]string, error)
	SettleDeferredWorkerReport(messageID string, notify bool) error
	ListCoordinatorUpdates(targetID string) ([]PendingCoordinatorUpdate, error)

	// Structured approvals and standing rules
	RequestApproval(approval Approval, update PendingCoordinatorUpdate, previous *PendingCoordinatorUpdate, approvalCards bool) (*Approval, *Thread, error)
	DecideApproval(threadID, approvalID, decision string, always bool, actor ApprovalActor) (*Approval, *Thread, bool, error)
	StartApprovalDelivery(threadID, approvalID string) error
	ListThreadApprovals(threadID string) ([]Approval, error)
	ListThreadChoices(threadID string) ([]ThreadRequest, error)
	CreateChoiceRequest(req ThreadRequest) (*Thread, error)
	AnswerChoiceRequest(threadID, requestID string, answer ChoiceAnswer) (*ThreadRequest, string, error)
	ListApprovalRules(projectID string) ([]ApprovalRule, error)
	CreateApprovalRule(rule ApprovalRule, actor ApprovalActor) (*ApprovalRule, error)
	RevokeApprovalRule(projectID, ruleID string, actor ApprovalActor) (*ApprovalRule, error)

	// Queued turns
	EnqueueQueuedTurn(turn QueuedTurn) (*QueuedTurn, error)
	ListQueuedTurns(threadID string) ([]QueuedTurn, error)
	GetQueuedTurn(threadID, queueID string) (*QueuedTurn, error)
	UpdateQueuedTurn(threadID, queueID, content string) (*QueuedTurn, error)
	DeleteQueuedTurn(threadID, queueID string) (*QueuedTurn, error)
	GetQueuedRequestReply(threadID, requestID string) (*QueuedTurn, error)
	PeekNextQueuedTurn(threadID string) (*QueuedTurn, error)

	// Messages
	IdleCompactCandidates(ctx context.Context, guard IdleCompactGuard) ([]string, error)
	CompactBoundary(thread Thread, idle *IdleCompactGuard) (string, error)
	CommitCompact(thread Thread, boundary, summary, focus string, idle *IdleCompactGuard) (*Message, error)
	GetThreadMessage(threadID, messageID string) (*Message, error)
	ExplainMessages(threadID, messageID string, preceding int) ([]Message, error)
	ListMessages(threadID string, limit int) ([]Message, error)
	ListMessagesSummary(threadID string, limit int) ([]Message, error)
	ListMessagesBefore(threadID, beforeID string, limit int, includeToolCalls bool) ([]Message, error)
	ListMessagesAfter(threadID string, afterSeq int64, limit int, includeToolCalls bool) ([]Message, bool, error)
	GetThreadMessageSequence(threadID, messageID string) (int64, error)
	LatestUserIntent(threadID string) (string, error)
	ListMessageContext(threadID, messageID string, includeToolCalls bool) ([]Message, error)
	GetThreadToolCalls(threadID, messageID string) ([]ToolCall, error)
	SearchMessages(projectID, query string, includeResolved bool, limit int) ([]MessageSearchResult, error)
	SearchGlobal(query, excludeProjectID string, includeResolved bool, limit int) (GlobalSearchResults, error)
	CreateMessage(msg Message, queuedTurnIDs []string) (*Message, error)
	// CreateSteerMessage records input accepted by a running turn and, when
	// split is set, splits the turn's live assistant row around it.
	CreateSteerMessage(msg Message, queuedTurnIDs []string, split *SteerSplit) (*Message, error)
	UpdateMessage(messageID string, patch MessagePatch) error

	// Attachments
	AddAttachment(att Attachment) (*Attachment, error)
	AddAttachmentWithLibrary(att Attachment, item LibraryItem) (*Attachment, *LibraryItem, error)
	GetAttachment(projectID, attachmentID string) (*Attachment, error)
	GetAttachmentsByIDs(projectID string, ids []string) ([]Attachment, error)
	ListAttachments(projectID string, limit int) ([]Attachment, error)
	DeleteAttachment(projectID, attachmentID string) (*Attachment, error)
	IsFileReferenced(projectID, filePath string) (bool, error)

	// Shared Project Memory
	ListMemory(projectID, category string) ([]MemoryItem, error)
	ListMemoryFiltered(projectID, category string, includeSuperseded bool) ([]MemoryItem, int, error)
	PatchMemory(projectID, itemID string, patch MemoryPatch, expectedUpdatedAt string) (*MemoryItem, error)
	UpsertMemory(projectID, category, key, content, authorThreadID string, patch MemoryPatch) (*MemoryItem, error)
	DeleteMemory(projectID, itemID string) (bool, error)
	SearchMemory(projectID, query string, limit int) ([]MemoryItem, error)

	// Project Library
	ListLibrary(projectID string) ([]LibraryItem, error)
	GetLibraryItem(projectID, itemID string) (*LibraryItem, error)
	AddLibraryItem(item LibraryItem) (*LibraryItem, error)
	DeleteLibraryItem(projectID, itemID string) (*LibraryItem, error)
	SearchLibrary(projectID, query string, limit int) ([]LibraryItem, error)
}

// DiffOptions scopes file stats and patch text to literal repository paths.
type DiffOptions struct {
	MaxChars int
	Paths    []string
	StatOnly bool
}

// WorktreeOps defines Git worktree and diff operations implemented by internal/worktree.
type WorktreeOps interface {
	IsGitRepo(path string) bool
	IsGitRoot(path string) bool
	IsGitRepoAt(dir *os.File) (bool, error)
	InitGitRepoAt(dir *os.File) error
	GetCurrentBranch(repoPath string) string
	CreateWorktreeAt(repoPath, worktreesRoot, threadID, titleHint, requestedBranch, requestedSHA string) (workdir, branchName, baseBranch, baseSHA string, err error)
	GetDiffSummary(workdir, baseBranch string, opts DiffOptions) DiffSummary
	GetDiffStat(workdir, baseBranch string) DiffStat
	CommitWorktree(workdir, message string) GitActionResult
	CleanupWorktree(baseRepo, worktreesRoot, worktreeDir, branchName, baseBranch string, copyPaths ...string) WorktreeCleanup
	JanitorCleanup(baseRepo, root, path, branch, base string, plan JanitorPlan) WorktreeCleanup
	DiscardUnpublishedWorktree(baseRepo, worktreesRoot, worktreeDir, branchName, baseBranch string) error
}

// EventPublisher broadcasts real-time events to WebSocket subscribers.
type EventPublisher interface {
	Publish(eventType string, payload map[string]any)
}
