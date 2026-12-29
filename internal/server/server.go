// Package server exposes Terrace's HTTP API, WebSocket stream, and embedded UI.
package server

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"regexp"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/lyu-xg/terrace"
	"github.com/lyu-xg/terrace/internal/bridge"
	"github.com/lyu-xg/terrace/internal/config"
	"github.com/lyu-xg/terrace/internal/db"
	"github.com/lyu-xg/terrace/internal/model"
	"github.com/lyu-xg/terrace/internal/notes"
	"github.com/lyu-xg/terrace/internal/notify"
	"github.com/lyu-xg/terrace/internal/orchestrator"
	"github.com/lyu-xg/terrace/internal/usage"
)

type Options struct {
	Bridges         *bridge.Server
	Config          *config.Config
	Store           model.Store
	Orchestrator    *orchestrator.Orchestrator
	Worktrees       model.WorktreeOps
	Bus             *orchestrator.EventBus
	StaticDir       string
	DevStaticDir    string
	Version         string
	AllowRemoteHost bool
	QuotaReader     *usage.QuotaReader
	// Notify sends Web Push notifications; nil disables them.
	Notify     *notify.Service
	Federation *Federation
}

type Server struct {
	guardMu         sync.Mutex
	globalSettings  globalInstructionsState
	bridges         *bridge.Server
	hygieneMu       sync.Mutex
	disk            diskState
	idleCompact     idleCompactState
	stt             sttState
	cfg             *config.Config
	store           model.Store
	orch            *orchestrator.Orchestrator
	worktrees       model.WorktreeOps
	bus             *orchestrator.EventBus
	auth            security
	quotas          *usage.QuotaReader
	notify          *notify.Service
	federation      *Federation
	ledgerBudget    time.Duration
	static          *staticAssets
	version         string
	handler         http.Handler
	workspaceMu     sync.Mutex
	fileMu          sync.Mutex
	projectMu       sync.Mutex
	defaultWarnings sync.Map // roles with a reported unavailable instance default
	createKeys      projectCreateKeys
	notes           *notes.Store
	threadMu        sync.Mutex
	projectThreadMu map[string]*sync.Mutex
	webSocketsMu    sync.Mutex
	webSockets      sync.WaitGroup
	wsContext       context.Context
	stopSockets     context.CancelFunc
}

func New(options Options) (*Server, error) {
	if options.Config == nil || options.Store == nil || options.Orchestrator == nil || options.Worktrees == nil || options.Bus == nil {
		return nil, errors.New("server requires configuration, store, orchestrator, worktrees, and event bus")
	}
	auth, err := newSecurity(options.Config)
	if err != nil {
		return nil, err
	}
	auth.allowRemoteHost = options.AllowRemoteHost
	if options.Config.FederationEnabled != (options.Federation != nil) {
		return nil, errors.New("federation service and configuration disagree")
	}
	if options.Federation != nil {
		auth.federationMux = options.Federation.gateway()
	}
	staticDir := options.StaticDir
	if staticDir == "" {
		staticDir = options.DevStaticDir
	}
	if staticDir == "" {
		staticDir = options.Config.StaticDir
	}
	var assetsFS fs.FS
	liveStatic := staticDir != ""
	if liveStatic {
		assetsFS = os.DirFS(staticDir)
	} else {
		assetsFS, err = fs.Sub(terrace.StaticFS, "static")
		if err != nil {
			return nil, err
		}
	}
	assets, err := newStaticAssets(assetsFS, liveStatic)
	if err != nil {
		return nil, err
	}
	quotas := options.QuotaReader
	if quotas == nil {
		quotas = hostQuotaReader(options.Config)
	}
	if options.Orchestrator != nil {
		options.Orchestrator.SetQuotaReader(quotas)
	}
	version := options.Version
	if version == "" {
		version = defaultBuildVersion()
	}
	s := &Server{
		bridges: options.Bridges,
		cfg:     options.Config, store: options.Store, orch: options.Orchestrator,
		worktrees: options.Worktrees, bus: options.Bus, auth: auth, quotas: quotas,
		static: assets, version: version, notify: options.Notify, federation: options.Federation,
	}
	// Share the orchestrator's store so HTTP and MCP use one write lock. Test
	// fixtures that give the orchestrator no notes directory get their own.
	s.notes = options.Orchestrator.NotesStore()
	if s.notes.Dir() != options.Config.NotesDir {
		s.notes = notes.New(options.Config.NotesDir)
	}
	s.wsContext, s.stopSockets = context.WithCancel(context.Background())
	mux := http.NewServeMux()
	s.routes(mux)
	if s.federation != nil {
		s.federationAdminRoutes(mux)
		s.federation.Inbound = federationReceiver{s.orch}
		s.orch.StartFederation(s.federation.store, s.federation.identity.InstanceID(), s.federation.sendMessage)
	}

	mux.HandleFunc("GET /ws", s.websocket)
	mux.HandleFunc("GET /ws/chat", s.websocket)
	mux.HandleFunc("GET /{$}", s.static.serveIndex)
	mux.HandleFunc("GET /sw.js", s.serveServiceWorker)
	mux.HandleFunc("GET /static/{asset...}", func(w http.ResponseWriter, r *http.Request) {
		s.static.serveAsset(w, r, r.PathValue("asset"))
	})
	mux.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
		// The method-qualified routes sit above this catch-all. Preserve 405
		// and Allow for recognized API paths, with the browser's JSON shape.
		var allowed []string
		for _, method := range []string{"GET", "HEAD", "POST", "PUT", "PATCH", "DELETE"} {
			probe := r.Clone(r.Context())
			probe.Method = method
			if _, pattern := mux.Handler(probe); pattern != "/api/" && pattern != "" {
				allowed = append(allowed, method)
			}
		}
		if len(allowed) != 0 {
			w.Header().Set("Allow", strings.Join(allowed, ", "))
			writeError(w, r, failure(http.StatusMethodNotAllowed, "Method Not Allowed"))
			return
		}
		writeError(w, r, failure(http.StatusNotFound, "Not Found"))
	})
	s.handler = auth.guard(gzipMiddleware(mux))
	return s, nil
}

func defaultBuildVersion() string {
	if build, ok := debug.ReadBuildInfo(); ok && build.Main.Version != "" {
		return build.Main.Version
	}
	return "(devel)"
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.handler.ServeHTTP(w, r)
}

// Shutdown closes upgraded connections, which net/http.Shutdown cannot see.
func (s *Server) Shutdown(ctx context.Context) error {
	s.webSocketsMu.Lock()
	s.stopSockets()
	s.webSocketsMu.Unlock()
	if err := s.orch.StopFederation(ctx); err != nil {
		return err
	}
	done := make(chan struct{})
	go func() {
		s.webSockets.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *Server) websocket(w http.ResponseWriter, r *http.Request) {
	s.webSocketsMu.Lock()
	if s.wsContext.Err() != nil {
		s.webSocketsMu.Unlock()
		writeError(w, r, failure(http.StatusServiceUnavailable, "Server is shutting down"))
		return
	}
	s.webSockets.Add(1)
	s.webSocketsMu.Unlock()
	defer s.webSockets.Done()

	// The HTTP guard validates Origin against the configured public origin.
	query := r.URL.Query()
	epoch := query.Get("epoch")
	afterSeq, err := strconv.ParseUint(query.Get("after_seq"), 10, 64)
	if err != nil {
		epoch = ""
	}
	bus := s.bus
	chat := r.URL.Path == "/ws/chat"
	if chat {
		bus = s.orch.ChatBus()
	}
	status, replay, events, unsubscribe := bus.SubscribeAfter(epoch, afterSeq)
	defer unsubscribe()
	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
	if err != nil {
		return
	}
	defer conn.CloseNow()
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	conn.SetReadLimit(4096)
	pongs := make(chan struct{}, 1)
	// Presence counts only for a direct SSO user, the owner of push devices.
	var presence *notify.Presence
	var presenceSubject, presenceConn string
	if subject, err := s.notifyActor(r); err == nil && !chat {
		presence, presenceSubject, presenceConn = s.notify.Presence(), subject, rand.Text()
	}
	go func() {
		defer cancel()
		// Only this goroutine updates presence, so dropping here cannot race
		// a late Update that would leave the closed tab counted as present.
		if presence != nil {
			defer presence.Drop(presenceConn)
		}
		for {
			// The browser periodically sends a text heartbeat ("ping").
			// Read with r.Context() so server shutdown sends StatusGoingAway cleanly
			// instead of aborting the connection on ctx cancellation.
			msgType, payload, err := conn.Read(r.Context())
			if err != nil {
				return
			}
			if msgType == websocket.MessageText && isHeartbeatPing(payload) {
				select {
				case pongs <- struct{}{}:
				default:
				}
			} else if report, ok := presenceReport(msgType, payload); ok && presence != nil {
				presence.Update(presenceConn, presenceSubject, report, time.Now())
			}
		}
	}()
	stop := context.AfterFunc(s.wsContext, cancel)
	defer stop()
	write := func(frame any) error {
		// Apply the same boundary to live events and reconnect replays.
		if ev, ok := frame.(model.Event); ok && !chat {
			data, err := s.browserThreadData("", ev.Data)
			if err != nil {
				return err
			}
			ev.Data = data
			frame = ev
		}
		// Derive writeCtx from r.Context() instead of ctx: coder/websocket closes
		// the underlying connection without a close frame whenever a Write context
		// is cancelled, which would race with an in-flight write during Shutdown
		// and prevent delivering StatusGoingAway.
		writeCtx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		return wsjson.Write(writeCtx, conn, frame)
	}
	closeForShutdown := func() bool {
		if s.wsContext.Err() != nil {
			conn.Close(websocket.StatusGoingAway, "server shutdown")
			return true
		}
		return false
	}
	if closeForShutdown() {
		return
	}
	type wsHelloData struct {
		orchestrator.ReplayStatus
		Version       string `json:"version,omitempty"`
		StaticVersion string `json:"static_version"`
	}
	if err := write(struct {
		Type string      `json:"type"`
		Data wsHelloData `json:"data"`
	}{
		Type: "ws.hello",
		Data: wsHelloData{
			ReplayStatus:  status,
			Version:       s.version,
			StaticVersion: s.static.StaticVersion(),
		},
	}); err != nil {
		return
	}
	if closeForShutdown() {
		return
	}
	for _, event := range replay {
		if closeForShutdown() {
			return
		}
		if err := write(event); err != nil {
			return
		}
	}
	for {
		if closeForShutdown() || ctx.Err() != nil {
			return
		}
		select {
		case <-ctx.Done():
			closeForShutdown()
			return
		case <-pongs:
			if err := write(struct {
				Type  string `json:"type"`
				Epoch string `json:"epoch,omitempty"`
			}{
				Type:  "pong",
				Epoch: status.Epoch,
			}); err != nil {
				return
			}
		case event, ok := <-events:
			if !ok {
				conn.Close(websocket.StatusTryAgainLater, "event stream overflow; reconnect to resync")
				return
			}
			if err := write(event); err != nil {
				return
			}
		}
	}
}

// Match THREAD_ID in static/app/state.js.
var presenceThreadID = regexp.MustCompile(`^thr_[a-zA-Z0-9_-]{4,48}$`)

// presenceReport parses {"type":"presence",...} frames from the page.
func presenceReport(msgType websocket.MessageType, payload []byte) (notify.PresenceReport, bool) {
	var frame struct {
		Type string `json:"type"`
		notify.PresenceReport
	}
	if msgType != websocket.MessageText || len(payload) == 0 || payload[0] != '{' ||
		json.Unmarshal(payload, &frame) != nil || frame.Type != "presence" {
		return notify.PresenceReport{}, false
	}
	// Reuse the slice so even an entirely filtered list stays distinct from
	// an omitted list, which indicates a legacy client.
	ids := frame.ThreadIDs[:0]
	for _, id := range frame.ThreadIDs {
		if presenceThreadID.MatchString(id) && !slices.Contains(ids, id) {
			ids = append(ids, id)
			if len(ids) == 8 {
				break
			}
		}
	}
	frame.ThreadIDs = ids
	return frame.PresenceReport, true
}

func isHeartbeatPing(payload []byte) bool {
	trimmed := strings.TrimSpace(string(payload))
	if trimmed == "ping" {
		return true
	}
	if len(trimmed) > 0 && trimmed[0] == '{' {
		var frame struct {
			Type string `json:"type"`
		}
		if json.Unmarshal([]byte(trimmed), &frame) == nil {
			return frame.Type == "ping" || frame.Type == "ws.ping"
		}
	}
	return false
}

type response = map[string]any
type endpoint func(http.ResponseWriter, *http.Request) (any, error)

func route(mux *http.ServeMux, pattern string, handle endpoint) {
	mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("project_id") == model.ChatProjectID || strings.HasPrefix(r.PathValue("thread_id"), "chat_") {
			writeError(w, r, notFound("Not found"))
			return
		}
		value, err := handle(w, r)
		if err != nil {
			writeError(w, r, err)
		} else if value != nil {
			writeJSON(w, http.StatusOK, value)
		}
	})
}

type apiError struct {
	status int
	detail string
	fields response
}

func (e *apiError) Error() string { return e.detail }

func failure(status int, detail string) error {
	return &apiError{status: status, detail: detail}
}

func badRequest(detail string) error { return failure(http.StatusBadRequest, detail) }
func notFound(detail string) error   { return failure(http.StatusNotFound, detail) }
func conflict(detail string) error   { return failure(http.StatusConflict, detail) }
func forbidden(detail string) error  { return failure(http.StatusForbidden, detail) }

func writeError(w http.ResponseWriter, r *http.Request, err error) {
	// A disconnected client cannot receive an error response.
	if cause := r.Context().Err(); cause != nil && errors.Is(err, cause) {
		return
	}
	var api *apiError
	var tooLarge *http.MaxBytesError
	var stale *model.ApprovalStaleError
	switch {
	case errors.As(err, &stale):
		body := response{"error": stale.Error(), "detail": stale.Error(), "code": "approval_stale", "reason": stale.Reason}
		if stale.Reason == "branch_head_changed" {
			body["expected_head"], body["current_head"] = stale.ExpectedHead, stale.CurrentHead
		} else {
			body["latest_message_id"] = stale.LatestMessageID
		}
		writeJSON(w, http.StatusConflict, body)
	case errors.As(err, &api):
		body := response{"detail": api.detail}
		for key, value := range api.fields {
			body[key] = value
		}
		writeJSON(w, api.status, body)
	case errors.Is(err, orchestrator.ErrChatImages):
		writeJSON(w, http.StatusUnprocessableEntity, response{"detail": err.Error()})
	case errors.Is(err, model.ErrFederationSSO):
		writeJSON(w, http.StatusForbidden, response{"detail": err.Error()})
	case errors.As(err, &tooLarge):
		writeJSON(w, http.StatusRequestEntityTooLarge, response{"detail": "Request body is too large"})
	case errors.Is(err, orchestrator.ErrChatAttachment), errors.Is(err, model.ErrComparisonNotFound), errors.Is(err, orchestrator.ErrQueueNotFound), errors.Is(err, orchestrator.ErrThreadNotFound),
		errors.Is(err, orchestrator.ErrProjectNotFound), errors.Is(err, db.ErrMessageNotFound),
		errors.Is(err, model.ErrApprovalRuleMissing):
		writeJSON(w, http.StatusNotFound, response{"detail": err.Error()})
	case errors.Is(err, orchestrator.ErrChatInput), errors.Is(err, model.ErrComparisonInvalid), errors.Is(err, model.ErrComparisonWinner),
		errors.Is(err, model.ErrInvalidChoice), errors.Is(err, orchestrator.ErrInvalidForkSource), errors.Is(err, orchestrator.ErrDriverUnavailable),
		errors.Is(err, orchestrator.ErrInvalidMode), errors.Is(err, orchestrator.ErrInvalidWorkspaceMode),
		errors.Is(err, orchestrator.ErrBridgeRuntime), errors.Is(err, orchestrator.ErrInvalidEffort), errors.Is(err, model.ErrInvalidHandle), errors.Is(err, model.ErrInvalidCharter),
		errors.Is(err, orchestrator.ErrInvalidQueueContent), errors.Is(err, orchestrator.ErrInvalidWorkerRepo), errors.Is(err, orchestrator.ErrInvalidWorkerSubdir), errors.Is(err, db.ErrInvalidProjectOrder):
		writeJSON(w, http.StatusBadRequest, response{"detail": err.Error()})
	case errors.Is(err, orchestrator.ErrChatBusy), errors.Is(err, orchestrator.ErrGuardPaused), errors.Is(err, model.ErrCompactConflict), errors.Is(err, model.ErrComparisonState), errors.Is(err, model.ErrChannelMessageImmutable), errors.Is(err, orchestrator.ErrWorktreeCreation), errors.Is(err, db.ErrAttachmentQueued), errors.Is(err, db.ErrAttachmentUnavailable),
		errors.Is(err, model.ErrRequestUnavailable), errors.Is(err, orchestrator.ErrOpenRequest), errors.Is(err, model.ErrCoordinatorInUse), errors.Is(err, model.ErrDefaultCoordinator),
		errors.Is(err, model.ErrRepoConflict), errors.Is(err, model.ErrRepoInUse), errors.Is(err, model.ErrDefaultRepo), errors.Is(err, model.ErrRepoChanged), errors.Is(err, model.ErrWorkerRepoUnavailable),
		errors.Is(err, orchestrator.ErrBranchBusy), errors.Is(err, orchestrator.ErrWorktreeCleaned), errors.Is(err, orchestrator.ErrWorktreeRetained),
		errors.Is(err, model.ErrApprovalUnavailable), errors.Is(err, model.ErrApprovalConflict), errors.Is(err, model.ErrHandleTaken),
		errors.Is(err, model.ErrSteerDeliveryUnknown):
		writeJSON(w, http.StatusConflict, response{"detail": err.Error()})
	case errors.Is(err, orchestrator.ErrClosed):
		writeJSON(w, http.StatusServiceUnavailable, response{"detail": err.Error()})
	default:
		slog.Error("HTTP request failed", "method", r.Method, "path", r.URL.Path, "error", err)
		writeJSON(w, http.StatusInternalServerError, response{"detail": "Internal server error"})
	}
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(value); err != nil {
		slog.Debug("write JSON response", "error", err)
	}
}

func decodeBody(w http.ResponseWriter, r *http.Request, target any, limit int64, optional bool) error {
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, limit))
	var raw json.RawMessage
	if err := d.Decode(&raw); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			return err
		}
		if errors.Is(err, io.EOF) && optional {
			return nil
		}
		return badRequest("Invalid JSON request body")
	}
	if len(raw) == 0 || raw[0] != '{' || json.Unmarshal(raw, target) != nil {
		return badRequest("Invalid JSON request body")
	}
	var extra json.RawMessage
	if err := d.Decode(&extra); err != io.EOF {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			return err
		}
		return badRequest("Expected a single JSON object")
	}
	return nil
}

const jsonLimit = 1 << 20

func projectID(r *http.Request) string { return r.PathValue("project_id") }
func threadID(r *http.Request) string  { return r.PathValue("thread_id") }

func require[T any](record *T, err error, detail string) (*T, error) {
	if err == nil && record == nil {
		err = notFound(detail)
	}
	return record, err
}

func (s *Server) project(r *http.Request) (*model.Project, error) {
	p, err := s.store.GetWorkspaceProject(projectID(r))
	return require(p, err, "Project not found")
}

func (s *Server) thread(r *http.Request) (*model.Thread, error) {
	t, err := s.store.GetWorkspaceThread(threadID(r))
	return require(t, err, "Thread not found")
}

func defaultBool(value *bool) bool { return value == nil || *value }

func (s *Server) routes(mux *http.ServeMux) {
	s.chatRoutes(mux)
	s.scheduleRoutes(mux)
	threadRoute := func(pattern string, handle endpoint) {
		route(mux, pattern, func(w http.ResponseWriter, r *http.Request) (any, error) {
			result, err := handle(w, r)
			data, ok := result.(response)
			if !ok || err != nil {
				return result, err
			}
			return s.browserThreadData(threadID(r), data)
		})
	}
	route(mux, "GET /healthz", func(http.ResponseWriter, *http.Request) (any, error) {
		return response{
			"status":         "ok",
			"version":        s.version,
			"static_version": s.static.StaticVersion(),
		}, nil
	})
	s.bindingRoutes(mux, true)
	s.notifyRoutes(mux)
	s.diskRoutes(mux)
	s.idleCompactRoutes(mux)
	s.sttRoutes(mux)
	s.guardRoutes(mux)
	s.globalInstructionsRoutes(mux)
	s.hygieneRoutes(mux)
	route(mux, "GET /api/meta", s.meta)
	route(mux, "GET /api/capabilities", s.capabilities)
	route(mux, "GET /api/config", s.getConfig)
	route(mux, "GET /api/usage", s.getUsage)
	route(mux, "GET /api/fs/suggest", s.suggestWorkspaces)
	route(mux, "POST /api/fs/workspaces", s.createWorkspaceRoute)
	route(mux, "GET /api/projects", s.listProjects)
	route(mux, "POST /api/projects", s.createProject)
	route(mux, "PUT /api/projects/reorder", s.reorderProjects)
	route(mux, "PUT /api/projects/approval-mode", s.updateAllProjectsApprovalMode)
	route(mux, "PUT /api/projects/runtime", s.updateAllProjectsRuntime)
	s.bridgeRoutes(mux, false)
	route(mux, "GET /api/projects/{project_id}", s.getProject)
	route(mux, "GET /api/projects/{project_id}/activity", s.getProjectActivity)
	route(mux, "PATCH /api/projects/{project_id}", s.updateProject)
	route(mux, "DELETE /api/projects/{project_id}", s.deleteProject)
	route(mux, "GET /api/projects/{project_id}/repos", s.listProjectRepos)
	route(mux, "POST /api/projects/{project_id}/repos", s.createProjectRepo)
	route(mux, "PATCH /api/projects/{project_id}/repos/{repo_id}", s.patchProjectRepo)
	route(mux, "DELETE /api/projects/{project_id}/repos/{repo_id}", s.deleteProjectRepo)
	route(mux, "POST /api/projects/{project_id}/repos/{repo_id}/default", s.setDefaultProjectRepo)
	route(mux, "GET /api/projects/{project_id}/approval-rules", s.listApprovalRules)
	route(mux, "POST /api/projects/{project_id}/approval-rules", s.createApprovalRule)
	route(mux, "DELETE /api/projects/{project_id}/approval-rules/{rule_id}", s.revokeApprovalRule)
	route(mux, "GET /api/projects/{project_id}/comparisons", s.listComparisons)
	route(mux, "POST /api/projects/{project_id}/comparisons", s.createComparison)
	route(mux, "GET /api/comparisons/{id}", s.getComparison)
	route(mux, "POST /api/comparisons/{id}/reveal", s.revealComparison)
	route(mux, "POST /api/comparisons/{id}/resolve", s.resolveComparison)
	route(mux, "POST /api/comparisons/{id}/cancel", s.cancelComparison)
	route(mux, "GET /api/projects/{project_id}/threads", s.listThreads)
	route(mux, "GET /api/projects/{project_id}/search", s.searchProjectMessages)
	route(mux, "POST /api/projects/{project_id}/threads", s.createThread)
	route(mux, "POST /api/projects/{project_id}/coordinators", s.createCoordinator)
	route(mux, "POST /api/projects/{project_id}/resolve-done", s.resolveDone)
	route(mux, "GET /api/threads/recent", s.listRecentThreads)
	route(mux, "GET /api/overview/tasks", s.tasksOverview)
	route(mux, "GET /api/search", s.searchGlobal)
	threadRoute("GET /api/threads/{thread_id}", s.getThread)
	threadRoute("GET /api/threads/{thread_id}/messages", s.listThreadMessages)
	threadRoute("POST /api/threads/{thread_id}/read", s.markThreadRead)
	threadRoute("PATCH /api/threads/{thread_id}", s.patchThread)
	threadRoute("POST /api/threads/{thread_id}/messages", s.sendMessage)
	threadRoute("POST /api/threads/{thread_id}/explain-worker", s.explainWorker)
	threadRoute("POST /api/threads/{thread_id}/requests/{request_id}/dismiss", s.dismissRequest)
	threadRoute("POST /api/threads/{thread_id}/choices/{request_id}/answer", s.answerChoice)
	threadRoute("POST /api/threads/{thread_id}/approvals/{request_id}/decision", s.decideApproval)
	threadRoute("GET /api/threads/{thread_id}/messages/{message_id}", s.getThreadMessage)
	threadRoute("GET /api/threads/{thread_id}/messages/{message_id}/tool-calls", s.getThreadToolCalls)
	threadRoute("GET /api/threads/{thread_id}/queue", s.listQueue)
	threadRoute("PATCH /api/threads/{thread_id}/queue/{queue_id}", s.updateQueue)
	threadRoute("DELETE /api/threads/{thread_id}/queue/{queue_id}", s.deleteQueue)
	threadRoute("POST /api/threads/{thread_id}/queue/{queue_id}/steer", s.steerQueue)
	threadRoute("POST /api/threads/{thread_id}/queue/run-next", s.runQueue)
	threadRoute("POST /api/threads/{thread_id}/cancel", s.cancelThread)
	threadRoute("POST /api/threads/{thread_id}/fork", s.forkCoordinator)
	threadRoute("POST /api/threads/{thread_id}/compact", s.compactThread)
	threadRoute("POST /api/threads/{thread_id}/reset", lifecycle(s.orch.ResetThreadSession, notFound("Thread not found")))
	threadRoute("POST /api/threads/{thread_id}/resolve", s.resolveThread)
	threadRoute("POST /api/threads/{thread_id}/reopen", lifecycle(s.orch.ReopenThread, notFound("Thread not found")))
	threadRoute("DELETE /api/threads/{thread_id}", s.deleteThread)
	threadRoute("GET /api/threads/{thread_id}/export", s.exportThread)
	threadRoute("GET /api/threads/{thread_id}/diff", s.diffThread)
	threadRoute("GET /api/threads/{thread_id}/diff-stat", s.diffStatThread)
	threadRoute("POST /api/threads/{thread_id}/commit", s.commitThread)
	threadRoute("GET /api/threads/{thread_id}/review", s.threadReview)
	route(mux, "GET /api/projects/{project_id}/reviews", s.projectReviews)
	threadRoute("POST /api/threads/{thread_id}/checks", s.runBranchCheck)
	threadRoute("POST /api/threads/{thread_id}/checks/run", s.runBranchCheck)
	threadRoute("POST /api/threads/{thread_id}/land", s.landThread)
	threadRoute("POST /api/threads/{thread_id}/land/cleanup", s.cleanupLanded)
	route(mux, "GET /api/projects/{project_id}/memory", s.listMemory)
	route(mux, "POST /api/projects/{project_id}/memory", s.upsertMemory)
	route(mux, "DELETE /api/projects/{project_id}/memory/{item_id}", s.deleteMemory)
	route(mux, "GET /api/projects/{project_id}/library", s.listLibrary)
	route(mux, "GET /api/projects/{project_id}/library/{item_id}", s.getLibrary)
	route(mux, "POST /api/projects/{project_id}/library/note", s.addLibraryNote)
	route(mux, "POST /api/projects/{project_id}/library/upload", s.uploadLibrary)
	route(mux, "GET /api/projects/{project_id}/library/{item_id}/download", s.downloadLibrary)
	route(mux, "DELETE /api/projects/{project_id}/library/{item_id}", s.deleteLibrary)
	route(mux, "GET /api/projects/{project_id}/tasks", s.projectTasks)
	route(mux, "POST /api/projects/{project_id}/tasks", s.projectTasks)
	route(mux, "GET /api/projects/{project_id}/tasks/{task_id}", s.projectTasks)
	route(mux, "POST /api/projects/{project_id}/tasks/{task_id}/start", s.projectTasks)
	route(mux, "POST /api/projects/{project_id}/tasks/{task_id}/cancel", s.projectTasks)
	route(mux, "POST /api/projects/{project_id}/tasks/{task_id}/resume", s.projectTasks)
	route(mux, "GET /api/projects/{project_id}/board", s.getBoard)
	route(mux, "PUT /api/projects/{project_id}/board", s.updateBoard)
	route(mux, "GET /api/projects/{project_id}/notes", s.listNotes)
	route(mux, "POST /api/projects/{project_id}/notes", s.createNote)
	route(mux, "GET /api/projects/{project_id}/notes/{slug}", s.getNote)
	route(mux, "PUT /api/projects/{project_id}/notes/{slug}", s.updateNote)
	route(mux, "PATCH /api/projects/{project_id}/notes/{slug}", s.renameNote)
	route(mux, "DELETE /api/projects/{project_id}/notes/{slug}", s.deleteNote)
	route(mux, "GET /api/projects/{project_id}/uploads", s.listUploads)
	route(mux, "POST /api/projects/{project_id}/uploads", s.uploadAttachment)
	route(mux, "GET /api/projects/{project_id}/uploads/{attachment_id}", s.downloadAttachment)
	route(mux, "DELETE /api/projects/{project_id}/uploads/{attachment_id}", s.deleteAttachment)
	route(mux, "GET /api/projects/{project_id}/files/info", s.fileInfo)
	route(mux, "GET /api/projects/{project_id}/files/raw", s.fileRaw)
	route(mux, "PUT /api/projects/{project_id}/files/content", s.writeFile)
	route(mux, "GET /api/projects/{project_id}/files/list", s.listFiles)
}

func (s *Server) meta(_ http.ResponseWriter, r *http.Request) (any, error) {
	user, sub := s.auth.identity(r)
	_, approvalErr := s.approvalActor(r)
	_, federationErr := s.federationActor(r)
	_, pushErr := s.notifyActor(r)
	if user == "" {
		user = "dev-local"
	}
	if sub == "" {
		sub = "local-dev"
	}
	refresh := slices.Contains([]string{"1", "true", "yes", "on"}, r.URL.Query().Get("refresh_models"))
	catalog, unavailable, err := s.projectCatalog(refresh)
	if err != nil {
		return nil, err
	}
	return response{
		"user": user, "sub": sub, "catalog": catalog, "chat_capabilities": s.chatCapabilities(),
		"default_unavailable": unavailable,
		"efforts":             catalogEfforts(catalog),
		"voice_input":         s.voiceInputAvailable(),
		"federation_enabled":  s.federation != nil,
		"federation_admin":    federationErr == nil,
		"housekeeping":        s.isInstanceOwner(r, instanceOwnerSubject()),
		"approval_decisions":  approvalErr == nil, "web_push": pushErr == nil, "file_scope": s.cfg.FileScope, "unrestricted_agents": s.cfg.UnrestrictedAgents, "bulk_resolve": true, "project_repos": true, "branch_review": true,
	}, nil
}

func catalogEfforts(catalog config.ModelCatalog) map[string][]string {
	efforts := make(map[string][]string, len(catalog.Drivers))
	for _, driver := range catalog.Drivers {
		efforts[driver.ID] = driver.Efforts
	}
	return efforts
}

func (s *Server) getConfig(_ http.ResponseWriter, r *http.Request) (any, error) {
	refresh := slices.Contains([]string{"1", "true", "yes", "on"}, r.URL.Query().Get("refresh_models"))
	catalog, _, err := s.projectCatalog(refresh)
	if err != nil {
		return nil, err
	}
	return response{
		"catalog":             catalog,
		"efforts":             catalogEfforts(catalog),
		"voice_input":         s.voiceInputAvailable(),
		"file_scope":          s.cfg.FileScope,
		"unrestricted_agents": s.cfg.UnrestrictedAgents,
	}, nil
}
