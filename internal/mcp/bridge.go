package mcp

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"os"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/lyu-xg/terrace/internal/config"
	"github.com/lyu-xg/terrace/internal/model"
)

type rpcRequest struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type bridgeEnv struct {
	readOnly                     bool
	explain                      bool
	externalReadOnly, federation bool
	svp                          bool
	scheduled                    bool
	forwardAsk                   bool
	channel                      bool
	socketPath                   string
	token                        string
	role                         string
	activity                     string
}

const ToolActivityPathEnv = "TERRACE_MCP_TOOL_ACTIVITY_PATH"

// RunStdioBridge serves MCP requests until stdin closes. Tool calls use the active turn's
// capability, while the configured role determines which tool schemas are advertised.
func RunStdioBridge(stdin io.Reader, stdout io.Writer) error {
	env := bridgeEnv{
		readOnly:         os.Getenv("TERRACE_ACCESS_MODE") == model.AccessReadOnly,
		explain:          os.Getenv("TERRACE_EXPLAIN_WORKER") == "true",
		externalReadOnly: os.Getenv("TERRACE_EXTERNAL_READ_ONLY") == "true", federation: os.Getenv("TERRACE_FEDERATION_TOOLS") == "true",
		svp:        os.Getenv("TERRACE_SVP_READ") == "true",
		scheduled:  os.Getenv("TERRACE_SVP_SCHEDULED") == "true",
		forwardAsk: os.Getenv("TERRACE_FORWARD_ASK") == "true",
		socketPath: os.Getenv("TERRACE_HUB_SOCK"),
		token:      os.Getenv("TERRACE_MCP_TOKEN"),
		channel:    os.Getenv("TERRACE_CHANNEL_BOUND") == "true", role: os.Getenv("TERRACE_THREAD_ROLE"),
		activity: os.Getenv(ToolActivityPathEnv),
	}
	scanner := lineScanner(stdin)
	encoder := jsonEncoder(stdout)
	for scanner.Scan() {
		var req rpcRequest
		if err := json.Unmarshal(scanner.Bytes(), &req); err != nil {
			continue
		}
		if len(req.ID) == 0 || string(req.ID) == "null" {
			continue // JSON-RPC notifications receive no response.
		}
		if err := encoder.Encode(env.handle(req)); err != nil {
			return err
		}
		if buffered, ok := stdout.(interface{ Flush() error }); ok {
			if err := buffered.Flush(); err != nil {
				return err
			}
		}
	}
	return scanner.Err()
}

func (env bridgeEnv) handle(req rpcRequest) rpcResponse {
	resp := rpcResponse{JSONRPC: "2.0", ID: req.ID}
	switch req.Method {
	case "initialize":
		resp.Result = map[string]any{
			"protocolVersion": "2024-11-05",
			"capabilities":    map[string]any{"tools": struct{}{}},
			"serverInfo":      map[string]string{"name": "terrace-project-hub", "version": "1.0.0"},
		}
	case "ping":
		resp.Result = struct{}{}
	case "tools/list":
		if env.explain {
			var tools []toolDefinition
			for _, tool := range sharedTools {
				if ExplainTool(tool.Name) {
					tools = append(tools, tool)
				}
			}
			resp.Result = map[string]any{"tools": tools}
			break
		}
		if env.externalReadOnly || env.readOnly {
			tools := []toolDefinition{}
			for _, t := range env.toolsForRole() {
				if (!env.externalReadOnly || model.ExternalReadTool(t.Name)) && (!env.readOnly || ReadOnlyWorkerTool(t.Name)) {
					if env.readOnly && t.Name == "report_to_coordinator" {
						props := maps.Clone(t.InputSchema.Properties)
						kind := props["kind"]
						kind.Enum = []string{"clarification", "dependency", "review"}
						props["kind"] = kind
						t.InputSchema.Properties = props
					}
					tools = append(tools, t)
				}
			}
			resp.Result = map[string]any{"tools": tools}
			break
		}
		if env.scheduled {
			tools := []toolDefinition{}
			if env.svp && env.role == "coordinator" {
				tools = svpTools
			}
			resp.Result = map[string]any{"tools": tools}
			break
		}
		tools := env.toolsForRole()
		if env.federation && !env.svp && env.role == "coordinator" {
			tools = append(tools, federationTools...)
		}
		if env.svp && env.role == "coordinator" {
			tools = append(tools, svpTools...)
		}
		if env.forwardAsk && env.role == "coordinator" {
			tools = append(tools, forwardRequest)
		}
		if env.channel && env.role == "coordinator" {
			tools = append(tools, channelNoReply, channelSend)
		}
		resp.Result = map[string]any{"tools": tools}
	case "tools/call":
		resp.Result = env.callTool(req.Params)
	default:
		resp.Error = &rpcError{Code: -32601, Message: "Method not found: " + req.Method}
	}
	return resp
}

type textContent struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type toolResult struct {
	Content []textContent `json:"content"`
	IsError bool          `json:"isError"`
}

func (env bridgeEnv) callTool(params json.RawMessage) toolResult {
	if env.activity != "" {
		if err := env.recordToolCall(); err != nil {
			return toolResult{Content: []textContent{{Type: "text", Text: "Hub error: could not record tool activity"}}, IsError: true}
		}
	}
	out, err := env.callHub(params)
	if err != nil {
		return toolResult{Content: []textContent{{Type: "text", Text: "Hub error: " + err.Error()}}, IsError: true}
	}
	var result struct {
		Error string `json:"error"`
	}
	// Successful handlers may return any JSON value. Hub errors use an object with a string error.
	json.Unmarshal(out, &result)
	return toolResult{Content: []textContent{{Type: "text", Text: string(out)}}, IsError: result.Error != ""}
}

// Mark the call before forwarding it. The CLI can exit before it reports a
// tool step, including while the hub is still processing the request.
func (env bridgeEnv) recordToolCall() error {
	err := os.Mkdir(env.activity, 0700)
	if errors.Is(err, os.ErrExist) {
		// A directory means a previous call started. A regular file means
		// the driver retired this attempt before any calls could start.
		if info, statErr := os.Lstat(env.activity); statErr == nil && info.IsDir() {
			return nil
		}
	}
	return err
}

func (env bridgeEnv) workerDrivers() []string {
	return env.discoverDrivers(false)
}

func (env bridgeEnv) localWorkerDrivers() []string {
	return env.discoverDrivers(true)
}

func (env bridgeEnv) discoverDrivers(localOnly bool) []string {
	if env.socketPath == "" {
		return config.LoadSettings().EnabledDriverOrder()
	}
	var drivers []string
	line, err := env.requestHub(map[string]any{"list_worker_drivers": true, "local_only": localOnly}, 2*time.Second)
	if err != nil || json.Unmarshal(line, &drivers) != nil {
		return nil
	}
	return drivers
}

func (env bridgeEnv) callHub(params json.RawMessage) ([]byte, error) {
	var call struct {
		Name      string         `json:"name"`
		Arguments map[string]any `json:"arguments"`
	}
	if len(params) > 0 {
		if !utf8.Valid(params) {
			return nil, errors.New("invalid UTF-8 in tool call")
		}
		if err := json.Unmarshal(params, &call); err != nil {
			return nil, fmt.Errorf("invalid tool call: %w", err)
		}
	}
	if env.socketPath == "" {
		return json.MarshalIndent(hubError("TERRACE_HUB_SOCK not configured"), "", "  ")
	}
	if call.Arguments == nil {
		call.Arguments = map[string]any{}
	}
	line, err := env.requestHub(map[string]any{"tool": call.Name, "args": call.Arguments}, toolCallTimeout(call.Name)+5*time.Second)
	if err != nil {
		return nil, err
	}
	// Preserve the compact hub payload for byte-budgeted reads.
	switch call.Name {
	case "svp_overview", "svp_detail", "read_worker_thread", "get_comparison", "list_worker_runtimes", "list_worker_threads",
		"project_library_read", "read_note", "read_board", "project_memory_list":
		if !json.Valid(line) {
			return nil, errors.New("invalid JSON response from Project Hub")
		}
		return line, nil
	}
	var pretty bytes.Buffer
	if err := json.Indent(&pretty, line, "", "  "); err != nil {
		return nil, err
	}
	return pretty.Bytes(), nil
}

// A rolling restart can temporarily remove the socket or leave it without a
// listener. Only dial failures are retryable. Once connected, even a failed
// write may have delivered a side-effecting request.
func (env bridgeEnv) dialHub(deadline time.Time) (net.Conn, error) {
	const maxAttempts = 6 // Initial dial plus waits of 50, 100, 200, 400 and 800 ms.
	backoff := 50 * time.Millisecond
	for attempt := 1; ; attempt++ {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return nil, os.ErrDeadlineExceeded
		}
		conn, err := net.DialTimeout("unix", env.socketPath, min(remaining, hubCallTimeout))
		if err == nil || attempt == maxAttempts ||
			(!errors.Is(err, syscall.ENOENT) && !errors.Is(err, syscall.ECONNREFUSED)) {
			return conn, err
		}
		if time.Until(deadline) <= backoff {
			return nil, err
		}
		time.Sleep(backoff)
		backoff *= 2
	}
}

func (env bridgeEnv) requestHub(req map[string]any, timeout time.Duration) ([]byte, error) {
	deadline := time.Now().Add(timeout)
	conn, err := env.dialHub(deadline)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	if err := conn.SetDeadline(deadline); err != nil {
		return nil, err
	}
	req["token"] = env.token
	if err := jsonEncoder(conn).Encode(req); err != nil {
		return nil, err
	}
	line, err := bufio.NewReader(conn).ReadBytes('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	line = bytes.TrimSpace(line)
	if len(line) == 0 {
		return nil, errors.New("empty response from Project Hub")
	}
	return line, nil
}
