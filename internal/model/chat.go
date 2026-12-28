package model

import "errors"

var ErrAttachmentUnavailable = errors.New("A message attachment is no longer available")

const ChatProjectID = "prj_system_chat"

// ChatThread is the public chat shape. Private continuation state never goes on the wire.
type ChatThread struct {
	ID                string      `json:"id"`
	Kind              string      `json:"kind"`
	Role              string      `json:"role"`
	ProjectID         string      `json:"project_id"`
	Title             string      `json:"title"`
	Driver            string      `json:"driver"`
	Model             string      `json:"model"`
	Effort            string      `json:"effort"`
	WebSearch         bool        `json:"web_search"`
	Pinned            bool        `json:"pinned"`
	PinnedAt          *string     `json:"pinned_at"`
	Status            string      `json:"status"`
	IsRunning         bool        `json:"is_running"`
	MessageCount      int         `json:"message_count"`
	TotalInputTokens  int         `json:"total_input_tokens"`
	TotalOutputTokens int         `json:"total_output_tokens"`
	ContextUsage      ChatContext `json:"context_usage"`
	CreatedAt         string      `json:"created_at"`
	UpdatedAt         string      `json:"updated_at"`
	RemoteSessionID   string      `json:"-"`
	Summary           string      `json:"-"`
	HistoryAfter      string      `json:"-"`
}

type ChatContext struct {
	Tokens int `json:"context_tokens"`
	Window int `json:"context_window"`
}

type ChatStart struct {
	Thread          ChatThread
	User, Assistant Message
}

type PromotedChat struct {
	Project     *Project     `json:"project"`
	Coordinator *Thread      `json:"coordinator"`
	LibraryItem *LibraryItem `json:"library_item"`
}

type ChatStore interface {
	ListChatAttachments(string) ([]Attachment, error)
	PromoteChat(string, Project, LibraryItem, []Attachment, bool) (PromotedChat, error)
	EnqueueChatTurn(QueuedTurn, *ChatThread) (*ChatThread, error)
	PeekChatTurn(string) (*QueuedTurn, error)
	DeleteChatTurn(string, string) (bool, error)
	InterruptChat(string) error
	BeginChatTurn(ChatThread, Message, bool) (ChatStart, error)
	GetWorkspaceProject(string) (*Project, error)
	GetWorkspaceThread(string) (*Thread, error)
	CreateChatThread(ChatThread) (*ChatThread, error)
	GetChatThread(string) (*ChatThread, error)
	ListChatThreads() ([]ChatThread, error)
	UpdateChatThread(ChatThread) (*ChatThread, error)
	DeleteChatThread(string) (bool, error)
	GetChatAttachments(string, []string) ([]Attachment, error)
	SearchChatThreads(string, int) (GlobalSearchResults, error)
	SearchGlobalScope(string, string, bool, int, string) (GlobalSearchResults, error)
}

func (a Attachment) ChatURL() string { return "/api/chats/" + a.ThreadID + "/uploads/" + a.ID }
