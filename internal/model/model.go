// Package model defines the shared domain types, JSON wire contracts, and
// cross-package interfaces for the Terrace Go backend.
package model

import (
	"context"
	"encoding/hex"
	"errors"
	"os/exec"
	"strings"
)

// ProjectContextHeading separates standing instructions from dynamic context
// when drivers inject system prompts.
const ProjectContextHeading = "## Project Context"

// ProjectSnapshotHeading begins the optional context a resumed driver can trim.
const ProjectSnapshotHeading = "## Project Snapshot"

// AssistantAuthorLabel records the runtime even when the driver selects its own model.
func AssistantAuthorLabel(driver, name string) string {
	if strings.TrimSpace(name) == "" {
		return driver
	}
	return driver + ":" + name
}

// Project represents a Terrace workspace project.
type Project struct {
	ExecPolicy                     *ExecutionPolicy `json:"exec_policy,omitempty"`
	AllowPipelineChecks            bool             `json:"allow_pipeline_checks"`
	AllowCooperativeReadonlyReview bool             `json:"allow_cooperative_readonly_review"`
	AllowRepositoryPipelines       bool             `json:"allow_repository_pipelines"`
	DefaultBridgeID                string           `json:"default_bridge_id,omitempty"`
	CoordinatorFallback            FallbackPolicy   `json:"coordinator_fallback"`
	WorkerFallback                 FallbackPolicy   `json:"worker_fallback"`

	ID                     string   `json:"id"`
	Name                   string   `json:"name"`
	Description            string   `json:"description"`
	WorkspacePath          string   `json:"workspace_path"`
	ExtraDirs              []string `json:"extra_dirs"`
	CustomInstructions     string   `json:"custom_instructions"`
	WorkerPlaybook         string   `json:"worker_playbook"`
	CoordinatorDriver      string   `json:"coordinator_driver"`
	CoordinatorModel       string   `json:"coordinator_model"`
	CoordinatorEffort      string   `json:"coordinator_effort"`
	WorkerDriver           string   `json:"worker_driver"`
	WorkerModel            string   `json:"worker_model"`
	WorkerEffort           string   `json:"worker_effort"`
	WorktreeCopyPaths      []string `json:"worktree_copy_paths"`
	WorktreeSetupCmd       string   `json:"worktree_setup_cmd"`
	CheckCmd               string   `json:"check_cmd"`
	SortOrder              int      `json:"sort_order"`
	Pinned                 bool     `json:"pinned"`
	ApprovalMode           string   `json:"approval_mode"`
	CoordinatorRunningMode string   `json:"coordinator_running_mode"`
	ThemeColor             string   `json:"theme_color"`
	WorkerCount            int      `json:"worker_count"`
	RunningCount           int      `json:"running_count"`
	UnreadCount            int      `json:"unread_count"`
	NeedsInputCount        int      `json:"needs_input_count,omitempty"`
	CreatedAt              string   `json:"created_at"`
	UpdatedAt              string   `json:"updated_at"`
}

const (
	CoordinatorRunningModeSteer = "steer"
	CoordinatorRunningModeQueue = "queue"
)

// ValidCoordinatorRunningMode reports whether mode is one of the canonical
// Coordinator running message modes ("steer" or "queue").
func ValidCoordinatorRunningMode(mode string) bool {
	switch mode {
	case CoordinatorRunningModeSteer, CoordinatorRunningModeQueue:
		return true
	default:
		return false
	}
}

// ValidProjectThemeColor reports whether color is empty (Auto), a preset, or #RRGGBB.
func ValidProjectThemeColor(color string) bool {
	switch color {
	case "", "pine", "blue", "indigo", "violet", "rose", "amber", "teal", "stone",
		"crimson", "coral", "gold", "cocoa", "lime", "mint", "sky", "orchid":
		return true
	}
	if len(color) != 7 || color[0] != '#' {
		return false
	}
	_, err := hex.DecodeString(color[1:])
	return err == nil
}

// ProjectRepo is a named workspace bound to a project.
type ProjectRepo struct {
	CheckCmd  string `json:"check_cmd"`
	ID        string `json:"id"`
	ProjectID string `json:"project_id"`
	Name      string `json:"name"`
	Path      string `json:"path"`
	IsDefault bool   `json:"is_default"`
	CreatedAt string `json:"created_at"`
}

type ProjectRepoPatch struct {
	CheckCmd   *string
	Name       *string
	Path       *string
	SetDefault bool
}

// HistoryFromStart marks a fresh session seeded from a copied transcript.
// An explicit reset replaces it with the last message ID, just like any thread.
const HistoryFromStart = "from-start"

const RoleHandoff = "handoff"

var ErrChatBusy = errors.New("Chat is running")

var ErrCompactConflict = errors.New("cannot compact session")

// ForkSession binds a native session to the transcript head it was forked at.
type ForkSession struct {
	ID   string
	Head string
}

// ExplainWorkerPrefix is reserved for server-generated IDs. Unlike a title,
// brief or in-memory turn flag, the ID survives edits, queues and recovery.
const ExplainWorkerPrefix = "thr_explain_"

func IsExplainWorker(threadID string) bool {
	return strings.HasPrefix(threadID, ExplainWorkerPrefix)
}

func (t Thread) ReadOnly() bool {
	return t.AccessMode == AccessReadOnly || IsExplainWorker(t.ID)
}

const (
	AccessWrite    = "write"
	AccessReadOnly = "read_only"
)

// Thread represents a Coordinator or Worker thread inside a project.
type Thread struct {
	BridgeID          string         `json:"bridge_id,omitempty"`
	RuntimeNotice     *RuntimeNotice `json:"runtime_notice,omitempty"`
	HistoryAfter      string         `json:"-"`
	ChannelMain       bool           `json:"-"`
	OutboundMode      string         `json:"-"`
	ChannelMode       string         `json:"channel_running_mode,omitempty"`
	ChannelDead       int            `json:"channel_dead_items,omitempty"`
	IsDefault         bool           `json:"is_default"`
	Handle            string         `json:"handle,omitempty"`
	Charter           string         `json:"charter,omitempty"`
	ID                string         `json:"id"`
	ProjectID         string         `json:"project_id"`
	ParentThreadID    *string        `json:"parent_thread_id"`
	Role              string         `json:"role"` // "coordinator" | "worker" | "chat"
	Title             string         `json:"title"`
	Brief             string         `json:"brief"`
	Status            string         `json:"status"` // "idle" | "running" | "done" | "error" | "resolved"
	Driver            string         `json:"driver"`
	Model             string         `json:"model"`
	Effort            string         `json:"effort"`
	AccessMode        string         `json:"access_mode"`
	BaseSHA           string         `json:"base_sha"`
	PinRuntime        bool           `json:"pin_runtime"`
	WorkspaceMode     string         `json:"workspace_mode"` // "shared" | "worktree"
	Workdir           string         `json:"workdir"`
	RepoID            *string        `json:"repo_id"`
	Repo              string         `json:"repo"`
	RepoPath          string         `json:"repo_path,omitempty"`
	CheckoutPath      string         `json:"checkout_path,omitempty"`
	BranchName        string         `json:"branch_name"`
	BaseBranch        string         `json:"base_branch"`
	RemoteSessionID   string         `json:"remote_session_id"`
	UnreadCount       int            `json:"unread_count"`
	LastReadMessageID string         `json:"last_read_message_id"`
	ReadWatermarkSet  bool           `json:"read_watermark_set"`
	ManualReadMarker  bool           `json:"read_watermark_manual"`
	TotalInputTokens  int            `json:"total_input_tokens"`
	TotalOutputTokens int            `json:"total_output_tokens"`
	ContextTokens     int            `json:"context_tokens"`
	ContextWindow     int            `json:"context_window"`
	Pressure          string         `json:"pressure"`
	LastMessageAt     string         `json:"-"`
	LastSummary       string         `json:"last_summary"`
	LandedHead        string         `json:"landed_head,omitempty"`
	LandingHead       string         `json:"-"` // durable intent for Git/SQLite interruption recovery
	WorktreeCleaned   bool           `json:"worktree_cleaned,omitempty"`
	PendingRequest    *ThreadRequest `json:"pending_request,omitempty"`
	Plan              *ThreadPlan    `json:"plan,omitempty"`
	CreatedAt         string         `json:"created_at"`
	UpdatedAt         string         `json:"updated_at"`

	ContextPressure ContextPressure `json:"context_pressure"`

	// Outcome of the latest assistant turn, populated for idle threads.
	LastTurnStatus string `json:"last_turn_status,omitempty"`

	// Live activity overlay fields (populated dynamically for running workers).
	IsRunning   bool    `json:"is_running,omitempty"`
	CurrentTool *string `json:"current_tool,omitempty"`
	LivePreview string  `json:"live_preview,omitempty"`
}

// GitDir returns the checkout root for Git operations, even when a worker starts in a subdirectory.
func (t Thread) GitDir() string {
	if t.CheckoutPath != "" {
		return t.CheckoutPath
	}
	if t.WorkspaceMode == "shared" && t.RepoPath != "" {
		return t.RepoPath
	}
	return t.Workdir
}

type WorktreeCleanup struct {
	Removed bool   `json:"removed"`
	Reason  string `json:"reason,omitempty"`
}

// ToolCall represents a normalized tool execution entry inside a message.
type ToolCall struct {
	ID              string         `json:"id,omitempty"`
	Name            string         `json:"name"`
	Parameters      any            `json:"parameters"`
	Input           any            `json:"input,omitempty"`
	Output          string         `json:"output"`
	Error           any            `json:"error"`
	DurationSeconds any            `json:"duration_seconds,omitempty"`
	Status          string         `json:"status"` // "running" | "done" | "error"
	Preview         string         `json:"preview,omitempty"`
	ParamsSHA256    string         `json:"params_sha256,omitempty"`
	Compacted       bool           `json:"compacted,omitempty"`
	Collapsed       int            `json:"collapsed,omitempty"`
	ByName          map[string]int `json:"by_name,omitempty"`
	Bytes           int            `json:"bytes,omitempty"`
}

// ToolCallCount includes calls represented by display-only summaries.
func ToolCallCount(calls []ToolCall) int {
	n := len(calls)
	for _, c := range calls {
		if c.Name == "_collapsed" && c.Collapsed > 0 {
			n += c.Collapsed - 1
		}
	}
	return n
}

// WorkTraceItem represents one chronological entry in an assistant turn's working trace.
// Entries preserve real execution order across thinking, intermediate commentary, and tool calls.
type WorkTraceItem struct {
	ID       string `json:"id,omitempty"`
	Kind     string `json:"kind"`                // "thinking" | "commentary" | "tool"
	Text     string `json:"text,omitempty"`      // concise thinking or commentary text
	ToolID   string `json:"tool_id,omitempty"`   // references ToolCall.ID when Kind == "tool"
	ToolName string `json:"tool_name,omitempty"` // lightweight display hint when tool_calls are omitted
}

// DispatchedThreadRef is a lightweight reference to a worker thread spawned or
// messaged by a message's tool calls, preserved when full tool_calls are omitted.
type DispatchedThreadRef struct {
	ID    string `json:"id"`
	Title string `json:"title,omitempty"`
}

// PublicAttachment is the safe browser-facing subset of an Attachment.
type PublicAttachment struct {
	URL       string `json:"url,omitempty"`
	ID        string `json:"id"`
	Filename  string `json:"filename"`
	MimeType  string `json:"mime_type"`
	SizeBytes int64  `json:"size_bytes"`
	IsImage   bool   `json:"is_image"`
}

// Attachment represents a stored uploaded chat file.
type Attachment struct {
	ID            string `json:"id"`
	ProjectID     string `json:"project_id"`
	ThreadID      string `json:"thread_id"`
	Filename      string `json:"filename"`
	MimeType      string `json:"mime_type"`
	SizeBytes     int64  `json:"size_bytes"`
	FilePath      string `json:"file_path"`
	IsImage       bool   `json:"is_image"`
	ExtractedText string `json:"-"`
	CreatedAt     string `json:"created_at"`
}

// Public converts a full Attachment into its browser-safe metadata representation.
func (a Attachment) Public() PublicAttachment {
	return PublicAttachment{
		ID:        a.ID,
		Filename:  a.Filename,
		MimeType:  a.MimeType,
		SizeBytes: a.SizeBytes,
		IsImage:   a.IsImage,
	}
}

// MessageSearchResult identifies a settled message and its source thread.
type MessageSearchResult struct {
	MessageID    string `json:"message_id"`
	ThreadID     string `json:"thread_id"`
	ThreadTitle  string `json:"thread_title"`
	ThreadStatus string `json:"thread_status"`
	Role         string `json:"role"`
	AuthorLabel  string `json:"author_label"`
	CreatedAt    string `json:"created_at"`
	Snippet      string `json:"snippet"`
}

// RecentThread summarizes a recently updated thread with its owning project.
type RecentThread struct {
	Scope          string `json:"scope,omitempty"`
	LastTurnStatus string `json:"last_turn_status,omitempty"`

	IsDefault     bool   `json:"is_default"`
	ID            string `json:"id"`
	ProjectID     string `json:"project_id"`
	ProjectName   string `json:"project_name"`
	Role          string `json:"role"`
	Title         string `json:"title"`
	Status        string `json:"status"`
	UnreadCount   int    `json:"unread_count"`
	WorkspaceMode string `json:"workspace_mode"`
	BranchName    string `json:"branch_name"`
	LastSummary   string `json:"last_summary,omitempty"`
	UpdatedAt     string `json:"updated_at"`
}

// GlobalMessageSearchResult identifies a matched message together with its owning project.
type GlobalMessageSearchResult struct {
	Scope       string `json:"scope,omitempty"`
	ProjectID   string `json:"project_id"`
	ProjectName string `json:"project_name"`
	MessageSearchResult
}

// GlobalSearchResults holds cross-project thread and message matches.
type GlobalSearchResults struct {
	Threads  []RecentThread              `json:"threads"`
	Messages []GlobalMessageSearchResult `json:"messages"`
}

// ReplyRef identifies an earlier message block quoted by a reply.
type ReplyRef struct {
	MessageID   string `json:"message_id"`
	BlockIndex  *int   `json:"block_index,omitempty"`
	Excerpt     string `json:"excerpt"`
	AuthorLabel string `json:"author_label,omitempty"`
}

// Clone returns a deep copy of the ReplyRef, or nil when r is nil.
func (r *ReplyRef) Clone() *ReplyRef {
	if r == nil {
		return nil
	}
	cloned := *r
	if r.BlockIndex != nil {
		idx := *r.BlockIndex
		cloned.BlockIndex = &idx
	}
	return &cloned
}

// WorkClock tracks interruptible waits on the live message. Only the resulting
// active duration is stored on a settled message.
type WorkClock struct {
	WaitStartedMS int64 `json:"wait_started_ms,omitempty"`
	WaitedMS      int64 `json:"waited_ms,omitempty"`
}

// Message represents a single persisted or streaming conversation message.
type Message struct {
	WorkClock
	Sequence          int64                 `json:"sequence,omitempty"`
	RuntimeNotice     *RuntimeNotice        `json:"runtime_notice,omitempty"`
	Cause             *RoutingCause         `json:"-"`
	ChoiceRequestID   string                `json:"choice_request_id,omitempty"`
	ChannelOrigin     *ChannelOrigin        `json:"channel_origin,omitempty"`
	ID                string                `json:"id"`
	ThreadID          string                `json:"thread_id"`
	Role              string                `json:"role"` // "user" | "assistant" | "system" | "worker_report" | "handoff"
	AuthorLabel       string                `json:"author_label"`
	Content           string                `json:"content"`
	HiddenContext     string                `json:"hidden_context,omitempty"`
	ReplyTo           *ReplyRef             `json:"reply_to,omitempty"`
	ToolCalls         []ToolCall            `json:"tool_calls"`
	ToolCallsCount    int                   `json:"tool_calls_count,omitempty"`
	ToolCallsOmitted  bool                  `json:"tool_calls_omitted,omitempty"`
	WorkTrace         []WorkTraceItem       `json:"work_trace,omitempty"`
	WorkedMS          int64                 `json:"worked_ms,omitempty"`
	DispatchedThreads []DispatchedThreadRef `json:"dispatched_threads,omitempty"`
	Usage             map[string]any        `json:"usage"`
	Attachments       []PublicAttachment    `json:"attachments"`
	Status            string                `json:"status"` // "streaming" | "done" | "error" | "interrupted"
	CreatedAt         string                `json:"created_at"`

	PeerOrigin *string        `json:"peer_origin,omitempty"` // assistant turn: originating local user message, empty for a peer question
	Peer       *PeerRef       `json:"peer,omitempty"`
	RemotePeer *RemotePeerRef `json:"remote_peer,omitempty"`

	// CoordinatorUpdateIDs are consumed atomically with the report transcript entry.
	CoordinatorUpdateIDs []string `json:"-"`
	ForwardedUserIntent  *bool    `json:"-"` // nil for legacy assignments
}

// QueuedTurn represents a queued or pending steered input for a thread.
type QueuedTurn struct {
	ChoiceRequestID   string         `json:"choice_request_id,omitempty"`
	SupersedeChoiceID string         `json:"-"`
	DependencyID      string         `json:"-"`
	Cause             *RoutingCause  `json:"-"`
	ChannelOrigin     *ChannelOrigin `json:"channel_origin,omitempty"`
	// Assignment fields are consumed with the initial enqueue, never on replay.
	AssignmentCoordinatorID string             `json:"-"`
	Adopt                   bool               `json:"-"`
	ID                      string             `json:"id"`
	ProjectID               string             `json:"project_id"`
	ThreadID                string             `json:"thread_id"`
	SenderRole              string             `json:"sender_role"`
	AuthorLabel             string             `json:"author_label"`
	Content                 string             `json:"content"`
	HiddenContext           string             `json:"-"`
	ForwardedUserIntent     *bool              `json:"-"`
	RequestID               string             `json:"-"`
	ReplyTo                 *ReplyRef          `json:"reply_to,omitempty"`
	AttachmentIDs           []string           `json:"attachment_ids"`
	Attachments             []PublicAttachment `json:"attachments"`
	Driver                  string             `json:"driver"`
	Model                   string             `json:"model"`
	Effort                  string             `json:"effort"`
	EffortSet               bool               `json:"effort_set,omitempty"`
	Mode                    string             `json:"mode"`
	NotifyCoordinatorOnDone bool               `json:"notify_coordinator_on_done"`
	CreatedAt               string             `json:"created_at"`
}

// PublicQueuedTurn is the browser-facing subset of a QueuedTurn.
type PublicQueuedTurn struct {
	ChoiceRequestID string             `json:"choice_request_id,omitempty"`
	ChannelOrigin   *ChannelOrigin     `json:"channel_origin,omitempty"`
	IsRequestReply  bool               `json:"is_request_reply,omitempty"`
	ID              string             `json:"id"`
	Content         string             `json:"content"`
	ReplyTo         *ReplyRef          `json:"reply_to,omitempty"`
	Attachments     []PublicAttachment `json:"attachments"`
	AuthorLabel     string             `json:"author_label"`
	SenderRole      string             `json:"sender_role"`
	Driver          string             `json:"driver"`
	Model           string             `json:"model"`
	Effort          string             `json:"effort,omitempty"`
	EffortSet       bool               `json:"effort_set,omitempty"`
	Mode            string             `json:"mode"`
	CreatedAt       string             `json:"created_at"`
}

// ThreadRequest tracks a worker handoff independently of its running turn.
type ThreadRequest struct {
	Choice            *ChoicePrompt  `json:"choice,omitempty"`
	Cause             *RoutingCause  `json:"-"`
	ChannelOrigin     *ChannelOrigin `json:"-"`
	Approval          *Approval      `json:"approval,omitempty"`
	ID                string         `json:"id"`
	ProjectID         string         `json:"project_id"`
	ThreadID          string         `json:"thread_id"`
	Kind              string         `json:"kind"`
	Action            string         `json:"action,omitempty"`
	Owner             string         `json:"owner"`
	Question          string         `json:"question"`
	SourceMessageID   string         `json:"source_message_id"`
	Status            string         `json:"status"`
	ResolutionSummary string         `json:"resolution_summary"`
	NotifyCoordinator bool           `json:"notify_coordinator"`
	CreatedAt         string         `json:"created_at"`
	UpdatedAt         string         `json:"updated_at"`
}

func (r *ThreadRequest) NeedsUserInput() bool {
	return r != nil && r.Owner == "user" && r.Status == "pending"
}

func (r *ThreadRequest) PendingCoordinatorHandoff() bool {
	return r != nil && r.Owner == "coordinator" && r.Status == "pending" && r.Approval == nil
}

// WorkerUpdatePayload carries report text and the originating request destination.
type WorkerUpdatePayload struct {
	Cause       *RoutingCause  `json:"cause,omitempty"`
	Origin      *ChannelOrigin `json:",omitempty"`
	Body        string
	WorkerTitle string
}

// PendingCoordinatorUpdate is an outbox entry waiting to enter the Coordinator transcript.
type PendingCoordinatorUpdate struct {
	ID, ProjectID, TargetThreadID, WorkerThreadID, RequestID, PayloadJSON, CreatedAt, DeliveryMessageID string
}

// MemoryItem represents an entry in Shared Project Memory.
type MemoryItem struct {
	ID             string `json:"id"`
	ProjectID      string `json:"project_id"`
	Category       string `json:"category"`
	Key            string `json:"key"`
	Content        string `json:"content"`
	AuthorThreadID string `json:"author_thread_id"`
	UpdatedAt      string `json:"updated_at"`
	Snippet        string `json:"snippet,omitempty"`
	Pinned         bool   `json:"pinned,omitempty"`
	SupersededBy   string `json:"superseded_by,omitempty"`
}

// MemoryPatch preserves snapshot metadata when an update omits it.
type MemoryPatch struct {
	Pinned       *bool   `json:"pinned"`
	SupersededBy *string `json:"superseded_by"`
}

// LibraryItem represents a note, uploaded document, or promoted artifact.
type LibraryItem struct {
	ID             string   `json:"id"`
	ProjectID      string   `json:"project_id"`
	Title          string   `json:"title"`
	Filename       string   `json:"filename"`
	Kind           string   `json:"kind"` // "note" | "upload" | "artifact" | "evidence"
	MimeType       string   `json:"mime_type"`
	SizeBytes      int64    `json:"size_bytes"`
	FilePath       string   `json:"file_path,omitempty"`
	ContentText    string   `json:"content_text,omitempty"`
	Preview        string   `json:"preview,omitempty"`
	Snippet        string   `json:"snippet,omitempty"`
	AuthorThreadID string   `json:"author_thread_id"`
	Tags           []string `json:"tags"`
	CreatedAt      string   `json:"created_at,omitempty"`
	UpdatedAt      string   `json:"updated_at"`
}

// DiffFileStat summarizes line additions/deletions for one changed file.
type DiffFileStat struct {
	Path      string `json:"path"`
	Additions int    `json:"additions"`
	Deletions int    `json:"deletions"`
	Untracked bool   `json:"untracked,omitempty"`
}

// DiffSummary is returned by worktree diff inspection endpoints and MCP tools.
type DiffSummary struct {
	IsGit        bool           `json:"is_git"`
	Branch       string         `json:"branch,omitempty"`
	BaseBranch   string         `json:"base_branch,omitempty"`
	AheadCommits int            `json:"ahead_commits"`
	Dirty        bool           `json:"dirty,omitempty"`
	Additions    int            `json:"additions"`
	Deletions    int            `json:"deletions"`
	Files        []DiffFileStat `json:"files"`
	Status       string         `json:"status"`
	Diff         string         `json:"diff"`
	Truncated    bool           `json:"truncated,omitempty"`
	Error        string         `json:"error,omitempty"`
}

// DiffStat is the lightweight branch/change summary returned by GET /api/threads/{id}/diff-stat.
type DiffStat struct {
	IsGit        bool   `json:"is_git"`
	Branch       string `json:"branch,omitempty"`
	BaseBranch   string `json:"base_branch,omitempty"`
	Additions    int    `json:"additions"`
	Deletions    int    `json:"deletions"`
	FilesChanged int    `json:"files_changed"`
	WorktreeMode string `json:"worktree_mode,omitempty"`
	Dirty        bool   `json:"dirty"`
	AheadCommits int    `json:"ahead_commits,omitempty"`
	Error        string `json:"error,omitempty"`
}

// GitActionResult is returned by commit and merge operations.
type GitActionResult struct {
	OK      bool   `json:"ok"`
	Message string `json:"message,omitempty"`
	Error   string `json:"error,omitempty"`
	Output  string `json:"output,omitempty"`
}

// Event is a normalized event broadcast over the internal EventBus and WebSockets.
type Event struct {
	Type  string         `json:"type"`
	Data  map[string]any `json:"data"`
	Epoch string         `json:"epoch,omitempty"`
	Seq   uint64         `json:"seq,omitempty"`
}

// DriverEvent is a normalized streaming event emitted by an AgentDriver.
type DriverEvent struct {
	Type string         // session_id | text_delta | text_replace | work_trace | work_wait | tool_start | tool_done | plan | usage | done | error
	Data map[string]any // payload fields matching Terrace's driver event protocol
}

// SandboxMount maps a system or operator-supplied CLI installation into a turn.
type SandboxMount struct {
	Source, Target string
}

// CommandSandbox describes a runner-owned process wrapper.
type CommandSandbox struct {
	CLIMounts         []SandboxMount
	PersistentSession bool
	// AttachmentDir is used only for supervisor-side inline image encoding.
	AttachmentDir string
	Binary        string
	Args          []string
	Home          string
}

// TurnRequest holds everything an AgentDriver needs to run one turn.
type TurnRequest struct {
	TurnIdentityToken string `json:"-"`
	// Only the trusted runner sets these on the private supervisor launch.
	BridgeRunner     bool             `json:",omitempty"`
	Sandbox          *CommandSandbox  `json:",omitempty"`
	ExecPolicy       *ExecutionPolicy `json:"exec_policy,omitempty"`
	ChatWebSearch    bool             `json:",omitempty"`
	Compact          bool
	ReadOnly         bool
	CanForwardAsk    bool
	SVP              bool
	ScheduledBrief   bool          // SVP wire compatibility
	Scheduled        ScheduledKind `json:",omitempty"`
	ScheduledCause   *RoutingCause `json:",omitempty"`
	PinRuntime       bool          `json:",omitempty"`
	ExternalReadOnly bool
	FederationTools  bool
	ChannelBound     bool
	ProjectID        string
	ThreadID         string
	Role             string // "coordinator" | "worker" | "chat"
	Model            string
	Effort           string `json:",omitempty"`
	Workdir          string
	ExtraDirs        []string
	Prompt           string
	TurnContext      string `json:",omitempty"`
	SystemContext    string
	RemoteSessionID  string
	CtxDir           string
	HubSock          string
	MCPToken         string // per-turn capability token for authenticated MCP bridge
	MCPBridgeCmd     []string
	Attachments      []Attachment
	UnrestrictedMode bool
	// AgyCatalogModel carries a known model resolved against the server's
	// catalog at turn start into RunTurn, including a detached supervisor,
	// which has its own process-local cache.
	AgyCatalogModel string              `json:",omitempty"`
	OnProcess       func(cmd *exec.Cmd) `json:"-"`
	// StartProcessGroup creates a group for one CLI attempt. The returned
	// cleanup function terminates the group and waits for its guardians.
	StartProcessGroup func() (pgid int, cleanup func(), err error) `json:"-"`
}

// Instruction prefixes the task with the runtime's sender and language metadata.
func (r TurnRequest) Instruction() string {
	if r.TurnContext == "" {
		return r.Prompt
	}
	return r.TurnContext + "\n\n" + r.Prompt
}

// AgentDriver defines the runtime contract for agy, codex, and claude CLIs.
type AgentDriver interface {
	Name() string
	SupportsNativeSteer() bool
	SteerActiveTurn(ctx context.Context, threadID, prompt string) (bool, error)
	RunTurn(ctx context.Context, req TurnRequest, emit func(DriverEvent)) error
}

// JanitorPlan is used only for managed background and operator cleanups.
type JanitorPlan struct {
	CopyPaths          []string
	AllowResolvedLocal bool
	Bundle             string
	DryRun             bool
	Archive            string
	Orphan             bool
	BeforeRemove       func() error
}
