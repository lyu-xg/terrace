package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/lyu-xg/terrace/internal/config"
	"github.com/lyu-xg/terrace/internal/model"
)

const (
	maxLineSize    = 4 * 1024 * 1024
	hubReadTimeout = 20 * time.Second
	hubCallTimeout = 30 * time.Second
)

// Branch checks have a two-minute execution budget, plus Git preflight and
// the final ref transaction for a rebased landing.
func toolCallTimeout(tool string) time.Duration {
	switch tool {
	case "run_worker_check", "land_worker_thread":
		return 150 * time.Second
	default:
		return hubCallTimeout
	}
}

type ToolHandler func(ctx context.Context, id Identity, tool string, args map[string]any) (any, error)

// HubServer accepts capability-authenticated tool calls on a private Unix socket.
type HubServer struct {
	// AvailableDrivers supplies live worker choices for Coordinator discovery.
	// LocalAvailableDrivers excludes bridge-only drivers for project tasks.
	// Set both before Start. Omitting both preserves the standalone catalog.
	AvailableDrivers      func(projectID string) []string
	LocalAvailableDrivers func() []string

	path    string
	tokens  *TokenRegistry
	handler ToolHandler

	mu       sync.Mutex
	run      *hubRun
	draining *hubRun
}

type hubRun struct {
	listener *net.UnixListener
	cancel   context.CancelFunc
	clients  map[*net.UnixConn]struct{}
	workers  sync.WaitGroup
	stopped  chan struct{}
}

func NewHubServer(hubSockPath string, tokens *TokenRegistry, handler ToolHandler) *HubServer {
	return &HubServer{path: hubSockPath, tokens: tokens, handler: handler}
}

func (h *HubServer) Start() error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.run != nil {
		return errors.New("MCP hub is already listening")
	}
	if h.draining != nil {
		select {
		case <-h.draining.stopped:
			h.draining = nil
		default:
			return errors.New("MCP hub is still shutting down")
		}
	}
	if h.tokens == nil || h.handler == nil {
		return errors.New("MCP hub requires a token registry and a tool handler")
	}
	if err := PrepareUnixSocket(h.path, 0o700); err != nil {
		return err
	}
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: h.path, Net: "unix"})
	if err != nil {
		return fmt.Errorf("listen on MCP Unix socket: %w", err)
	}
	if err := os.Chmod(h.path, 0o600); err != nil {
		listener.Close()
		return fmt.Errorf("set MCP Unix socket permissions: %w", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	run := &hubRun{
		listener: listener, cancel: cancel, clients: make(map[*net.UnixConn]struct{}),
		stopped: make(chan struct{}),
	}
	h.run = run
	run.workers.Go(func() { h.accept(ctx, run) })
	return nil
}

// PrepareUnixSocket validates a filesystem Unix socket path, creates its parent
// directory if needed, and removes a stale socket after confirming its inode
// did not change between checks.
func PrepareUnixSocket(path string, dirPerm os.FileMode) error {
	maxPath := len(syscall.RawSockaddrUnix{}.Path) - 1
	if path == "" || strings.IndexByte(path, 0) >= 0 || strings.HasPrefix(path, "@") {
		return errors.New("Unix socket requires a filesystem path")
	}
	if len(path) > maxPath {
		return fmt.Errorf("Unix socket path is too long: %d bytes exceeds %d", len(path), maxPath)
	}
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return os.MkdirAll(filepath.Dir(path), dirPerm)
	}
	if err != nil {
		return fmt.Errorf("inspect Unix socket path: %w", err)
	}
	if info.Mode()&os.ModeSocket == 0 {
		return fmt.Errorf("Unix socket path is occupied by a non-socket file: %s", path)
	}
	conn, err := net.DialTimeout("unix", path, 500*time.Millisecond)
	if err == nil {
		conn.Close()
		return fmt.Errorf("Unix socket is already in use: %s", path)
	}
	if !errors.Is(err, syscall.ECONNREFUSED) && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("check existing Unix socket: %w", err)
	}
	current, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("recheck Unix socket path: %w", err)
	}
	if !os.SameFile(info, current) {
		return fmt.Errorf("Unix socket changed while checking it: %s", path)
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove stale Unix socket: %w", err)
	}
	return nil
}

func (h *HubServer) Close() error {
	_, err := h.close()
	return err
}

// Shutdown closes the socket and waits for accepted requests to finish.
func (h *HubServer) Shutdown(ctx context.Context) error {
	run, err := h.close()
	if run == nil {
		return err
	}
	select {
	case <-run.stopped:
		return err
	case <-ctx.Done():
		return errors.Join(err, ctx.Err())
	}
}

func (h *HubServer) close() (*hubRun, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.run == nil {
		return h.draining, nil
	}
	run := h.run
	h.run, h.draining = nil, run
	run.cancel()
	err := run.listener.Close()
	for conn := range run.clients {
		conn.Close()
	}
	go func() {
		run.workers.Wait()
		close(run.stopped)
	}()
	return run, err
}

func (h *HubServer) accept(ctx context.Context, run *hubRun) {
	for {
		conn, err := run.listener.AcceptUnix()
		if err != nil {
			return
		}
		h.mu.Lock()
		if h.run != run {
			h.mu.Unlock()
			conn.Close()
			return
		}
		run.clients[conn] = struct{}{}
		h.mu.Unlock()
		run.workers.Go(func() { h.serve(ctx, run, conn) })
	}
}

func (h *HubServer) serve(ctx context.Context, run *hubRun, conn *net.UnixConn) {
	defer func() {
		conn.Close()
		h.mu.Lock()
		delete(run.clients, conn)
		h.mu.Unlock()
	}()
	scanner := lineScanner(conn)
	out := jsonEncoder(conn)
	for {
		if err := conn.SetReadDeadline(time.Now().Add(hubReadTimeout)); err != nil {
			return
		}
		if !scanner.Scan() {
			if err := scanner.Err(); err != nil && !errors.Is(err, net.ErrClosed) {
				var netErr net.Error
				if errors.Is(err, bufio.ErrTooLong) {
					if conn.SetWriteDeadline(time.Now().Add(hubReadTimeout)) == nil {
						_ = out.Encode(hubError("MCP hub request exceeds maximum size"))
					}
				} else if !errors.As(err, &netErr) || !netErr.Timeout() {
					if conn.SetWriteDeadline(time.Now().Add(hubReadTimeout)) == nil {
						_ = out.Encode(hubError(fmt.Sprintf("read MCP hub request: %v", err)))
					}
				}
			}
			return
		}
		response := h.dispatch(ctx, scanner.Bytes())
		if err := conn.SetWriteDeadline(time.Now().Add(hubReadTimeout)); err != nil {
			return
		}
		if err := out.Encode(response); err != nil {
			return
		}
	}
}

func (h *HubServer) dispatch(ctx context.Context, line []byte) any {
	return h.DispatchForBridge(ctx, "", line)
}

func (h *HubServer) DispatchForBridge(ctx context.Context, bridgeID string, line []byte) any {
	var req struct {
		Token             json.RawMessage `json:"token"`
		Tool              json.RawMessage `json:"tool"`
		Args              json.RawMessage `json:"args"`
		ListWorkerDrivers bool            `json:"list_worker_drivers"`
		LocalOnly         bool            `json:"local_only"`
	}
	if err := json.Unmarshal(line, &req); err != nil {
		return hubError("invalid MCP hub request")
	}
	var token string
	// Missing or malformed tokens leave an empty string, which the registry never issues.
	_ = json.Unmarshal(req.Token, &token)
	id, boundBase, cancelBase, ok := h.tokens.bind(ctx, token, bridgeID)
	if !ok {
		return hubError("unauthorized MCP capability token")
	}
	defer cancelBase()
	if id.Role == "chat" {
		return hubError("unauthorized MCP capability token")
	}

	// Discovery must not dispatch a tool or mark an active turn as having used one.
	if req.ListWorkerDrivers {
		if id.Role != "coordinator" {
			return hubError("Only the Coordinator can list worker drivers.")
		}
		if req.LocalOnly {
			if h.LocalAvailableDrivers != nil {
				return h.LocalAvailableDrivers()
			}
			if h.AvailableDrivers != nil {
				// A combined inventory cannot establish local availability.
				return []string{}
			}
		}
		if h.AvailableDrivers == nil {
			return config.CatalogDriverOrder()
		}
		return h.AvailableDrivers(id.ProjectID)
	}

	var tool string
	if err := json.Unmarshal(req.Tool, &tool); err != nil || tool == "" {
		return hubError("invalid MCP tool name")
	}
	if id.Role != "coordinator" && coordinatorOnly(tool) {
		return hubError(fmt.Sprintf("Tool '%s' is only available to the Coordinator thread.", tool))
	}
	args := map[string]any{}
	if len(req.Args) > 0 {
		if !utf8.Valid(req.Args) || json.Unmarshal(req.Args, &args) != nil {
			return hubError("invalid MCP tool arguments")
		}
		if args == nil {
			args = map[string]any{}
		}
	}
	if bridgeID != "" && tool == "project_library_promote_file" {
		if name, data, ok := Evidence(ctx); ok {
			boundBase = WithEvidence(boundBase, name, data)
		}
	}
	bound, stop := context.WithTimeout(boundBase, toolCallTimeout(tool))
	defer stop()
	result, err := h.handler(bound, id, tool, args)
	if err != nil {
		var addressErr *model.AddressError
		if errors.As(err, &addressErr) {
			return addressErr
		}
		return hubError(err.Error())
	}
	return result
}

func hubError(message string) map[string]string {
	return map[string]string{"error": message}
}

func lineScanner(reader io.Reader) *bufio.Scanner {
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 4096), maxLineSize)
	return scanner
}

func jsonEncoder(writer io.Writer) *json.Encoder {
	encoder := json.NewEncoder(writer)
	encoder.SetEscapeHTML(false)
	return encoder
}

// Evidence belongs to one authenticated request. Keep file bytes out of
// tool arguments, which callers control and which may be logged.
type evidenceKey struct{}
type evidenceUpload struct {
	name string
	data []byte
}

func WithEvidence(ctx context.Context, name string, data []byte) context.Context {
	return context.WithValue(ctx, evidenceKey{}, evidenceUpload{name, data})
}
func Evidence(ctx context.Context) (string, []byte, bool) {
	e, ok := ctx.Value(evidenceKey{}).(evidenceUpload)
	return e.name, e.data, ok
}
