package execrun

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/lyu-xg/terrace/internal/config"
	"github.com/lyu-xg/terrace/internal/model"
	"github.com/lyu-xg/terrace/internal/orchestrator"
)

const (
	remoteRequestTimeout    = 30 * time.Second
	remoteWSDialTimeout     = 10 * time.Second
	remoteMaxResponseBytes  = 16 * 1024 * 1024
	remotePollInterval      = 120 * time.Millisecond
	remoteMaxConsecPollErrs = 4
	remoteStreamDrainGrace  = 35 * time.Millisecond
)

type serverEndpoint struct {
	display    string
	isUnix     bool
	socketPath string
	baseHTTP   string
	baseWS     string
}

func parseServerEndpoint(raw string) (serverEndpoint, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return serverEndpoint{}, errors.New("--server target cannot be empty")
	}
	if strings.HasPrefix(trimmed, "unix://") {
		sock := strings.TrimPrefix(trimmed, "unix://")
		if strings.TrimSpace(sock) == "" {
			return serverEndpoint{}, fmt.Errorf("invalid --server %q (missing Unix socket path)", raw)
		}
		absSock, err := resolvePath(sock)
		if err != nil {
			return serverEndpoint{}, fmt.Errorf("resolve --server socket %q: %w", raw, err)
		}
		return serverEndpoint{
			display:    trimmed,
			isUnix:     true,
			socketPath: absSock,
			baseHTTP:   "http://unix",
			baseWS:     "ws://unix",
		}, nil
	}
	if strings.HasPrefix(trimmed, "unix:") {
		sock := strings.TrimPrefix(trimmed, "unix:")
		if strings.TrimSpace(sock) == "" {
			return serverEndpoint{}, fmt.Errorf("invalid --server %q (missing Unix socket path)", raw)
		}
		absSock, err := resolvePath(sock)
		if err != nil {
			return serverEndpoint{}, fmt.Errorf("resolve --server socket %q: %w", raw, err)
		}
		return serverEndpoint{
			display:    trimmed,
			isUnix:     true,
			socketPath: absSock,
			baseHTTP:   "http://unix",
			baseWS:     "ws://unix",
		}, nil
	}
	if strings.Contains(trimmed, "://") {
		u, err := url.Parse(trimmed)
		if err != nil {
			return serverEndpoint{}, fmt.Errorf("invalid --server URL: %w", err)
		}
		scheme := strings.ToLower(u.Scheme)
		if scheme != "http" && scheme != "https" {
			return serverEndpoint{}, fmt.Errorf("unsupported --server scheme %q (expected http://, https://, unix://, or a Unix socket path)", u.Scheme)
		}
		if strings.TrimSpace(u.Host) == "" {
			return serverEndpoint{}, fmt.Errorf("invalid --server URL %q (missing host)", u.Redacted())
		}
		u.Scheme = scheme
		u.Path = strings.TrimRight(u.Path, "/")
		u.RawQuery = ""
		u.Fragment = ""
		baseHTTP := u.String()
		wsURL := *u
		if scheme == "https" {
			wsURL.Scheme = "wss"
		} else {
			wsURL.Scheme = "ws"
		}
		return serverEndpoint{
			display:  u.Redacted(),
			isUnix:   false,
			baseHTTP: baseHTTP,
			baseWS:   wsURL.String(),
		}, nil
	}
	absSock, err := resolvePath(trimmed)
	if err != nil {
		return serverEndpoint{}, fmt.Errorf("resolve --server socket %q: %w", raw, err)
	}
	return serverEndpoint{
		display:    trimmed,
		isUnix:     true,
		socketPath: absSock,
		baseHTTP:   "http://unix",
		baseWS:     "ws://unix",
	}, nil
}

type serverAPIError struct {
	Status  int
	Detail  string
	Message string
}

func (e *serverAPIError) Error() string { return e.Message }

type remoteClient struct {
	ep         serverEndpoint
	transport  *http.Transport
	httpClient *http.Client
	wsClient   *http.Client
}

func newRemoteClient(ep serverEndpoint) *remoteClient {
	transport := &http.Transport{
		MaxIdleConns:        16,
		IdleConnTimeout:     30 * time.Second,
		TLSHandshakeTimeout: 10 * time.Second,
	}
	if ep.isUnix {
		sockPath := ep.socketPath
		transport.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{Timeout: 10 * time.Second}).DialContext(ctx, "unix", sockPath)
		}
	}
	return &remoteClient{
		ep:         ep,
		transport:  transport,
		httpClient: &http.Client{Transport: transport},
		wsClient:   &http.Client{Transport: transport},
	}
}

func (c *remoteClient) Close() {
	c.transport.CloseIdleConnections()
}

func (c *remoteClient) doJSON(ctx context.Context, method, path string, reqBody, respOut any) error {
	reqCtx, cancel := context.WithTimeout(ctx, remoteRequestTimeout)
	defer cancel()

	var bodyReader io.Reader
	if reqBody != nil {
		data, err := json.Marshal(reqBody)
		if err != nil {
			return fmt.Errorf("encode request for %s %s: %w", method, path, err)
		}
		bodyReader = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(reqCtx, method, c.ep.baseHTTP+path, bodyReader)
	if err != nil {
		return fmt.Errorf("build request for %s %s: %w", method, path, err)
	}
	req.Header.Set("Accept", "application/json")
	if reqBody != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("connect to Terrace server %q: %w", c.ep.display, err)
	}
	defer resp.Body.Close()

	data, err := io.ReadAll(io.LimitReader(resp.Body, remoteMaxResponseBytes+1))
	if err != nil {
		return fmt.Errorf("read response from %s %s: %w", method, path, err)
	}
	if len(data) > remoteMaxResponseBytes {
		return fmt.Errorf("response from %s %s exceeded %d bytes", method, path, remoteMaxResponseBytes)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		detail := extractServerErrorDetail(data, resp.Status)
		if resp.StatusCode == http.StatusForbidden {
			return &serverAPIError{
				Status: resp.StatusCode,
				Detail: detail,
				Message: fmt.Sprintf("Terrace server %q rejected request with HTTP 403 (%s): --server expects a local or dedicated non-SSO terrace serve instance",
					c.ep.display, detail),
			}
		}
		return &serverAPIError{
			Status:  resp.StatusCode,
			Detail:  detail,
			Message: fmt.Sprintf("Terrace server %s %s failed (HTTP %d): %s", method, path, resp.StatusCode, detail),
		}
	}
	if respOut != nil && len(bytes.TrimSpace(data)) > 0 {
		if err := json.Unmarshal(data, respOut); err != nil {
			return fmt.Errorf("decode response from %s %s: %w", method, path, err)
		}
	}
	return nil
}

func extractServerErrorDetail(body []byte, fallback string) string {
	var payload struct {
		Detail string `json:"detail"`
		Error  string `json:"error"`
	}
	if err := json.Unmarshal(body, &payload); err == nil {
		if msg := strings.TrimSpace(payload.Detail); msg != "" {
			return msg
		}
		if msg := strings.TrimSpace(payload.Error); msg != "" {
			return msg
		}
	}
	if trimmed := strings.TrimSpace(string(body)); trimmed != "" {
		if len(trimmed) > 300 {
			return trimmed[:300]
		}
		return trimmed
	}
	return fallback
}

func (c *remoteClient) dialWS(ctx context.Context, epoch string, afterSeq uint64) (*websocket.Conn, orchestrator.ReplayStatus, error) {
	wsURL := c.ep.baseWS + "/ws"
	if epoch != "" {
		q := url.Values{}
		q.Set("epoch", epoch)
		q.Set("after_seq", strconv.FormatUint(afterSeq, 10))
		wsURL += "?" + q.Encode()
	}
	dialCtx, cancel := context.WithTimeout(ctx, remoteWSDialTimeout)
	defer cancel()
	conn, resp, err := websocket.Dial(dialCtx, wsURL, &websocket.DialOptions{
		HTTPClient: c.wsClient,
	})
	if err != nil {
		if resp != nil {
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
			_ = resp.Body.Close()
			detail := extractServerErrorDetail(body, resp.Status)
			if resp.StatusCode == http.StatusForbidden {
				return nil, orchestrator.ReplayStatus{}, &serverAPIError{
					Status: resp.StatusCode,
					Detail: detail,
					Message: fmt.Sprintf("Terrace server %q rejected WebSocket connection with HTTP 403 (%s): --server expects a local or dedicated non-SSO terrace serve instance",
						c.ep.display, detail),
				}
			}
			return nil, orchestrator.ReplayStatus{}, &serverAPIError{
				Status:  resp.StatusCode,
				Detail:  detail,
				Message: fmt.Sprintf("Terrace server WebSocket failed (HTTP %d): %s", resp.StatusCode, detail),
			}
		}
		return nil, orchestrator.ReplayStatus{}, fmt.Errorf("connect to Terrace server %q: %w", c.ep.display, err)
	}
	conn.SetReadLimit(remoteMaxResponseBytes)

	var hello struct {
		Type string                    `json:"type"`
		Data orchestrator.ReplayStatus `json:"data"`
	}
	helloCtx, helloCancel := context.WithTimeout(ctx, remoteWSDialTimeout)
	defer helloCancel()
	if err := wsjson.Read(helloCtx, conn, &hello); err != nil {
		_ = conn.CloseNow()
		return nil, orchestrator.ReplayStatus{}, fmt.Errorf("read WebSocket hello from Terrace server %q: %w", c.ep.display, err)
	}
	return conn, hello.Data, nil
}

type remoteThreadResponse struct {
	Thread   model.Thread             `json:"thread"`
	Messages []model.Message          `json:"messages"`
	Queue    []model.PublicQueuedTurn `json:"queue"`
}

type remoteProjectDetailResponse struct {
	Project model.Project  `json:"project"`
	Threads []model.Thread `json:"threads"`
}

type remoteSendMessageResponse struct {
	OK            bool                     `json:"ok"`
	ThreadID      string                   `json:"thread_id"`
	Action        string                   `json:"action"`
	UserMessageID string                   `json:"user_message_id,omitempty"`
	Queue         []model.PublicQueuedTurn `json:"queue"`
	QueuedItem    *model.PublicQueuedTurn  `json:"queued_item,omitempty"`
}

func (c *remoteClient) getConfigCatalog(ctx context.Context) (config.ModelCatalog, error) {
	var resp struct {
		Catalog config.ModelCatalog `json:"catalog"`
	}
	if err := c.doJSON(ctx, http.MethodGet, "/api/config", nil, &resp); err != nil {
		return config.ModelCatalog{}, err
	}
	return resp.Catalog, nil
}

func (c *remoteClient) listProjects(ctx context.Context) ([]model.Project, error) {
	var resp struct {
		Projects []model.Project `json:"projects"`
	}
	if err := c.doJSON(ctx, http.MethodGet, "/api/projects", nil, &resp); err != nil {
		return nil, err
	}
	return resp.Projects, nil
}

func (c *remoteClient) getProjectSummary(ctx context.Context, projectID string) (*remoteProjectDetailResponse, error) {
	var resp remoteProjectDetailResponse
	if err := c.doJSON(ctx, http.MethodGet, "/api/projects/"+url.PathEscape(projectID)+"?summary=1", nil, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

func (c *remoteClient) getProjectActivity(ctx context.Context, projectID string) (orchestrator.ProjectActivity, error) {
	var act orchestrator.ProjectActivity
	if err := c.doJSON(ctx, http.MethodGet, "/api/projects/"+url.PathEscape(projectID)+"/activity", nil, &act); err != nil {
		return orchestrator.ProjectActivity{}, err
	}
	return act, nil
}

func (c *remoteClient) getThread(ctx context.Context, threadID string) (*remoteThreadResponse, error) {
	var resp remoteThreadResponse
	if err := c.doJSON(ctx, http.MethodGet, "/api/threads/"+url.PathEscape(threadID)+"?limit=200", nil, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

func (c *remoteClient) cancelThread(ctx context.Context, threadID string) error {
	return c.doJSON(ctx, http.MethodPost, "/api/threads/"+url.PathEscape(threadID)+"/cancel", nil, nil)
}

func (c *remoteClient) deleteQueuedTurn(ctx context.Context, threadID, queueID string) error {
	return c.doJSON(ctx, http.MethodDelete,
		"/api/threads/"+url.PathEscape(threadID)+"/queue/"+url.PathEscape(queueID), nil, nil)
}

func validateRemoteOptions(opts Options) error {
	if strings.TrimSpace(opts.ProjectKey) == "" {
		return errors.New("--project is required when --server is set")
	}
	if strings.TrimSpace(opts.DataDir) != "" {
		return errors.New("--data-dir cannot be used with --server (the target Terrace server owns its data directory)")
	}
	if opts.KeepData {
		return errors.New("--keep-data cannot be used with --server (no local ephemeral data directory is created)")
	}
	if opts.Persona {
		return errors.New("--persona/--hide-threads cannot be set per-call with --server (configure --persona on the dedicated terrace serve instance instead)")
	}
	if opts.ExplicitFileScope {
		return errors.New("--file-scope cannot be used with --server (configured on the target Terrace server)")
	}
	if opts.ExplicitUnrestricted {
		return errors.New("--unrestricted-agents cannot be used with --server (configured on the target Terrace server)")
	}
	flagDriver := strings.ToLower(strings.TrimSpace(opts.Driver))
	if flagDriver != "" && !slices.Contains(validDrivers, flagDriver) {
		return fmt.Errorf("invalid --driver %q (expected claude, codex, pi, or agy)", opts.Driver)
	}
	flagWorkerDriver := strings.ToLower(strings.TrimSpace(opts.WorkerDriver))
	if flagWorkerDriver != "" && !slices.Contains(validDrivers, flagWorkerDriver) {
		return fmt.Errorf("invalid --worker-driver %q (expected claude, codex, pi, or agy)", opts.WorkerDriver)
	}
	return nil
}

func runRemote(
	ctx context.Context,
	opts Options,
	startedAt time.Time,
	stdout, stderr io.Writer,
	outputFormat string,
	timeout, settleWindow time.Duration,
	approvalMode, workspaceMode string,
) (*Result, error) {
	if err := validateRemoteOptions(opts); err != nil {
		return nil, err
	}
	ep, err := parseServerEndpoint(opts.Server)
	if err != nil {
		return nil, err
	}
	client := newRemoteClient(ep)
	defer client.Close()

	runCtx, cancelTimeout := context.WithTimeout(ctx, timeout)
	defer cancelTimeout()

	// Connect WebSocket BEFORE mutating or creating any remote project/thread so
	// unreachable sockets, SSO 403s, or Origin restrictions fail fast with zero side effects.
	initConn, helloStatus, err := client.dialWS(runCtx, "", 0)
	if err != nil {
		return nil, err
	}

	wsCtx, cancelWS := context.WithCancel(runCtx)
	wsEvents := make(chan model.Event, 256)
	wsDone := make(chan struct{})
	go runRemoteWSReader(wsCtx, client, initConn, helloStatus.Epoch, helloStatus.LatestSeq, wsEvents, wsDone)
	var stopWSOnce sync.Once
	stopWS := func() {
		stopWSOnce.Do(func() {
			cancelWS()
			<-wsDone
		})
	}
	defer stopWS()

	// Lazily load the target server's model catalog only when needed for project/thread
	// creation or explicit driver/model inference.
	var catalogMu sync.Mutex
	var catalogLoaded bool
	var cachedCatalog config.ModelCatalog
	var catalogErr error
	loadCatalog := func() (config.ModelCatalog, error) {
		catalogMu.Lock()
		defer catalogMu.Unlock()
		if !catalogLoaded {
			cachedCatalog, catalogErr = client.getConfigCatalog(runCtx)
			catalogLoaded = true
		}
		return cachedCatalog, catalogErr
	}

	makeSetup := func(catalog config.ModelCatalog, cwd string) projectSetup {
		avail := map[string]bool{}
		defModels := map[string]string{}
		for _, drv := range catalog.Drivers {
			avail[drv.ID] = drv.Available
			if len(drv.Models) > 0 {
				defModels[drv.ID] = drv.Models[0].ID
			}
		}
		flagDriver := strings.ToLower(strings.TrimSpace(opts.Driver))
		flagWorkerDriver := strings.ToLower(strings.TrimSpace(opts.WorkerDriver))
		flagModel := strings.TrimSpace(opts.Model)
		flagWorkerModel := strings.TrimSpace(opts.WorkerModel)
		flagEffort := strings.ToLower(strings.TrimSpace(opts.Effort))
		return projectSetup{
			projectKey:           strings.TrimSpace(opts.ProjectKey),
			cwd:                  cwd,
			driver:               flagDriver,
			modelName:            flagModel,
			workerDriver:         flagWorkerDriver,
			workerModel:          flagWorkerModel,
			effort:               flagEffort,
			systemPrompt:         opts.SystemPrompt,
			approvalMode:         approvalMode,
			explicitCwd:          opts.ExplicitCwd,
			explicitDriver:       opts.ExplicitDriver || flagDriver != "",
			explicitModel:        opts.ExplicitModel || flagModel != "",
			explicitWorkerDriver: opts.ExplicitWorkerDriver || flagWorkerDriver != "",
			explicitWorkerModel:  opts.ExplicitWorkerModel || flagWorkerModel != "",
			explicitEffort:       opts.ExplicitEffort || flagEffort != "",
			explicitSystemPrompt: opts.ExplicitSystemPrompt || opts.SystemPrompt != "",
			explicitApprovalMode: opts.ExplicitApprovalMode || approvalMode != "",
			isAvailable:          func(name string) bool { return avail[name] },
			defaultModel: func(name string) string {
				if name == catalog.Defaults.CoordinatorDriver && catalog.Defaults.CoordinatorModel != "" {
					return catalog.Defaults.CoordinatorModel
				}
				if name == catalog.Defaults.WorkerDriver && catalog.Defaults.WorkerModel != "" {
					return catalog.Defaults.WorkerModel
				}
				return defModels[name]
			},
			loadCatalog: func() config.ModelCatalog { return catalog },
		}
	}

	threadKey := strings.TrimSpace(opts.ThreadKey)
	proj, err := ensureRemoteProject(runCtx, client, ep, opts, approvalMode, threadKey == "", loadCatalog, makeSetup)
	if err != nil {
		return nil, err
	}

	target, detail, turnDriver, turnModel, turnEffort, turnEffortSet, err := ensureRemoteThread(runCtx, client, proj, threadKey, workspaceMode, opts, loadCatalog, makeSetup)
	if err != nil {
		return nil, err
	}
	isCoordinator := target.Role == "coordinator"
	waitProjectWorkers := isCoordinator && opts.WaitWorkers

	beforeWorkers := map[string]bool{}
	threadRoles := map[string]string{target.ID: target.Role}
	threadTitles := map[string]string{target.ID: target.Title}
	for _, t := range detail.Threads {
		threadRoles[t.ID] = t.Role
		threadTitles[t.ID] = t.Title
		if t.Role == "worker" {
			beforeWorkers[t.ID] = true
		}
	}

	// Snapshot pre-existing message IDs on the target thread before sending.
	beforeThread, err := client.getThread(runCtx, target.ID)
	if err != nil {
		return nil, fmt.Errorf("read thread messages before submit: %w", err)
	}
	beforeMsgIDs := make(map[string]bool, len(beforeThread.Messages))
	lastBeforeMsgID := ""
	for _, m := range beforeThread.Messages {
		beforeMsgIDs[m.ID] = true
		lastBeforeMsgID = m.ID
	}

	effectiveDriver := target.Driver
	effectiveModel := target.Model
	if turnDriver != "" {
		effectiveDriver = turnDriver
	}
	if turnModel != "" {
		effectiveModel = turnModel
	}

	var streamEnc *json.Encoder
	if outputFormat == OutputStreamJSON {
		streamEnc = json.NewEncoder(stdout)
		streamEnc.SetEscapeHTML(false)
		startEv := map[string]any{
			"type":         "start",
			"project_id":   proj.ID,
			"project_name": proj.Name,
			"thread_id":    target.ID,
			"driver":       effectiveDriver,
			"model":        effectiveModel,
		}
		if target.Title != "" {
			startEv["thread_title"] = target.Title
		}
		_ = streamEnc.Encode(startEv)
	}
	if opts.Verbose && !opts.Quiet {
		fmt.Fprintf(stderr, "terrace exec: server=%s project=%s (%s) thread=%s (%s) driver=%s model=%s wait_workers=%v\n",
			ep.display, proj.Name, proj.ID, target.Title, target.ID, effectiveDriver, effectiveModel, waitProjectWorkers)
	}

	sendPayload := map[string]any{
		"content": opts.Prompt,
		"mode":    "queue",
	}
	if turnDriver != "" {
		sendPayload["driver"] = turnDriver
	}
	if turnModel != "" {
		sendPayload["model"] = turnModel
	}
	if turnEffortSet {
		sendPayload["effort"] = turnEffort
	}
	var sendResp remoteSendMessageResponse
	if err := client.doJSON(runCtx, http.MethodPost, "/api/threads/"+url.PathEscape(target.ID)+"/messages", sendPayload, &sendResp); err != nil {
		return nil, fmt.Errorf("submit user message: %w", err)
	}
	queuedID := ""
	if sendResp.Action == "queued" && sendResp.QueuedItem != nil {
		queuedID = sendResp.QueuedItem.ID
	}
	submittedPrompt := strings.TrimSpace(opts.Prompt)

	touchedWorkers := map[string]bool{}
	runCreatedWorkers := map[string]bool{}
	seenBeforeDequeue := map[string]bool{}
	doneSeenMsgIDs := map[string]bool{}
	matchedUserMsgID := sendResp.UserMessageID
	queueStillHasOurs := queuedID != ""
	streamReady := queuedID == ""
	var lastCompletedAssistantID string

	handleEvent := func(ev model.Event) {
		if projectID, _ := ev.Data["project_id"].(string); projectID != "" && projectID != proj.ID {
			return
		}
		switch ev.Type {
		case "thread.created":
			if thread, ok := decodeEventThread(ev.Data["thread"]); ok {
				threadRoles[thread.ID] = thread.Role
				threadTitles[thread.ID] = thread.Title
				if waitProjectWorkers && thread.Role == "worker" {
					touchedWorkers[thread.ID] = true
					if !beforeWorkers[thread.ID] && thread.ParentThreadID != nil && *thread.ParentThreadID == target.ID {
						runCreatedWorkers[thread.ID] = true
					}
					if opts.Verbose && !opts.Quiet {
						fmt.Fprintf(stderr, "terrace exec: worker spawned: %s (%s, %s:%s)\n",
							thread.Title, thread.ID, thread.Driver, thread.Model)
					}
					if streamEnc != nil {
						_ = streamEnc.Encode(map[string]any{
							"type":           "worker.created",
							"thread_id":      thread.ID,
							"title":          thread.Title,
							"driver":         thread.Driver,
							"model":          thread.Model,
							"workspace_mode": thread.WorkspaceMode,
							"status":         thread.Status,
						})
					}
				}
			}
		case "thread.updated":
			if thread, ok := decodeEventThread(ev.Data["thread"]); ok {
				threadRoles[thread.ID] = thread.Role
				threadTitles[thread.ID] = thread.Title
				if !waitProjectWorkers && thread.ID != target.ID {
					return
				}
				if waitProjectWorkers && thread.Role == "worker" {
					touchedWorkers[thread.ID] = true
					if !beforeWorkers[thread.ID] && thread.ParentThreadID != nil && *thread.ParentThreadID == target.ID {
						runCreatedWorkers[thread.ID] = true
					}
					if opts.Verbose && !opts.Quiet && (thread.Status == "done" || thread.Status == "error" || thread.Status == "waiting_user") {
						fmt.Fprintf(stderr, "terrace exec: worker %s: %s (%s)\n", thread.Status, thread.Title, thread.ID)
					}
				}
				if streamEnc != nil && (streamReady || thread.ID != target.ID) {
					_ = streamEnc.Encode(map[string]any{
						"type":         "thread.updated",
						"thread_id":    thread.ID,
						"role":         thread.Role,
						"title":        thread.Title,
						"status":       thread.Status,
						"last_summary": thread.LastSummary,
					})
				}
			}
		case "queue.updated":
			threadID, _ := ev.Data["thread_id"].(string)
			if threadID == target.ID && queuedID != "" && queueStillHasOurs {
				if !queueContainsEventID(ev.Data["queue"], queuedID) {
					queueStillHasOurs = false
				}
			}
		case "message.created":
			threadID, _ := ev.Data["thread_id"].(string)
			if threadID == target.ID && queuedID != "" && matchedUserMsgID == "" {
				if msg, ok := decodeEventMessage(ev.Data["message"]); ok && msg.Role == "user" {
					if eventContainsQueueID(ev.Data["queue_ids"], queuedID) {
						matchedUserMsgID = msg.ID
						queueStillHasOurs = false
						streamReady = true
					} else if !queueStillHasOurs && !beforeMsgIDs[msg.ID] && !seenBeforeDequeue[msg.ID] &&
						strings.TrimSpace(msg.Content) == submittedPrompt {
						matchedUserMsgID = msg.ID
						streamReady = true
					}
				}
			}
		case "message.delta":
			threadID, _ := ev.Data["thread_id"].(string)
			if !waitProjectWorkers && threadID != target.ID {
				return
			}
			if threadID == target.ID && !streamReady {
				return
			}
			if streamEnc != nil {
				_ = streamEnc.Encode(map[string]any{
					"type":       "message.delta",
					"thread_id":  threadID,
					"role":       threadRoles[threadID],
					"message_id": ev.Data["message_id"],
					"delta":      ev.Data["delta"],
				})
			}
		case "message.tool":
			threadID, _ := ev.Data["thread_id"].(string)
			if !waitProjectWorkers && threadID != target.ID {
				return
			}
			if threadID == target.ID && !streamReady {
				return
			}
			if waitProjectWorkers && threadRoles[threadID] == "worker" {
				touchedWorkers[threadID] = true
			}
			if streamEnc != nil {
				_ = streamEnc.Encode(map[string]any{
					"type":       "message.tool",
					"thread_id":  threadID,
					"role":       threadRoles[threadID],
					"message_id": ev.Data["message_id"],
					"tool_calls": ev.Data["tool_calls"],
				})
			}
		case "message.done":
			threadID, _ := ev.Data["thread_id"].(string)
			if !waitProjectWorkers && threadID != target.ID {
				return
			}
			if threadID == target.ID && !streamReady {
				return
			}
			if waitProjectWorkers && threadRoles[threadID] == "worker" {
				touchedWorkers[threadID] = true
			}
			if msg, ok := decodeEventMessage(ev.Data["message"]); ok {
				doneSeenMsgIDs[msg.ID] = true
				if opts.Verbose && !opts.Quiet && threadID == target.ID && msg.Role == "assistant" {
					fmt.Fprintf(stderr, "terrace exec: turn %s (%d bytes)\n", msg.Status, len(msg.Content))
				}
				if streamEnc != nil {
					_ = streamEnc.Encode(map[string]any{
						"type":       "message.done",
						"thread_id":  threadID,
						"role":       threadRoles[threadID],
						"message_id": msg.ID,
						"status":     msg.Status,
						"content":    msg.Content,
					})
				}
			}
		}
	}

	consecThreadErrs := 0
	consecActivityErrs := 0
	checkQuiescence := func() (eligible bool, immediate bool, err error) {
		td, pollErr := client.getThread(runCtx, target.ID)
		if pollErr != nil {
			if runCtx.Err() != nil {
				return false, false, nil
			}
			var apiErr *serverAPIError
			if errors.As(pollErr, &apiErr) && (apiErr.Status == http.StatusForbidden || apiErr.Status == http.StatusNotFound) {
				return false, false, pollErr
			}
			consecThreadErrs++
			if consecThreadErrs >= remoteMaxConsecPollErrs {
				return false, false, pollErr
			}
			return false, false, nil
		}
		consecThreadErrs = 0

		if queuedID != "" && matchedUserMsgID == "" {
			inQueue := false
			for _, q := range td.Queue {
				if q.ID == queuedID {
					inQueue = true
					break
				}
			}
			queueStillHasOurs = inQueue
			if inQueue {
				for _, m := range messagesAfter(td.Messages, lastBeforeMsgID, beforeMsgIDs) {
					seenBeforeDequeue[m.ID] = true
				}
				return false, false, nil
			}
		}

		runMsgs := extractRunAssistantMessages(
			td.Messages,
			lastBeforeMsgID,
			beforeMsgIDs,
			queuedID,
			seenBeforeDequeue,
			&matchedUserMsgID,
			submittedPrompt,
		)
		if matchedUserMsgID != "" {
			streamReady = true
		}

		finishedTurns := 0
		for _, m := range runMsgs {
			if m.Status != "streaming" {
				finishedTurns++
				lastCompletedAssistantID = m.ID
			}
		}

		if !waitProjectWorkers {
			if finishedTurns >= 1 {
				return true, true, nil
			}
			return false, false, nil
		}

		act, actErr := client.getProjectActivity(runCtx, proj.ID)
		if actErr != nil {
			if runCtx.Err() != nil {
				return false, false, nil
			}
			var apiErr *serverAPIError
			if errors.As(actErr, &apiErr) && (apiErr.Status == http.StatusForbidden || apiErr.Status == http.StatusNotFound) {
				return false, false, actErr
			}
			consecActivityErrs++
			if consecActivityErrs >= remoteMaxConsecPollErrs {
				return false, false, actErr
			}
			return false, false, nil
		}
		consecActivityErrs = 0

		if act.ActiveTurns > 0 || act.RunnableQueuedTurns > 0 || act.DeliverableCoordUpdates > 0 {
			return false, false, nil
		}
		if finishedTurns >= 1 || act.PausedThreads > 0 {
			return true, false, nil
		}
		return false, false, nil
	}

	pollTicker := time.NewTicker(remotePollInterval)
	defer pollTicker.Stop()

	var settleTimer *time.Timer
	var settleCh <-chan time.Time
	stopSettle := func() {
		if settleTimer != nil {
			if !settleTimer.Stop() {
				select {
				case <-settleTimer.C:
				default:
				}
			}
			settleTimer = nil
			settleCh = nil
		}
	}
	defer stopSettle()

	var waitErr error
WaitLoop:
	for {
		select {
		case <-runCtx.Done():
			stopSettle()
			if ctx.Err() != nil {
				waitErr = fmt.Errorf("interrupted: %w", ctx.Err())
			} else {
				waitErr = fmt.Errorf("timed out after %s", timeout)
			}
			break WaitLoop
		case ev, ok := <-wsEvents:
			if !ok {
				continue
			}
			handleEvent(ev)
			if !isRelevantPollTrigger(ev, proj.ID, target.ID, waitProjectWorkers) {
				continue
			}
			eligible, immediate, err := checkQuiescence()
			if err != nil {
				waitErr = err
				break WaitLoop
			}
			if immediate {
				stopSettle()
				break WaitLoop
			}
			if eligible {
				if settleTimer == nil {
					settleTimer = time.NewTimer(settleWindow)
					settleCh = settleTimer.C
				}
			} else {
				stopSettle()
			}
		case <-pollTicker.C:
			eligible, immediate, err := checkQuiescence()
			if err != nil {
				waitErr = err
				break WaitLoop
			}
			if immediate {
				stopSettle()
				break WaitLoop
			}
			if eligible {
				if settleTimer == nil {
					settleTimer = time.NewTimer(settleWindow)
					settleCh = settleTimer.C
				}
			} else {
				stopSettle()
			}
		case <-settleCh:
			settleTimer = nil
			settleCh = nil
			eligible, _, err := checkQuiescence()
			if err != nil {
				waitErr = err
				break WaitLoop
			}
			if eligible {
				break WaitLoop
			}
		}
	}

	// If HTTP polling beat WS delivery in stream-json mode, give trailing WS frames a brief window.
	if waitErr == nil && streamEnc != nil && lastCompletedAssistantID != "" && !doneSeenMsgIDs[lastCompletedAssistantID] {
		drainTimer := time.NewTimer(remoteStreamDrainGrace)
		defer drainTimer.Stop()
	WaitStreamDrain:
		for !doneSeenMsgIDs[lastCompletedAssistantID] {
			select {
			case ev, ok := <-wsEvents:
				if !ok {
					break WaitStreamDrain
				}
				handleEvent(ev)
			case <-drainTimer.C:
				break WaitStreamDrain
			}
		}
	}

	// Stop WebSocket reader and drain any buffered trailing events.
	stopWS()
DrainRemoteEvents:
	for {
		select {
		case ev, ok := <-wsEvents:
			if !ok {
				break DrainRemoteEvents
			}
			handleEvent(ev)
		default:
			break DrainRemoteEvents
		}
	}

	// On timeout or signal cancellation, cancel ONLY our own active turn/queued item using a
	// short fresh context so we never interrupt an unrelated concurrent caller on the same thread.
	cleanupCtx, cancelCleanup := context.WithTimeout(context.Background(), shutdownGrace)
	defer cancelCleanup()
	if waitErr != nil && (ctx.Err() != nil || errors.Is(runCtx.Err(), context.DeadlineExceeded)) {
		cancelOwnRemoteWork(
			cleanupCtx,
			client,
			proj.ID,
			target.ID,
			queuedID,
			queueStillHasOurs,
			waitProjectWorkers,
			runCreatedWorkers,
			lastBeforeMsgID,
			beforeMsgIDs,
			seenBeforeDequeue,
			&matchedUserMsgID,
			submittedPrompt,
		)
	}

	// Collect final messages and (for Coordinator runs) worker summaries.
	var runMsgs []model.Message
	var msgErr error
	if td, err := client.getThread(cleanupCtx, target.ID); err != nil {
		msgErr = err
	} else {
		runMsgs = extractRunAssistantMessages(
			td.Messages,
			lastBeforeMsgID,
			beforeMsgIDs,
			queuedID,
			seenBeforeDequeue,
			&matchedUserMsgID,
			submittedPrompt,
		)
		if td.Thread.Driver != "" {
			effectiveDriver = td.Thread.Driver
		}
		if td.Thread.Model != "" {
			effectiveModel = td.Thread.Model
		}
	}

	workers := []WorkerSummary{}
	if isCoordinator {
		if pd, err := client.getProjectSummary(cleanupCtx, proj.ID); err != nil {
			if waitErr == nil {
				slog.Warn("list remote worker summaries", "error", err)
			}
		} else {
			workers = buildWorkerSummaries(pd.Threads, beforeWorkers, touchedWorkers)
		}
	}

	elapsedMS := time.Since(startedAt).Milliseconds()
	result := &Result{
		ProjectID:   proj.ID,
		ProjectName: proj.Name,
		ThreadID:    target.ID,
		ThreadTitle: target.Title,
		Driver:      effectiveDriver,
		Model:       effectiveModel,
		Workers:     workers,
		Turns:       len(runMsgs),
		ElapsedMS:   elapsedMS,
		Status:      "done",
	}

	var runErr error
	switch {
	case waitErr != nil:
		runErr = waitErr
		if ctx.Err() != nil {
			result.Status = "interrupted"
		} else if errors.Is(runCtx.Err(), context.DeadlineExceeded) {
			result.Status = "timeout"
		} else {
			result.Status = "error"
		}
		result.Error = runErr.Error()
		if len(runMsgs) > 0 {
			result.Reply = selectFinalReply(runMsgs)
		}
	case msgErr != nil:
		runErr = fmt.Errorf("read final thread reply: %w", msgErr)
		result.Status = "error"
		result.Error = runErr.Error()
	case len(runMsgs) == 0:
		runErr = errors.New("thread finished without producing an assistant message")
		result.Status = "error"
		result.Error = runErr.Error()
	default:
		last := runMsgs[len(runMsgs)-1]
		switch last.Status {
		case "error":
			errText := strings.TrimSpace(last.Content)
			if errText == "" {
				errText = "turn failed"
			}
			runErr = errors.New(errText)
			result.Status = "error"
			result.Error = errText
		case "interrupted":
			runErr = errors.New("turn was interrupted")
			result.Status = "interrupted"
			result.Error = runErr.Error()
		default:
			result.Reply = selectFinalReply(runMsgs)
		}
	}

	if emitErr := writeResult(stdout, outputFormat, streamEnc, result, runErr); emitErr != nil && runErr == nil {
		return result, emitErr
	}
	return result, runErr
}

func cancelOwnRemoteWork(
	ctx context.Context,
	client *remoteClient,
	projectID, targetID, queuedID string,
	queueStillHasOurs, waitProjectWorkers bool,
	runCreatedWorkers map[string]bool,
	lastBeforeMsgID string,
	beforeMsgIDs, seenBeforeDequeue map[string]bool,
	matchedUserMsgID *string,
	submittedPrompt string,
) {
	if queuedID != "" && queueStillHasOurs {
		if err := client.deleteQueuedTurn(ctx, targetID, queuedID); err == nil {
			return
		}
	}
	// Verify our own turn is actually active before calling /cancel on targetID so we
	// never interrupt an unrelated concurrent caller sharing the same thread.
	shouldCancelTarget := false
	td, err := client.getThread(ctx, targetID)
	if err != nil {
		// Fall back to cancelling only when we know we started directly.
		shouldCancelTarget = queuedID == ""
	} else {
		if queuedID != "" {
			for _, q := range td.Queue {
				if q.ID == queuedID {
					_ = client.deleteQueuedTurn(ctx, targetID, queuedID)
					return
				}
			}
		}
		if ownTurnIsActive(td, lastBeforeMsgID, beforeMsgIDs, seenBeforeDequeue, queuedID, matchedUserMsgID, submittedPrompt) {
			shouldCancelTarget = true
		}
	}
	if shouldCancelTarget {
		if err := client.cancelThread(ctx, targetID); err != nil {
			slog.Warn("cancel remote thread on exit", "thread_id", targetID, "error", err)
		}
	}
	if waitProjectWorkers && len(runCreatedWorkers) > 0 {
		if pd, err := client.getProjectSummary(ctx, projectID); err == nil {
			for _, th := range pd.Threads {
				if runCreatedWorkers[th.ID] && th.ParentThreadID != nil && *th.ParentThreadID == targetID && th.Status == "running" {
					_ = client.cancelThread(ctx, th.ID)
				}
			}
		} else {
			for workerID := range runCreatedWorkers {
				_ = client.cancelThread(ctx, workerID)
			}
		}
	}
}

func ownTurnIsActive(
	td *remoteThreadResponse,
	lastBeforeMsgID string,
	beforeMsgIDs, seenBeforeDequeue map[string]bool,
	queuedID string,
	matchedUserMsgID *string,
	submittedPrompt string,
) bool {
	if td == nil {
		return false
	}
	after := messagesAfter(td.Messages, lastBeforeMsgID, beforeMsgIDs)
	runMsgs := extractRunAssistantMessages(td.Messages, lastBeforeMsgID, beforeMsgIDs, queuedID, seenBeforeDequeue, matchedUserMsgID, submittedPrompt)
	if *matchedUserMsgID == "" {
		return false
	}
	// If a newer user message has already appeared after our user message, another caller
	// now owns the active turn on this thread.
	foundOurs := false
	for _, m := range after {
		if m.ID == *matchedUserMsgID {
			foundOurs = true
			continue
		}
		if foundOurs && m.Role == "user" {
			return false
		}
	}
	if len(runMsgs) == 0 {
		return td.Thread.Status == "running" || td.Thread.IsRunning
	}
	return runMsgs[len(runMsgs)-1].Status == "streaming"
}

func runRemoteWSReader(
	ctx context.Context,
	client *remoteClient,
	conn *websocket.Conn,
	epoch string,
	lastSeq uint64,
	out chan<- model.Event,
	done chan<- struct{},
) {
	defer close(done)
	defer close(out)

	backoff := 50 * time.Millisecond
	for {
		if conn == nil {
			select {
			case <-ctx.Done():
				return
			case <-time.After(backoff):
			}
			if backoff < 500*time.Millisecond {
				backoff *= 2
				if backoff > 500*time.Millisecond {
					backoff = 500 * time.Millisecond
				}
			}
			nextConn, status, err := client.dialWS(ctx, epoch, lastSeq)
			if err != nil {
				if ctx.Err() != nil {
					return
				}
				continue
			}
			conn = nextConn
			epoch = status.Epoch
			if status.ResyncRequired {
				lastSeq = status.LatestSeq
			}
			backoff = 50 * time.Millisecond
		}

		for {
			var ev model.Event
			err := wsjson.Read(ctx, conn, &ev)
			if err != nil {
				_ = conn.CloseNow()
				conn = nil
				if ctx.Err() != nil {
					return
				}
				// If a single frame exceeded the read limit, do not loop replaying the same frame.
				if websocket.CloseStatus(err) == websocket.StatusMessageTooBig || strings.Contains(err.Error(), "read limited") {
					epoch = ""
					lastSeq = 0
				}
				break
			}
			if ev.Epoch != "" {
				epoch = ev.Epoch
			}
			if ev.Seq > lastSeq {
				lastSeq = ev.Seq
			}
			select {
			case out <- ev:
			case <-ctx.Done():
				_ = conn.CloseNow()
				return
			}
		}
	}
}

func ensureRemoteProject(
	ctx context.Context,
	client *remoteClient,
	ep serverEndpoint,
	opts Options,
	approvalMode string,
	targetingCoordinator bool,
	loadCatalog func() (config.ModelCatalog, error),
	makeSetup func(config.ModelCatalog, string) projectSetup,
) (*model.Project, error) {
	projectKey := strings.TrimSpace(opts.ProjectKey)
	projects, err := client.listProjects(ctx)
	if err != nil {
		return nil, err
	}
	var existing *model.Project
	for i := range projects {
		if projects[i].ID == projectKey {
			existing = &projects[i]
			break
		}
	}
	if existing == nil {
		for i := range projects {
			if projects[i].Name == projectKey {
				existing = &projects[i]
				break
			}
		}
	}

	if existing == nil {
		cwd, err := resolveRemoteCwd(opts.Cwd, ep.isUnix, opts.ExplicitCwd)
		if err != nil {
			return nil, err
		}
		catalog, err := loadCatalog()
		if err != nil {
			return nil, err
		}
		setup := makeSetup(catalog, cwd)
		coordDriver, coordModel, err := resolveDriverAndModel(setup.driver, setup.modelName, true, setup)
		if err != nil {
			return nil, err
		}
		if targetingCoordinator && setup.effort != "" && !catalog.IsValidModelEffort(coordDriver, coordModel, setup.effort) {
			return nil, fmt.Errorf("invalid --effort %q for driver %q (supported: %s)",
				setup.effort, coordDriver, formatCatalogEfforts(catalog, coordDriver, coordModel))
		}
		workerDriver := setup.workerDriver
		workerModel := setup.workerModel
		if workerDriver == "" && workerModel != "" {
			workerDriver = inferOrMatchDriver(workerModel, setup)
		}
		if workerDriver == "" {
			workerDriver = coordDriver
		}
		if !setup.isAvailable(workerDriver) {
			return nil, fmt.Errorf("worker agent driver is unavailable: %s", workerDriver)
		}
		if workerModel == "" {
			if workerDriver == coordDriver && setup.explicitModel {
				workerModel = coordModel
			} else {
				defaults := catalog.Defaults
				if workerDriver == defaults.WorkerDriver && defaults.WorkerModel != "" {
					workerModel = defaults.WorkerModel
				} else {
					workerModel = setup.defaultModel(workerDriver)
				}
				if workerModel == "" && workerDriver == coordDriver {
					workerModel = coordModel
				}
			}
		}

		body := map[string]any{
			"name":               projectKey,
			"workspace_path":     cwd,
			"coordinator_driver": coordDriver,
			"coordinator_model":  coordModel,
			"worker_driver":      workerDriver,
			"worker_model":       workerModel,
			"reuse_existing":     true,
		}
		if setup.systemPrompt != "" {
			body["custom_instructions"] = setup.systemPrompt
		}
		var createResp struct {
			Project model.Project `json:"project"`
			Reused  bool          `json:"reused"`
		}
		if err := client.doJSON(ctx, http.MethodPost, "/api/projects", body, &createResp); err != nil {
			return nil, fmt.Errorf("create remote project %q: %w", projectKey, err)
		}
		proj := createResp.Project
		if !createResp.Reused {
			if approvalMode != "" && approvalMode != proj.ApprovalMode {
				var patchResp struct {
					Project model.Project `json:"project"`
				}
				if err := client.doJSON(ctx, http.MethodPatch, "/api/projects/"+url.PathEscape(proj.ID),
					map[string]any{"approval_mode": approvalMode}, &patchResp); err != nil {
					return nil, fmt.Errorf("set remote project approval mode: %w", err)
				}
				proj = patchResp.Project
			}
			return &proj, nil
		}
		// Another concurrent caller created the project first; fall through to apply any
		// explicit project-level flags that differ from the existing project.
		existing = &proj
	}

	patch := map[string]any{}
	if opts.ExplicitCwd {
		cwd, err := resolveRemoteCwd(opts.Cwd, ep.isUnix, true)
		if err != nil {
			return nil, err
		}
		if cwd != existing.WorkspacePath {
			patch["workspace_path"] = cwd
		}
	}
	if opts.ExplicitSystemPrompt && opts.SystemPrompt != existing.CustomInstructions {
		patch["custom_instructions"] = opts.SystemPrompt
	}
	if opts.ExplicitApprovalMode && approvalMode != "" && approvalMode != existing.ApprovalMode {
		patch["approval_mode"] = approvalMode
	}

	needsRuntimePatch := (targetingCoordinator && (opts.ExplicitDriver || opts.ExplicitModel)) ||
		opts.ExplicitWorkerDriver || opts.ExplicitWorkerModel
	if needsRuntimePatch {
		catalog, err := loadCatalog()
		if err != nil {
			return nil, err
		}
		setup := makeSetup(catalog, existing.WorkspacePath)
		targetCoordDriver := existing.CoordinatorDriver
		if targetingCoordinator && (setup.explicitDriver || setup.explicitModel) {
			reqDriver := setup.driver
			if !setup.explicitDriver && setup.explicitModel {
				if inferred := inferOrMatchDriver(setup.modelName, setup); inferred != "" {
					reqDriver = inferred
				} else {
					reqDriver = existing.CoordinatorDriver
				}
			}
			reqModel := setup.modelName
			if !setup.explicitModel && setup.explicitDriver && reqDriver == existing.CoordinatorDriver {
				reqModel = existing.CoordinatorModel
			}
			d, m, err := resolveDriverAndModel(reqDriver, reqModel, true, setup)
			if err != nil {
				return nil, err
			}
			targetCoordDriver = d
			if d != existing.CoordinatorDriver {
				patch["coordinator_driver"] = d
			}
			if m != existing.CoordinatorModel {
				patch["coordinator_model"] = m
			}
		}
		if setup.explicitWorkerDriver || setup.explicitWorkerModel {
			reqWDriver := setup.workerDriver
			if !setup.explicitWorkerDriver && setup.explicitWorkerModel {
				if inferred := inferOrMatchDriver(setup.workerModel, setup); inferred != "" {
					reqWDriver = inferred
				} else {
					reqWDriver = existing.WorkerDriver
				}
			}
			if reqWDriver == "" {
				reqWDriver = targetCoordDriver
			}
			reqWModel := setup.workerModel
			if !setup.explicitWorkerModel && reqWDriver == existing.WorkerDriver {
				reqWModel = existing.WorkerModel
			}
			wd, wm, err := resolveDriverAndModel(reqWDriver, reqWModel, false, setup)
			if err != nil {
				return nil, err
			}
			if wd != existing.WorkerDriver {
				patch["worker_driver"] = wd
			}
			if wm != existing.WorkerModel {
				patch["worker_model"] = wm
			}
		}
	}

	if len(patch) == 0 {
		return existing, nil
	}
	var patchResp struct {
		Project model.Project `json:"project"`
	}
	if err := client.doJSON(ctx, http.MethodPatch, "/api/projects/"+url.PathEscape(existing.ID), patch, &patchResp); err != nil {
		return nil, fmt.Errorf("update remote project %q: %w", existing.ID, err)
	}
	return &patchResp.Project, nil
}

func formatCatalogEfforts(catalog config.ModelCatalog, driverName, modelName string) string {
	efforts := catalog.SupportedModelEfforts(driverName, modelName)
	if len(efforts) == 0 {
		return "none"
	}
	return strings.Join(efforts, ", ")
}

func ensureRemoteThread(
	ctx context.Context,
	client *remoteClient,
	proj *model.Project,
	threadKey, workspaceMode string,
	opts Options,
	loadCatalog func() (config.ModelCatalog, error),
	makeSetup func(config.ModelCatalog, string) projectSetup,
) (*model.Thread, *remoteProjectDetailResponse, string, string, string, bool, error) {
	detail, err := client.getProjectSummary(ctx, proj.ID)
	if err != nil {
		return nil, nil, "", "", "", false, fmt.Errorf("read remote project %q: %w", proj.ID, err)
	}

	flagEffort := strings.ToLower(strings.TrimSpace(opts.Effort))
	hasExplicitEffort := opts.ExplicitEffort || flagEffort != ""
	var turnDriver, turnModel, turnEffort string
	var turnEffortSet bool

	var target *model.Thread
	if threadKey == "" {
		for i := range detail.Threads {
			if detail.Threads[i].Role == "coordinator" {
				target = &detail.Threads[i]
				break
			}
		}
		if target == nil {
			return nil, nil, "", "", "", false, fmt.Errorf("remote project %q has no coordinator thread", proj.ID)
		}
	} else {
		target = matchThreadByKey(detail.Threads, threadKey)
		if target == nil {
			wsMode := workspaceMode
			if wsMode == "" {
				wsMode = "shared"
			}
			createDriver := proj.WorkerDriver
			createModel := proj.WorkerModel
			hasCustomRuntime := false
			var remoteCatalog config.ModelCatalog
			var catalogLoaded bool
			if opts.ExplicitDriver || opts.ExplicitModel || hasExplicitEffort {
				var err error
				remoteCatalog, err = loadCatalog()
				if err != nil {
					return nil, nil, "", "", "", false, err
				}
				catalogLoaded = true
			}
			if opts.ExplicitDriver || opts.ExplicitModel {
				setup := makeSetup(remoteCatalog, proj.WorkspacePath)
				reqDriver := setup.driver
				if !setup.explicitDriver && setup.explicitModel {
					if inferred := inferOrMatchDriver(setup.modelName, setup); inferred != "" {
						reqDriver = inferred
					} else {
						reqDriver = proj.WorkerDriver
					}
				}
				reqModel := setup.modelName
				if !setup.explicitModel && setup.explicitDriver && reqDriver == proj.WorkerDriver {
					reqModel = proj.WorkerModel
				}
				d, m, err := resolveDriverAndModel(reqDriver, reqModel, false, setup)
				if err != nil {
					return nil, nil, "", "", "", false, err
				}
				createDriver, createModel, hasCustomRuntime = d, m, true
				turnDriver, turnModel = d, m
			}
			// Validate --effort against the remote server's catalog BEFORE creating the thread so invalid effort never leaves orphan threads/worktrees.
			if hasExplicitEffort && catalogLoaded && !remoteCatalog.IsValidModelEffort(createDriver, createModel, flagEffort) {
				return nil, nil, "", "", "", false, fmt.Errorf("invalid --effort %q for driver %q (supported: %s)",
					opts.Effort, createDriver, formatCatalogEfforts(remoteCatalog, createDriver, createModel))
			}

			autoStart := false
			body := map[string]any{
				"title":          threadKey,
				"workspace_mode": wsMode,
				"auto_start":     autoStart,
				"reuse_existing": true,
			}
			if hasCustomRuntime {
				body["driver"] = createDriver
				body["model"] = createModel
			}
			var createResp struct {
				Thread model.Thread `json:"thread"`
				Reused bool         `json:"reused"`
			}
			if err := client.doJSON(ctx, http.MethodPost, "/api/projects/"+url.PathEscape(proj.ID)+"/threads", body, &createResp); err != nil {
				return nil, nil, "", "", "", false, fmt.Errorf("create remote thread %q: %w", threadKey, err)
			}
			created := createResp.Thread
			target = &created
		}
	}

	// Resolve explicit driver/model overrides for the turn (including when --thread selects the
	// Coordinator ID directly). Pass them atomically on POST /messages.
	targetDriver := target.Driver
	targetModel := target.Model
	var remoteCatalog config.ModelCatalog
	if opts.ExplicitDriver || opts.ExplicitModel || hasExplicitEffort {
		var err error
		remoteCatalog, err = loadCatalog()
		if err != nil {
			return nil, nil, "", "", "", false, err
		}
	}
	if opts.ExplicitDriver || opts.ExplicitModel {
		setup := makeSetup(remoteCatalog, proj.WorkspacePath)
		reqDriver := setup.driver
		if !setup.explicitDriver && setup.explicitModel {
			if inferred := inferOrMatchDriver(setup.modelName, setup); inferred != "" {
				reqDriver = inferred
			} else {
				reqDriver = target.Driver
			}
		}
		reqModel := setup.modelName
		if !setup.explicitModel && setup.explicitDriver && reqDriver == target.Driver {
			reqModel = target.Model
		}
		d, m, err := resolveDriverAndModel(reqDriver, reqModel, target.Role == "coordinator", setup)
		if err != nil {
			return nil, nil, "", "", "", false, err
		}
		targetDriver = d
		targetModel = m
		turnDriver, turnModel = d, m
	}

	if hasExplicitEffort {
		if !remoteCatalog.IsValidModelEffort(targetDriver, targetModel, flagEffort) {
			return nil, nil, "", "", "", false, fmt.Errorf("invalid --effort %q for driver %q (supported: %s)",
				opts.Effort, targetDriver, formatCatalogEfforts(remoteCatalog, targetDriver, targetModel))
		}
		if opts.ExplicitDriver || opts.ExplicitModel {
			// Model/driver override is applied atomically on POST /messages, so carry effort
			// on the same request instead of PATCHing effort against the thread's previous model.
			turnEffort, turnEffortSet = flagEffort, true
		} else if flagEffort != target.Effort {
			var patchResp struct {
				Thread model.Thread `json:"thread"`
			}
			if err := client.doJSON(ctx, http.MethodPatch, "/api/threads/"+url.PathEscape(target.ID), map[string]any{"effort": flagEffort}, &patchResp); err != nil {
				return nil, nil, "", "", "", false, fmt.Errorf("update remote thread %q: %w", target.ID, err)
			}
			updated := patchResp.Thread
			target = &updated
		}
	}

	return target, detail, turnDriver, turnModel, turnEffort, turnEffortSet, nil
}

func resolveRemoteCwd(raw string, isUnix, explicit bool) (string, error) {
	cwd := strings.TrimSpace(raw)
	if cwd == "" {
		var err error
		cwd, err = os.Getwd()
		if err != nil {
			return "", fmt.Errorf("determine working directory: %w", err)
		}
	}
	// When targeting a remote HTTP(S) server with an explicit --cwd, pass the remote path
	// through without requiring it to exist on the client's local filesystem.
	if !isUnix && explicit {
		return cwd, nil
	}
	cwd, err := resolvePath(cwd)
	if err != nil {
		return "", fmt.Errorf("resolve --cwd: %w", err)
	}
	if info, err := os.Stat(cwd); err != nil {
		return "", fmt.Errorf("inspect --cwd %q: %w", cwd, err)
	} else if !info.IsDir() {
		return "", fmt.Errorf("--cwd %q is not a directory", cwd)
	}
	return cwd, nil
}

func isRelevantPollTrigger(ev model.Event, projectID, targetThreadID string, waitProjectWorkers bool) bool {
	if evProj, _ := ev.Data["project_id"].(string); evProj != "" && evProj != projectID {
		return false
	}
	switch ev.Type {
	case "message.done", "thread.updated", "thread.created", "queue.updated", "message.created":
		if waitProjectWorkers {
			return true
		}
		if tid, _ := ev.Data["thread_id"].(string); tid != "" {
			return tid == targetThreadID
		}
		if thread, ok := decodeEventThread(ev.Data["thread"]); ok {
			return thread.ID == targetThreadID
		}
		return false
	default:
		return false
	}
}

func messagesAfter(messages []model.Message, lastBeforeMsgID string, beforeMsgIDs map[string]bool) []model.Message {
	if lastBeforeMsgID != "" {
		for i, m := range messages {
			if m.ID == lastBeforeMsgID {
				return messages[i+1:]
			}
		}
	}
	if len(beforeMsgIDs) == 0 {
		return messages
	}
	var out []model.Message
	for _, m := range messages {
		if !beforeMsgIDs[m.ID] {
			out = append(out, m)
		}
	}
	return out
}

func extractRunAssistantMessages(
	messages []model.Message,
	lastBeforeMsgID string,
	beforeMsgIDs map[string]bool,
	queuedID string,
	seenBeforeDequeue map[string]bool,
	matchedUserMsgID *string,
	submittedPrompt string,
) []model.Message {
	after := messagesAfter(messages, lastBeforeMsgID, beforeMsgIDs)
	if len(after) == 0 {
		return nil
	}
	userIdx := -1
	if *matchedUserMsgID != "" {
		for i, m := range after {
			if m.ID == *matchedUserMsgID {
				userIdx = i
				break
			}
		}
		// If our exact matchedUserMsgID is known but not present yet in after, search full slice.
		if userIdx == -1 {
			for i, m := range messages {
				if m.ID == *matchedUserMsgID {
					after = messages[i:]
					userIdx = 0
					break
				}
			}
		}
	}
	if userIdx == -1 {
		if queuedID == "" {
			for i, m := range after {
				if m.Role == "user" {
					userIdx = i
					*matchedUserMsgID = m.ID
					break
				}
			}
		} else {
			fallbackIdx := -1
			for i, m := range after {
				if m.Role != "user" || seenBeforeDequeue[m.ID] {
					continue
				}
				if fallbackIdx == -1 {
					fallbackIdx = i
				}
				if strings.TrimSpace(m.Content) == submittedPrompt {
					userIdx = i
				}
			}
			if userIdx == -1 {
				userIdx = fallbackIdx
			}
			if userIdx != -1 {
				*matchedUserMsgID = after[userIdx].ID
			}
		}
	}
	if userIdx == -1 {
		if queuedID != "" {
			return nil
		}
		var out []model.Message
		for _, m := range after {
			if m.Role == "assistant" {
				out = append(out, m)
			}
		}
		return out
	}
	var out []model.Message
	for _, m := range after[userIdx+1:] {
		if m.Role == "user" {
			break
		}
		if m.Role == "assistant" {
			out = append(out, m)
		}
	}
	return out
}

func buildWorkerSummaries(threads []model.Thread, beforeWorkers, touchedWorkers map[string]bool) []WorkerSummary {
	summaries := make([]WorkerSummary, 0)
	for _, t := range threads {
		if t.Role != "worker" {
			continue
		}
		createdInRun := !beforeWorkers[t.ID]
		if !createdInRun && !touchedWorkers[t.ID] {
			continue
		}
		pending := ""
		if t.PendingRequest != nil && t.PendingRequest.Status == "pending" {
			pending = t.PendingRequest.Question
		}
		summaries = append(summaries, WorkerSummary{
			ThreadID:       t.ID,
			Title:          t.Title,
			Status:         t.Status,
			Driver:         t.Driver,
			Model:          t.Model,
			WorkspaceMode:  t.WorkspaceMode,
			BranchName:     t.BranchName,
			LastSummary:    t.LastSummary,
			PendingRequest: pending,
			CreatedInRun:   createdInRun,
		})
	}
	slices.SortFunc(summaries, func(a, b WorkerSummary) int {
		if a.CreatedInRun != b.CreatedInRun {
			if a.CreatedInRun {
				return -1
			}
			return 1
		}
		return strings.Compare(a.ThreadID, b.ThreadID)
	})
	return summaries
}

func decodeEventThread(raw any) (model.Thread, bool) {
	if thread, ok := extractThread(raw); ok {
		return thread, true
	}
	if raw == nil {
		return model.Thread{}, false
	}
	data, err := json.Marshal(raw)
	if err != nil {
		return model.Thread{}, false
	}
	var thread model.Thread
	if err := json.Unmarshal(data, &thread); err != nil || thread.ID == "" {
		return model.Thread{}, false
	}
	return thread, true
}

func decodeEventMessage(raw any) (model.Message, bool) {
	if msg, ok := extractMessage(raw); ok {
		return msg, true
	}
	if raw == nil {
		return model.Message{}, false
	}
	data, err := json.Marshal(raw)
	if err != nil {
		return model.Message{}, false
	}
	var msg model.Message
	if err := json.Unmarshal(data, &msg); err != nil || msg.ID == "" {
		return model.Message{}, false
	}
	return msg, true
}

func queueContainsEventID(raw any, targetID string) bool {
	if raw == nil || targetID == "" {
		return false
	}
	items, ok := raw.([]any)
	if !ok {
		return false
	}
	for _, entry := range items {
		if obj, ok := entry.(map[string]any); ok {
			if id, _ := obj["id"].(string); id == targetID {
				return true
			}
		}
	}
	return false
}

func eventContainsQueueID(raw any, targetID string) bool {
	if raw == nil || targetID == "" {
		return false
	}
	switch ids := raw.(type) {
	case []string:
		return slices.Contains(ids, targetID)
	case []any:
		for _, v := range ids {
			if s, ok := v.(string); ok && s == targetID {
				return true
			}
		}
	}
	return false
}
