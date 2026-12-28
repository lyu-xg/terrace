// Package driver adapts Terrace turns to the supported streaming CLIs.
package driver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/lyu-xg/terrace/internal/config"
	"github.com/lyu-xg/terrace/internal/model"
)

type Registry struct {
	drivers map[string]model.AgentDriver
}

func NewRegistry(cfg *config.Config) *Registry {
	return &Registry{drivers: map[string]model.AgentDriver{
		"agy":    agyDriver{cliDriver: cliDriver{name: "agy", bin: cfg.AgyBin, cfg: cfg}},
		"codex":  codexDriver{cliDriver{name: "codex", bin: cfg.CodexBin, cfg: cfg}},
		"claude": &claudeDriver{cliDriver: cliDriver{name: "claude", bin: cfg.ClaudeBin, cfg: cfg}},
		"pi":     &piDriver{cliDriver: cliDriver{name: "pi", bin: cfg.PiBin, cfg: cfg}},
	}}
}

func (r *Registry) Get(name string) (model.AgentDriver, error) {
	if driver, ok := r.drivers[name]; ok {
		return driver, nil
	}
	return nil, fmt.Errorf("unknown agent driver %q", name)
}

type cliDriver struct {
	name string
	bin  string
	cfg  *config.Config
}

func (d cliDriver) validEffort(modelName, effort string) bool {
	if effort == "" {
		return false
	}
	if d.cfg != nil {
		return d.cfg.IsValidModelEffort(d.name, modelName, effort)
	}
	return config.IsValidModelEffort(d.name, modelName, effort)
}

func (d cliDriver) Name() string { return d.name }

func (d cliDriver) SupportsNativeSteer() bool { return false }

func (d cliDriver) SteerActiveTurn(context.Context, string, string) (bool, error) {
	return false, nil
}

type mcpServer struct {
	Command string            `json:"command"`
	Args    []string          `json:"args"`
	Env     map[string]string `json:"env"`
}

func bridgeConfig(req model.TurnRequest) (mcpServer, error) {
	if req.Role == "chat" || req.Compact || req.Scheduled == model.ProjectHeartbeat {
		return mcpServer{}, nil
	}
	command := req.MCPBridgeCmd
	if len(command) == 0 {
		bin, err := os.Executable()
		if err != nil {
			return mcpServer{}, fmt.Errorf("resolve Terrace MCP bridge: %w", err)
		}
		command = []string{bin, "mcp-bridge"}
	}
	if command[0] == "" {
		return mcpServer{}, errors.New("Terrace MCP bridge command is empty")
	}
	env := map[string]string{"TERRACE_HUB_SOCK": req.HubSock, "TERRACE_MCP_TOKEN": req.MCPToken, "TERRACE_THREAD_ROLE": req.Role}
	env["TERRACE_FORWARD_ASK"] = strconv.FormatBool(req.CanForwardAsk)
	if workerReadOnly(req) {
		env["TERRACE_ACCESS_MODE"] = model.AccessReadOnly
	}
	if model.IsExplainWorker(req.ThreadID) {
		env["TERRACE_EXPLAIN_WORKER"] = "true"
	}
	if req.SVP {
		env["TERRACE_SVP_READ"] = "true"
	}
	if req.ExternalReadOnly {
		env["TERRACE_EXTERNAL_READ_ONLY"] = "true"
	}
	if req.FederationTools {
		env["TERRACE_FEDERATION_TOOLS"] = "true"
	}
	if req.ScheduledBrief || req.Scheduled == model.ScheduledBrief {
		env["TERRACE_SVP_SCHEDULED"] = "true"
	}
	if req.ChannelBound {
		env["TERRACE_CHANNEL_BOUND"] = "true"
	}
	return mcpServer{Command: command[0], Args: append([]string{}, command[1:]...), Env: env}, nil
}

func workerReadOnly(req model.TurnRequest) bool {
	return req.ReadOnly || model.IsExplainWorker(req.ThreadID)
}

func readOnlyTools(req model.TurnRequest) []string {
	if req.Scheduled == model.ProjectHeartbeat {
		return nil
	}
	if !req.ExternalReadOnly {
		return []string{"mcp__project_hub__svp_overview", "mcp__project_hub__svp_detail"}
	}
	names := model.ExternalReadTools()
	for i := range names {
		names[i] = "mcp__project_hub__" + names[i]
	}
	return names
}

// A temporary briefing session must never replace the interactive session.
func briefEvents(emit func(model.DriverEvent)) func(model.DriverEvent) {
	return func(ev model.DriverEvent) {
		if ev.Type != "session_id" {
			emit(ev)
		}
	}
}

func writeMCPConfig(path string, bridge mcpServer) error {
	config := struct {
		MCPServers map[string]mcpServer `json:"mcpServers"`
	}{map[string]mcpServer{"project_hub": bridge}}
	if bridge.Command == "" {
		clear(config.MCPServers)
	}
	data, err := json.MarshalIndent(config, "", "  ")
	if err != nil {
		return err
	}
	return writePrivateFile(path, data)
}

// Replace previous files atomically, including files created with wider
// permissions by the Python backend.
func writePrivateFile(path string, data []byte) error {
	file, err := os.CreateTemp(filepath.Dir(path), ".terrace-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	_, writeErr := file.Write(data)
	if err := errors.Join(writeErr, file.Close()); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	return os.Rename(file.Name(), path)
}

func appendModel(args []string, flag, modelName string) []string {
	if modelName != "" {
		return append(args, flag, modelName)
	}
	return args
}

func appendExtraDirs(args []string, req model.TurnRequest, requireExisting bool) []string {
	for _, dir := range req.ExtraDirs {
		if dir == "" || dir == req.Workdir {
			continue
		}
		if requireExisting {
			if _, err := os.Stat(dir); err != nil {
				continue
			}
		}
		args = append(args, "--add-dir", dir)
	}
	return args
}

type object = map[string]any

func asObject(v any) object {
	m, _ := v.(map[string]any)
	return m
}

func asArray(v any) []any {
	items, _ := v.([]any)
	return items
}

func asString(v any) string {
	s, _ := v.(string)
	return s
}

func firstText(values ...any) string {
	for _, value := range values {
		if s := asString(value); s != "" {
			return s
		}
	}
	return ""
}

func displayText(value any) string {
	switch v := value.(type) {
	case nil:
		return ""
	case string:
		return v
	default:
		data, _ := json.Marshal(v)
		return string(data)
	}
}

func truncatedOutput(value any) string {
	text := displayText(value)
	characters := 0
	for offset := range text {
		if characters == 4000 {
			return strings.Clone(text[:offset])
		}
		characters++
	}
	return text
}

func tokens(value any) int {
	switch v := value.(type) {
	case float64:
		return int(v)
	case string:
		n, _ := strconv.Atoi(v)
		return n
	default:
		return 0
	}
}

type tracePendingChunk struct {
	kind string
	tail string
}

type turnStream struct {
	quotaReset    int
	quotaRejected bool
	emit          func(model.DriverEvent)
	token         string
	terminal      bool
	tracePending  map[string]tracePendingChunk
}

// SteerAcceptedEvent is emitted from the goroutine that reads the stream,
// before any output that follows the acknowledgement.
const SteerAcceptedEvent = model.SteerAcceptedEvent

func (s *turnStream) send(kind string, data object) {
	s.emit(model.DriverEvent{Type: kind, Data: data})
}

func (s *turnStream) session(id string) {
	if id != "" {
		s.send("session_id", object{"session_id": id})
	}
}

func partialTokenSuffixLen(text, token string) int {
	if text == "" || len(token) <= 1 {
		return 0
	}
	maxLen := min(len(text), len(token)-1)
	for n := maxLen; n >= 1; n-- {
		if strings.HasSuffix(text, token[:n]) {
			return n
		}
	}
	return 0
}

func (s *turnStream) flushTrace(id string) {
	if len(s.tracePending) == 0 {
		return
	}
	pending, ok := s.tracePending[id]
	if !ok {
		return
	}
	delete(s.tracePending, id)
	if safe := s.redact(pending.tail); safe != "" {
		data := object{"kind": pending.kind, "delta": safe}
		if id != "" {
			data["id"] = id
		}
		s.send("work_trace", data)
	}
}

func (s *turnStream) flushAllTraces() {
	for id := range s.tracePending {
		s.flushTrace(id)
	}
}

func (s *turnStream) workTrace(id, kind, text string) string {
	if id != "" && s.tracePending != nil {
		delete(s.tracePending, id)
	}
	trimmed := strings.TrimSpace(s.redact(text))
	if trimmed == "" {
		return ""
	}
	data := object{"kind": kind, "text": trimmed}
	if id != "" {
		data["id"] = id
	}
	s.send("work_trace", data)
	return trimmed
}

func (s *turnStream) workTraceDelta(id, kind, delta string) {
	if delta == "" {
		return
	}
	if s.token == "" {
		data := object{"kind": kind, "delta": delta}
		if id != "" {
			data["id"] = id
		}
		s.send("work_trace", data)
		return
	}
	if s.tracePending == nil {
		s.tracePending = make(map[string]tracePendingChunk)
	}
	prev := s.tracePending[id]
	combined := s.redact(prev.tail + delta)
	hold := partialTokenSuffixLen(combined, s.token)
	emitText := combined[:len(combined)-hold]
	tail := combined[len(combined)-hold:]
	if tail != "" {
		s.tracePending[id] = tracePendingChunk{kind: kind, tail: tail}
	} else {
		delete(s.tracePending, id)
	}
	if emitText != "" {
		data := object{"kind": kind, "delta": emitText}
		if id != "" {
			data["id"] = id
		}
		s.send("work_trace", data)
	}
}

func (s *turnStream) removeWorkTrace(id string) {
	if id == "" {
		return
	}
	delete(s.tracePending, id)
	s.send("work_trace", object{"id": id, "action": "remove"})
}

func (s *turnStream) done(text string) {
	if !s.terminal {
		s.flushAllTraces()
		s.terminal = true
		s.send("done", object{"response": text})
	}
}

func (s *turnStream) fail(message string) {
	if !s.terminal {
		s.flushAllTraces()
		s.terminal = true
		data := object{"error": s.redact(message)}
		if s.quotaRejected {
			data["quota_exhausted"] = true
		}
		if s.quotaReset > 0 {
			data["quota_reset"] = time.Unix(int64(s.quotaReset), 0).UTC().Format(time.RFC3339)
		}
		s.send("error", data)
	}
}

func (s *turnStream) redact(text string) string {
	if s.token == "" {
		return text
	}
	return strings.ReplaceAll(text, s.token, "[redacted]")
}

func (s *turnStream) finish(driver string, result processResult, response string) {
	if result.exitErr == nil {
		s.done(response)
		return
	}
	message := diagnosticText(s.redact(result.stderr))
	if message == "" {
		message = fmt.Sprintf("%s: %v", driver, result.exitErr)
	}
	s.fail(message)
}

func normalizeUsage(raw object, thinkingKey, cacheKey string) object {
	data := object{}
	for target, source := range map[string]string{
		"input_tokens": "input_tokens", "output_tokens": "output_tokens",
		"cache_read_tokens": cacheKey, "thinking_tokens": thinkingKey,
		"cache_creation_tokens": "cache_creation_tokens",
	} {
		copyUsageTokens(data, target, raw[source])
	}
	copyUsageTokens(data, "cache_creation_tokens", raw["cache_creation_input_tokens"])
	copyUsageTokens(data, "cache_creation_tokens", raw["cache_write_input_tokens"])
	copyUsageTokens(data, "context_tokens", raw["context_tokens"])
	copyUsageTokens(data, "context_window", raw["context_window"])
	copyUsageCost(data, "cost_usd", raw["cost_usd"])
	return data
}

func copyUsageTokens(data object, key string, value any) {
	switch v := value.(type) {
	case float64:
		if v >= 0 && v < float64(math.MaxInt) && v == math.Trunc(v) {
			data[key] = int(v)
		}
	case string:
		if n, err := strconv.Atoi(v); err == nil && n >= 0 {
			data[key] = n
		}
	}
}

func copyUsageCost(data object, key string, value any) {
	if n, ok := value.(float64); ok && n >= 0 && !math.IsInf(n, 0) {
		data[key] = n
	}
}

// Only structured results with a real call ID can count as failures.
func toolOutcome(id, failed any) string {
	if asString(id) != "" {
		if value, ok := failed.(bool); ok {
			if value {
				return "failure"
			}
			return "success"
		}
	}
	return "unknown"
}
