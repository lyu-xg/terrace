package db

import (
	"bytes"
	"encoding/json"
	"reflect"
	"regexp"
	"strings"

	"github.com/lyu-xg/terrace/internal/model"
)

var (
	threadIDJSONPattern        = regexp.MustCompile(`"thread_id"\s*:\s*"(thr_[a-zA-Z0-9_-]+)"`)
	escapedThreadIDJSONPattern = regexp.MustCompile(`\\"thread_id\\"\s*:\s*\\"(thr_[a-zA-Z0-9_-]+)\\"`)
)

func decodeToolCalls(raw string) ([]model.ToolCall, error) {
	var calls []model.ToolCall
	if err := decodeJSON(raw, &calls, []model.ToolCall{}); err != nil {
		return nil, err
	}
	for i := range calls {
		normalizeToolCall(&calls[i])
	}
	return calls, nil
}

func encodeToolCalls(calls []model.ToolCall) ([]byte, error) {
	stored := make([]model.ToolCall, len(calls))
	copy(stored, calls)
	for i := range stored {
		normalizeToolCall(&stored[i])
	}
	return json.Marshal(stored)
}

func isDuplicateToolInput(params, input any) bool {
	if input == nil {
		return true
	}
	if reflect.DeepEqual(input, params) {
		return true
	}
	if m, ok := input.(map[string]any); ok && len(m) == 1 {
		if v, exists := m["value"]; exists && reflect.DeepEqual(v, params) {
			return true
		}
	}
	return false
}

// normalizeToolCall folds legacy input-only tool calls into Parameters and
// drops redundant Input copies so tool_calls_json is not written twice.
func normalizeToolCall(call *model.ToolCall) {
	if call.Parameters == nil {
		if call.Input != nil {
			call.Parameters = call.Input
			call.Input = nil
		} else {
			call.Parameters = map[string]any{}
		}
		return
	}
	if isDuplicateToolInput(call.Parameters, call.Input) {
		call.Input = nil
	}
}

func extractDispatchedThreads(calls []model.ToolCall) []model.DispatchedThreadRef {
	if len(calls) == 0 {
		return nil
	}
	var refs []model.DispatchedThreadRef
	seen := make(map[string]int)
	for _, call := range calls {
		ref, ok := extractDispatchedThreadRef(call)
		if !ok {
			continue
		}
		appendDispatchedRef(&refs, seen, ref)
	}
	return refs
}

type rawToolCall struct {
	Name       string          `json:"name"`
	Parameters json.RawMessage `json:"parameters"`
	Input      json.RawMessage `json:"input"`
	Output     string          `json:"output"`
	Error      any             `json:"error"`
	Status     string          `json:"status"`
}

func extractDispatchedThreadsFromJSON(raw string) []model.DispatchedThreadRef {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	var calls []rawToolCall
	if err := json.Unmarshal([]byte(raw), &calls); err != nil || len(calls) == 0 {
		return nil
	}
	var refs []model.DispatchedThreadRef
	seen := make(map[string]int)
	for _, item := range calls {
		if !rawToolCallMayBeDispatch(item) {
			continue
		}
		call := model.ToolCall{
			Name:   item.Name,
			Output: item.Output,
			Error:  item.Error,
			Status: item.Status,
		}
		if len(item.Parameters) > 0 {
			_ = json.Unmarshal(item.Parameters, &call.Parameters)
		}
		if len(item.Input) > 0 {
			_ = json.Unmarshal(item.Input, &call.Input)
		}
		ref, ok := extractDispatchedThreadRef(call)
		if !ok {
			continue
		}
		appendDispatchedRef(&refs, seen, ref)
	}
	return refs
}

func appendDispatchedRef(refs *[]model.DispatchedThreadRef, seen map[string]int, ref model.DispatchedThreadRef) {
	if idx, exists := seen[ref.ID]; exists {
		if (*refs)[idx].Title == "" && ref.Title != "" {
			(*refs)[idx].Title = ref.Title
		}
		return
	}
	seen[ref.ID] = len(*refs)
	*refs = append(*refs, ref)
}

func rawToolCallMayBeDispatch(item rawToolCall) bool {
	if isDispatchToolName(item.Name) {
		return true
	}
	return rawContainsDispatchKeyword(item.Parameters) || rawContainsDispatchKeyword(item.Input)
}

func rawContainsDispatchKeyword(raw json.RawMessage) bool {
	if len(raw) == 0 {
		return false
	}
	lower := bytes.ToLower(raw)
	return bytes.Contains(lower, []byte("spawn_worker")) || bytes.Contains(lower, []byte("message_worker"))
}

func extractDispatchedThreadRef(call model.ToolCall) (model.DispatchedThreadRef, bool) {
	if strings.EqualFold(strings.TrimSpace(call.Status), "error") || hasToolError(call.Error) {
		return model.DispatchedThreadRef{}, false
	}
	params := toolParamsMap(call)
	if !isDispatchToolName(effectiveToolName(call.Name, params)) {
		return model.DispatchedThreadRef{}, false
	}
	outID, outTitle, failed := extractOutputThreadRef(call.Output)
	if failed {
		return model.DispatchedThreadRef{}, false
	}
	argID, argTitle := extractParamThreadRef(params)
	if argID == "" || argTitle == "" {
		if input := decodeObjectValue(call.Input); len(input) > 0 {
			inID, inTitle := extractParamThreadRef(input)
			if argID == "" {
				argID = inID
			}
			if argTitle == "" {
				argTitle = inTitle
			}
		}
	}
	id := outID
	if id == "" {
		id = argID
	}
	if id == "" {
		return model.DispatchedThreadRef{}, false
	}
	title := outTitle
	if title == "" {
		title = argTitle
	}
	return model.DispatchedThreadRef{ID: id, Title: title}, true
}

func isDispatchToolName(name string) bool {
	lower := strings.ToLower(strings.TrimSpace(name))
	return strings.Contains(lower, "spawn_worker") || strings.Contains(lower, "message_worker")
}

func effectiveToolName(name string, params map[string]any) string {
	for _, key := range []string{"ToolName", "tool_name"} {
		if value := trimmedString(params[key]); value != "" {
			return strings.ToLower(value)
		}
	}
	return strings.ToLower(strings.TrimSpace(name))
}

func toolParamsMap(call model.ToolCall) map[string]any {
	if params := decodeObjectValue(call.Parameters); len(params) > 0 {
		return params
	}
	if input := decodeObjectValue(call.Input); len(input) > 0 {
		return input
	}
	return nil
}

func extractParamThreadRef(params map[string]any) (id, title string) {
	if len(params) == 0 {
		return "", ""
	}
	id = trimmedString(params["thread_id"])
	title = trimmedString(params["title"])
	for _, key := range []string{"Arguments", "arguments"} {
		if nested := decodeObjectValue(params[key]); len(nested) > 0 {
			if id == "" {
				id = trimmedString(nested["thread_id"])
			}
			if title == "" {
				title = trimmedString(nested["title"])
			}
		}
	}
	return id, title
}

func extractOutputThreadRef(output string) (id, title string, failed bool) {
	trimmed := strings.TrimSpace(output)
	if trimmed == "" {
		return "", "", false
	}
	if obj := decodeObjectValue(trimmed); len(obj) > 0 {
		if isErrorObject(obj) {
			return "", "", true
		}
		if id, title = objectThreadRef(obj); id != "" {
			return id, title, false
		}
		// Codex MCP tool calls wrap the JSON payload inside content[].text.
		if content, ok := obj["content"].([]any); ok {
			for _, item := range content {
				block, ok := item.(map[string]any)
				if !ok {
					continue
				}
				if text, ok := block["text"].(string); ok {
					if inner := decodeObjectValue(text); len(inner) > 0 {
						if isErrorObject(inner) {
							return "", "", true
						}
						if id, title = objectThreadRef(inner); id != "" {
							return id, title, false
						}
					}
				}
			}
		}
	}
	if m := threadIDJSONPattern.FindStringSubmatch(trimmed); len(m) == 2 {
		return m[1], "", false
	}
	if m := escapedThreadIDJSONPattern.FindStringSubmatch(trimmed); len(m) == 2 {
		return m[1], "", false
	}
	return "", "", false
}

func isErrorObject(obj map[string]any) bool {
	if ok, present := obj["ok"].(bool); present && !ok {
		return true
	}
	if isErr, present := obj["isError"].(bool); present && isErr {
		return true
	}
	return false
}

func hasToolError(value any) bool {
	switch typed := value.(type) {
	case nil:
		return false
	case bool:
		return typed
	case string:
		return strings.TrimSpace(typed) != ""
	default:
		return true
	}
}

func objectThreadRef(obj map[string]any) (id, title string) {
	id = trimmedString(obj["thread_id"])
	if id == "" {
		return "", ""
	}
	return id, trimmedString(obj["title"])
}

func decodeObjectValue(value any) map[string]any {
	switch typed := value.(type) {
	case map[string]any:
		return typed
	case string:
		trimmed := strings.TrimSpace(typed)
		if !strings.HasPrefix(trimmed, "{") {
			return nil
		}
		var obj map[string]any
		if json.Unmarshal([]byte(trimmed), &obj) == nil {
			return obj
		}
	}
	return nil
}

func trimmedString(value any) string {
	s, ok := value.(string)
	if !ok {
		return ""
	}
	return strings.TrimSpace(s)
}
