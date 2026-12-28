package driver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"sync"
	"time"

	"github.com/lyu-xg/terrace/internal/model"
)

const (
	codexSteerTimeout          = 5 * time.Second
	codexHandshakeTimeout      = 30 * time.Second
	codexWriteTimeout          = 5 * time.Second
	codexInterruptWriteTimeout = 100 * time.Millisecond
	codexInterruptGrace        = 300 * time.Millisecond
)

var (
	errCodexRPCClosed        = errors.New("Codex app-server RPC connection closed")
	errCodexTurnNotSteerable = errors.New("Codex turn is no longer active or steerable")
)

type codexActiveKey struct {
	driver   cliDriver
	threadID string
}

var (
	codexActiveMu sync.Mutex
	codexActive   = map[codexActiveKey]*codexRPC{}
)

func registerCodexRPC(key codexActiveKey, rpc *codexRPC) error {
	codexActiveMu.Lock()
	defer codexActiveMu.Unlock()
	if codexActive[key] != nil {
		return errors.New("a Codex turn is already active for this thread")
	}
	codexActive[key] = rpc
	return nil
}

func unregisterCodexRPC(key codexActiveKey, rpc *codexRPC) {
	codexActiveMu.Lock()
	if codexActive[key] == rpc {
		delete(codexActive, key)
	}
	codexActiveMu.Unlock()
}

func lookupCodexRPC(key codexActiveKey) *codexRPC {
	codexActiveMu.Lock()
	defer codexActiveMu.Unlock()
	return codexActive[key]
}

type codexRPCError struct {
	Code    int64
	Message string
	Data    any
}

func (e *codexRPCError) Error() string {
	if e == nil {
		return ""
	}
	if e.Message != "" {
		return fmt.Sprintf("Codex RPC error %d: %s", e.Code, e.Message)
	}
	return fmt.Sprintf("Codex RPC error %d", e.Code)
}

type codexRPCResponse struct {
	Result any
	Err    *codexRPCError
}

type codexResponseKind int

const (
	codexRespNormal codexResponseKind = iota
	codexRespThread
	codexRespTurnStart
	codexRespSteer
)

type codexPendingCall struct {
	ch             chan codexRPCResponse
	kind           codexResponseKind
	expectedTurnID string // for codexRespSteer
}

type codexServerRequest struct {
	ID     any
	Method string
	Params object
}

type codexStdin interface {
	io.WriteCloser
	SetWriteDeadline(time.Time) error
}

type codexRPC struct {
	stdin       codexStdin
	runCtx      context.Context
	stop        context.CancelCauseFunc
	shutdown    func()
	done        chan struct{}
	turnReady   chan struct{}
	turnDoneCh  chan struct{}
	serverReqCh chan codexServerRequest

	writeLock   chan struct{}
	stdinClosed bool

	mu              sync.Mutex
	nextID          int64
	pending         map[string]codexPendingCall
	remoteThreadID  string
	activeTurnID    string
	turnReadyClosed bool
	turnDoneClosed  bool
	turnDone        bool
	inFlightSteers  int
	handshakeErr    error
}

func newCodexRPC(stdin codexStdin, runCtx context.Context, stop context.CancelCauseFunc, shutdown func()) *codexRPC {
	return &codexRPC{
		stdin:       stdin,
		writeLock:   make(chan struct{}, 1),
		runCtx:      runCtx,
		stop:        stop,
		shutdown:    shutdown,
		done:        make(chan struct{}),
		turnReady:   make(chan struct{}),
		turnDoneCh:  make(chan struct{}),
		serverReqCh: make(chan codexServerRequest, 64),
		pending:     make(map[string]codexPendingCall),
	}
}

func (rpc *codexRPC) closeStdin() {
	_ = rpc.stdin.SetWriteDeadline(time.Now())
	rpc.writeLock <- struct{}{}
	already := rpc.stdinClosed
	rpc.stdinClosed = true
	<-rpc.writeLock
	if !already {
		_ = rpc.stdin.Close()
	}
}

func (rpc *codexRPC) sendJSON(ctx context.Context, payload any) error {
	data, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	data = append(data, '\n')
	select {
	case rpc.writeLock <- struct{}{}:
		defer func() { <-rpc.writeLock }()
	case <-ctx.Done():
		return ctx.Err()
	}
	if rpc.stdinClosed {
		return os.ErrClosed
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	deadline := time.Now().Add(codexWriteTimeout)
	if ctxDeadline, hasDeadline := ctx.Deadline(); hasDeadline && ctxDeadline.Before(deadline) {
		deadline = ctxDeadline
	}
	if err := rpc.stdin.SetWriteDeadline(deadline); err != nil {
		return err
	}
	interrupted := make(chan struct{})
	stopWrite := context.AfterFunc(ctx, func() {
		_ = rpc.stdin.SetWriteDeadline(time.Now())
		close(interrupted)
	})
	n, err := rpc.stdin.Write(data)
	if !stopWrite() {
		<-interrupted
	}
	if err != nil && n > 0 && n < len(data) {
		// Partial write left an unterminated frame on stdin; close the pipe so
		// later RPC messages cannot be concatenated onto corrupt framing.
		if !rpc.stdinClosed {
			rpc.stdinClosed = true
			_ = rpc.stdin.Close()
		}
		rpc.stop(fmt.Errorf("partial Codex RPC stdin write: %w", err))
	}
	return err
}

func rpcIDKey(id any) (string, bool) {
	switch v := id.(type) {
	case nil:
		return "", false
	case string:
		return "s:" + v, true
	case int64:
		return "n:" + strconv.FormatInt(v, 10), true
	case int:
		return "n:" + strconv.Itoa(v), true
	case float64:
		return "n:" + strconv.FormatInt(int64(v), 10), true
	case json.Number:
		return "n:" + v.String(), true
	default:
		return fmt.Sprintf("o:%v", v), true
	}
}

func (rpc *codexRPC) call(ctx context.Context, method string, params any, kind codexResponseKind) (any, error) {
	rpc.mu.Lock()
	rpc.nextID++
	id := rpc.nextID
	idKey, _ := rpcIDKey(id)
	ch := make(chan codexRPCResponse, 1)
	rpc.pending[idKey] = codexPendingCall{ch: ch, kind: kind}
	rpc.mu.Unlock()

	payload := object{"id": id, "method": method}
	if params != nil {
		payload["params"] = params
	}
	if err := rpc.sendJSON(ctx, payload); err != nil {
		rpc.mu.Lock()
		delete(rpc.pending, idKey)
		rpc.mu.Unlock()
		return nil, fmt.Errorf("write Codex RPC %s: %w", method, err)
	}

	select {
	case resp := <-ch:
		if resp.Err != nil {
			return nil, resp.Err
		}
		return resp.Result, nil
	case <-rpc.done:
		select {
		case resp := <-ch:
			if resp.Err != nil {
				return nil, resp.Err
			}
			return resp.Result, nil
		default:
			return nil, errCodexRPCClosed
		}
	case <-ctx.Done():
		rpc.mu.Lock()
		delete(rpc.pending, idKey)
		rpc.mu.Unlock()
		select {
		case resp := <-ch:
			if resp.Err != nil {
				return nil, resp.Err
			}
			return resp.Result, nil
		default:
			return nil, fmt.Errorf("wait for Codex RPC %s: %w", method, ctx.Err())
		}
	}
}

func (rpc *codexRPC) notify(ctx context.Context, method string, params any) error {
	payload := object{"method": method}
	if params != nil {
		payload["params"] = params
	}
	if err := rpc.sendJSON(ctx, payload); err != nil {
		return fmt.Errorf("write Codex RPC notification %s: %w", method, err)
	}
	return nil
}

func (rpc *codexRPC) runServerRequestResponder(stopCh <-chan struct{}) {
	for {
		select {
		case req, ok := <-rpc.serverReqCh:
			if !ok {
				return
			}
			rpc.replyServerRequest(req)
		case <-stopCh:
			return
		case <-rpc.done:
			return
		}
	}
}

func (rpc *codexRPC) enqueueServerRequest(id any, method string, params object) {
	req := codexServerRequest{ID: id, Method: method, Params: params}
	select {
	case rpc.serverReqCh <- req:
	default:
		rpc.stop(fmt.Errorf("Codex app-server server request queue overflow on %s", method))
	}
}

func (rpc *codexRPC) replyServerRequest(req codexServerRequest) {
	reply := codexSafeDeclineResponse(req.ID, req.Method)
	ctx, cancel := context.WithTimeout(rpc.runCtx, 2*time.Second)
	defer cancel()
	if err := rpc.sendJSON(ctx, reply); err != nil {
		rpc.mu.Lock()
		active := !rpc.turnDone
		rpc.mu.Unlock()
		if active && rpc.runCtx.Err() == nil && !errors.Is(err, os.ErrClosed) {
			rpc.stop(fmt.Errorf("reply to Codex server request %s: %w", req.Method, err))
		}
	}
}

// codexSafeDeclineResponse builds an immediate, schema-valid decline/error
// JSON-RPC response for any unexpected ServerRequest so the child process can
// never deadlock waiting on interactive UI input.
func codexSafeDeclineResponse(id any, method string) object {
	switch method {
	case "item/commandExecution/requestApproval", "item/fileChange/requestApproval":
		return object{"id": id, "result": object{"decision": "decline"}}
	case "applyPatchApproval", "execCommandApproval":
		return object{"id": id, "result": object{
			"decision": object{
				"denied": object{"rejection": "interactive approvals are disabled in non-interactive Terrace turns"},
			},
		}}
	case "mcpServer/elicitation/request":
		return object{"id": id, "result": object{"action": "decline"}}
	case "item/tool/requestUserInput":
		return object{"id": id, "result": object{"answers": object{}}}
	case "item/permissions/requestApproval":
		return object{"id": id, "result": object{"permissions": object{}}}
	case "item/tool/call":
		return object{"id": id, "result": object{"contentItems": []any{}, "success": false}}
	default:
		return object{
			"id": id,
			"error": object{
				"code":    -32601,
				"message": fmt.Sprintf("unsupported client server request %q", method),
			},
		}
	}
}

func (rpc *codexRPC) startHandshake(d codexDriver, req model.TurnRequest) <-chan struct{} {
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		hctx, cancel := context.WithTimeout(rpc.runCtx, codexHandshakeTimeout)
		defer cancel()

		err := rpc.handshake(hctx, d, req)
		if err != nil {
			rpc.mu.Lock()
			rpc.handshakeErr = err
			if !rpc.turnReadyClosed {
				close(rpc.turnReady)
				rpc.turnReadyClosed = true
			}
			rpc.mu.Unlock()
			rpc.shutdown()
		}
	}()
	return finished
}

func (rpc *codexRPC) initialize(ctx context.Context, capabilities object) error {
	initParams := object{
		"clientInfo": object{
			"name":    "terrace",
			"title":   "Terrace",
			"version": "1.0.0",
		},
		"capabilities": capabilities,
	}
	if _, err := rpc.call(ctx, "initialize", initParams, codexRespNormal); err != nil {
		return err
	}
	return rpc.notify(ctx, "initialized", nil)
}

func (rpc *codexRPC) handshake(ctx context.Context, d codexDriver, req model.TurnRequest) error {
	if err := rpc.initialize(ctx, nil); err != nil {
		return err
	}

	threadParams := object{
		"approvalPolicy": "never",
		"sandbox":        codexSandboxMode(req),
	}
	if req.Model != "" {
		threadParams["model"] = req.Model
	}
	if req.Workdir != "" {
		threadParams["cwd"] = req.Workdir
	}
	if req.Role == "chat" {
		threadParams["baseInstructions"] = req.SystemContext
	} else if instructions := codexDeveloperInstructions(req); instructions != "" {
		threadParams["developerInstructions"] = instructions
	}
	if d.validEffort(req.Model, req.Effort) {
		threadParams["config"] = object{"model_reasoning_effort": req.Effort}
	}

	var threadResult any
	var err error
	if req.RemoteSessionID != "" {
		threadParams["threadId"] = req.RemoteSessionID
		threadParams["excludeTurns"] = true
		threadResult, err = rpc.call(ctx, "thread/resume", threadParams, codexRespThread)
	} else {
		threadResult, err = rpc.call(ctx, "thread/start", threadParams, codexRespThread)
	}
	if err != nil {
		return err
	}

	remoteThreadID := asString(asObject(asObject(threadResult)["thread"])["id"])
	if remoteThreadID == "" {
		remoteThreadID = req.RemoteSessionID
	}
	if remoteThreadID == "" {
		return errors.New("Codex app-server returned no thread id")
	}
	rpc.setRemoteThreadID(remoteThreadID)

	turnParams := object{
		"threadId":       remoteThreadID,
		"input":          codexUserInput(req),
		"approvalPolicy": "never",
		"sandboxPolicy":  codexSandboxPolicy(req),
	}
	if req.Model != "" {
		turnParams["model"] = req.Model
	}
	if d.validEffort(req.Model, req.Effort) {
		turnParams["effort"] = req.Effort
	}
	if req.Workdir != "" {
		turnParams["cwd"] = req.Workdir
	}
	turnResult, err := rpc.call(ctx, "turn/start", turnParams, codexRespTurnStart)
	if err != nil {
		return err
	}
	turnID := asString(asObject(asObject(turnResult)["turn"])["id"])
	if turnID == "" {
		rpc.mu.Lock()
		turnID = rpc.activeTurnID
		rpc.mu.Unlock()
	}
	if turnID == "" {
		return errors.New("Codex app-server returned no turn id")
	}
	rpc.noteTurnStarted(remoteThreadID, turnID)
	return nil
}

func (rpc *codexRPC) activeTurn() string {
	rpc.mu.Lock()
	defer rpc.mu.Unlock()
	return rpc.activeTurnID
}

func (rpc *codexRPC) setRemoteThreadID(id string) {
	if id == "" {
		return
	}
	rpc.mu.Lock()
	if rpc.remoteThreadID == "" {
		rpc.remoteThreadID = id
	}
	rpc.mu.Unlock()
}

func (rpc *codexRPC) noteTurnStarted(threadID, turnID string) {
	rpc.mu.Lock()
	if threadID != "" && rpc.remoteThreadID != "" && threadID != rpc.remoteThreadID {
		rpc.mu.Unlock()
		return
	}
	if threadID != "" && rpc.remoteThreadID == "" {
		rpc.remoteThreadID = threadID
	}
	if turnID != "" && !rpc.turnDone && rpc.activeTurnID == "" {
		rpc.activeTurnID = turnID
	}
	if !rpc.turnReadyClosed && (rpc.activeTurnID != "" || rpc.turnDone) {
		close(rpc.turnReady)
		rpc.turnReadyClosed = true
	}
	rpc.mu.Unlock()
}

func (rpc *codexRPC) markTurnCompleted() {
	rpc.mu.Lock()
	rpc.turnDone = true
	rpc.activeTurnID = ""
	if !rpc.turnReadyClosed {
		close(rpc.turnReady)
		rpc.turnReadyClosed = true
	}
	if !rpc.turnDoneClosed {
		close(rpc.turnDoneCh)
		rpc.turnDoneClosed = true
	}
	waiting := rpc.inFlightSteers > 0
	rpc.mu.Unlock()
	if !waiting {
		rpc.shutdown()
	}
}

func (rpc *codexRPC) getHandshakeErr() error {
	rpc.mu.Lock()
	defer rpc.mu.Unlock()
	return rpc.handshakeErr
}

// dispatchResponse resolves a JSON-RPC response frame on the stdout reader
// goroutine. Hooks run before unblocking callers so stream state and emit
// stay strictly single-goroutine owned.
func (rpc *codexRPC) dispatchResponse(event object, onThread func(thread object), onTurnStart func(turnID string), onSteerAccepted func()) bool {
	idKey, ok := rpcIDKey(event["id"])
	if !ok {
		return false
	}

	resp := codexRPCResponse{Result: event["result"]}
	if errObj := asObject(event["error"]); len(errObj) > 0 {
		code := int64(tokens(errObj["code"]))
		if f, ok := errObj["code"].(float64); ok {
			code = int64(f)
		}
		resp.Err = &codexRPCError{
			Code:    code,
			Message: firstText(errObj["message"], displayText(errObj)),
			Data:    errObj["data"],
		}
	}

	rpc.mu.Lock()
	pending, exists := rpc.pending[idKey]
	if !exists {
		rpc.mu.Unlock()
		return false
	}
	var confirmedThread object
	var confirmedTurnID string
	steerAccepted := false
	if pending.kind == codexRespSteer {
		steerAccepted, _ = validateCodexSteerResponse(resp, pending.expectedTurnID)
	}
	if resp.Err == nil {
		switch pending.kind {
		case codexRespThread:
			thread := asObject(asObject(resp.Result)["thread"])
			if threadID := asString(thread["id"]); threadID != "" {
				if rpc.remoteThreadID == "" {
					rpc.remoteThreadID = threadID
				}
				confirmedThread = thread
			}
		case codexRespTurnStart:
			if turnID := asString(asObject(asObject(resp.Result)["turn"])["id"]); turnID != "" {
				if !rpc.turnDone && rpc.activeTurnID == "" {
					rpc.activeTurnID = turnID
				}
				if !rpc.turnReadyClosed && (rpc.activeTurnID != "" || rpc.turnDone) {
					close(rpc.turnReady)
					rpc.turnReadyClosed = true
				}
				confirmedTurnID = turnID
			}
		}
	}
	rpc.mu.Unlock()

	// Run stream callbacks on the reader goroutine before releasing the caller.
	if confirmedThread != nil && onThread != nil {
		onThread(confirmedThread)
	}
	if confirmedTurnID != "" && onTurnStart != nil {
		onTurnStart(confirmedTurnID)
	}
	if steerAccepted && onSteerAccepted != nil {
		onSteerAccepted()
	}

	// Atomically remove pending and deliver to its buffered channel under rpc.mu
	// so a racing timeout cannot observe pending deleted with an empty channel.
	rpc.mu.Lock()
	if cur, still := rpc.pending[idKey]; still && cur.ch == pending.ch {
		delete(rpc.pending, idKey)
		pending.ch <- resp
	}
	rpc.mu.Unlock()
	return true
}

func (rpc *codexRPC) steer(ctx context.Context, prompt string) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	steerCtx, cancel := context.WithTimeout(ctx, codexSteerTimeout)
	defer cancel()
	stopOnRun := context.AfterFunc(rpc.runCtx, cancel)
	defer stopOnRun()

	select {
	case <-rpc.turnReady:
	case <-rpc.done:
		return false, errCodexTurnNotSteerable
	case <-steerCtx.Done():
		if rpc.runCtx.Err() != nil {
			return false, errCodexTurnNotSteerable
		}
		return false, steerCtx.Err()
	}

	rpc.mu.Lock()
	if rpc.turnDone || rpc.remoteThreadID == "" || rpc.activeTurnID == "" {
		rpc.mu.Unlock()
		return false, errCodexTurnNotSteerable
	}
	threadID := rpc.remoteThreadID
	expectedTurnID := rpc.activeTurnID
	rpc.nextID++
	id := rpc.nextID
	idKey, _ := rpcIDKey(id)
	ch := make(chan codexRPCResponse, 1)
	rpc.pending[idKey] = codexPendingCall{ch: ch, kind: codexRespSteer, expectedTurnID: expectedTurnID}
	rpc.inFlightSteers++
	rpc.mu.Unlock()

	finishSteer := func(removePending bool) bool {
		rpc.mu.Lock()
		if removePending {
			delete(rpc.pending, idKey)
		}
		rpc.inFlightSteers--
		shouldShutdown := rpc.turnDone && rpc.inFlightSteers == 0
		turnAlreadyDone := rpc.turnDone
		rpc.mu.Unlock()
		if shouldShutdown {
			rpc.shutdown()
		}
		return turnAlreadyDone
	}

	payload := object{
		"id":     id,
		"method": "turn/steer",
		"params": object{
			"threadId":       threadID,
			"expectedTurnId": expectedTurnID,
			"input": []object{
				{"type": "text", "text": prompt},
			},
		},
	}
	if err := rpc.sendJSON(steerCtx, payload); err != nil {
		finishSteer(true)
		return false, fmt.Errorf("write Codex turn/steer: %w", err)
	}

	select {
	case resp := <-ch:
		finishSteer(false)
		return validateCodexSteerResponse(resp, expectedTurnID)
	case <-rpc.done:
		select {
		case resp := <-ch:
			finishSteer(false)
			return validateCodexSteerResponse(resp, expectedTurnID)
		default:
			finishSteer(true)
			return false, errCodexTurnNotSteerable
		}
	case <-steerCtx.Done():
		rpc.mu.Lock()
		delete(rpc.pending, idKey)
		rpc.mu.Unlock()
		select {
		case resp := <-ch:
			finishSteer(false)
			return validateCodexSteerResponse(resp, expectedTurnID)
		default:
			turnDone := finishSteer(false)
			if rpc.runCtx.Err() != nil || turnDone {
				return false, errCodexTurnNotSteerable
			}
			err := ctx.Err()
			if err == nil {
				err = steerCtx.Err()
			}
			rpc.stop(fmt.Errorf("wait for Codex turn/steer acknowledgement: %w", err))
			return false, err
		}
	}
}

func validateCodexSteerResponse(resp codexRPCResponse, expectedTurnID string) (bool, error) {
	if resp.Err != nil {
		return false, resp.Err
	}
	ackTurnID := asString(asObject(resp.Result)["turnId"])
	if ackTurnID == "" {
		return false, errors.New("Codex turn/steer response omitted turnId")
	}
	if expectedTurnID != "" && ackTurnID != expectedTurnID {
		return false, fmt.Errorf("Codex turn/steer returned turnId %q, expected %q", ackTurnID, expectedTurnID)
	}
	return true, nil
}

func (rpc *codexRPC) interrupt() bool {
	rpc.mu.Lock()
	threadID := rpc.remoteThreadID
	turnID := rpc.activeTurnID
	if threadID == "" || turnID == "" || rpc.turnDone {
		rpc.mu.Unlock()
		return false
	}
	rpc.nextID++
	id := rpc.nextID
	rpc.mu.Unlock()

	// Bound both waiting for a concurrent request to finish writing and the
	// interrupt write itself, so a wedged pipe still reaches group cleanup.
	ctx, cancel := context.WithTimeout(context.Background(), codexInterruptWriteTimeout)
	defer cancel()
	return rpc.sendJSON(ctx, object{
		"id":     id,
		"method": "turn/interrupt",
		"params": object{"threadId": threadID, "turnId": turnID},
	}) == nil
}
