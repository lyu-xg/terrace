package db

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"strings"
	"unicode/utf8"

	"github.com/lyu-xg/terrace/internal/model"
)

const (
	parameterLimit   = 16 << 10
	messageToolLimit = 2 << 20
	firstTools       = 50
	lastTools        = 200
)

// Account for escaping and the marker inside the JSON byte budget. Searching
// only the prefix keeps the cost bounded even for multi-megabyte inputs.
func toolPrefix(s string, limit int) string {
	if len(s) <= limit {
		if b, _ := json.Marshal(s); len(b) <= limit {
			return s
		}
	}
	lo, hi := 0, min(len(s), limit)
	var best string
	for lo <= hi {
		mid := (lo + hi) / 2
		n := mid
		for n > 0 && n < len(s) && !utf8.RuneStart(s[n]) {
			n--
		}
		candidate := fmt.Sprintf("%s…truncated %d bytes", s[:n], len(s)-n)
		if b, _ := json.Marshal(candidate); len(b) <= limit {
			best, lo = candidate, mid+1
		} else {
			hi = mid - 1
		}
	}
	return best
}

func limitParameters(c *model.ToolCall, limit int) error {
	raw, err := json.Marshal(c.Parameters)
	if err != nil || len(raw) <= limit {
		return err
	}
	text, ok := c.Parameters.(string)
	if !ok {
		text = string(raw)
	}
	if c.ParamsSHA256 == "" {
		c.ParamsSHA256 = fmt.Sprintf("%x", sha256.Sum256([]byte(text)))
	}
	c.Parameters = toolPrefix(text, limit)
	return nil
}

// Drivers send direct calls, JSON strings, or a ToolName/Arguments envelope.
// Clone only maps that change. The live turn can still hold the original.
func omitArtifact(name string, value any, id string) any {
	params := decodeObjectValue(value)
	if fields, ok := value.(map[string]string); ok {
		params = make(map[string]any, len(fields))
		for k, v := range fields {
			params[k] = v
		}
	}
	if len(params) == 0 {
		return value
	}
	tool := effectiveToolName(name, params)
	if !artifactPromotion(tool) {
		return value
	}
	if id == "" {
		id = trimmedString(params["library_item_id"])
	}
	for _, key := range []string{"Arguments", "arguments"} {
		if args := params[key]; args != nil {
			params = maps.Clone(params)
			params[key] = omitArtifact(tool, args, id)
		}
	}
	if content, ok := params["content"].(string); ok && len(content) > 1024 {
		metadata := map[string]any{"omitted": true, "bytes": len(content)}
		if id != "" {
			metadata["library_item_id"] = id
		}
		params = maps.Clone(params)
		params["content"] = metadata
	}
	return params
}

func artifactPromotion(name string) bool {
	const tool = "project_library_promote_artifact"
	return name == tool || strings.HasSuffix(name, "__"+tool) || strings.HasSuffix(name, "."+tool)
}

// Prefer Terrace's item_id even when the MCP envelope has its own generic id.
func artifactItemID(output string) string {
	result := decodeObjectValue(output)
	if isErrorObject(result) {
		return ""
	}
	objects := []map[string]any{result}
	content, _ := result["content"].([]any)
	for _, item := range content {
		block, _ := item.(map[string]any)
		if inner := decodeObjectValue(block["text"]); len(inner) > 0 {
			if isErrorObject(inner) {
				return ""
			}
			objects = append(objects, inner)
		}
	}
	for _, key := range []string{"item_id", "library_item_id", "id"} {
		for _, obj := range objects {
			if id := trimmedString(obj[key]); id != "" {
				return id
			}
		}
	}
	return ""
}

func prepareToolCalls(calls []model.ToolCall) ([]model.ToolCall, []byte, error) {
	stored := make([]model.ToolCall, len(calls))
	copy(stored, calls)
	for i := range stored {
		c := &stored[i]
		normalizeToolCall(c)
		name := effectiveToolName(c.Name, decodeObjectValue(c.Parameters))
		if artifactPromotion(name) {
			id := artifactItemID(c.Output)
			c.Parameters = omitArtifact(name, c.Parameters, id)
			c.Input = omitArtifact(name, c.Input, id)
		}
		if err := limitParameters(c, parameterLimit); err != nil {
			return nil, nil, err
		}
	}
	return capToolMessage(stored)
}

func capToolMessage(stored []model.ToolCall) ([]model.ToolCall, []byte, error) {
	raw, err := json.Marshal(stored)
	if err != nil || len(raw) <= messageToolLimit {
		return stored, raw, err
	}
	if len(stored) > firstTools+lastTools {
		middle := stored[firstTools : len(stored)-lastTools]
		summary := collapseTools(middle)
		stored[firstTools] = summary
		stored = append(stored[:firstTools+1], stored[len(stored)-lastTools:]...)
		raw, err = json.Marshal(stored)
		if err != nil || len(raw) <= messageToolLimit {
			return stored, raw, err
		}
	}
	// Even the two ends can exceed the hard limit. Shorten oversized details
	// only in this case, keeping all retained IDs and the original count.
	budget := messageToolLimit / len(stored) / 4
	for i := range stored {
		c := &stored[i]
		if err := limitParameters(c, budget); err != nil {
			return nil, nil, err
		}
		c.Input = nil
		c.Output = toolPrefix(c.Output, budget)
		c.Preview = toolPrefix(c.Preview, budget)
	}
	raw, err = json.Marshal(stored)
	if len(raw) > messageToolLimit {
		// Pathological metadata (e.g. an enormous error or tool name).
		summary := collapseTools(stored)
		stored = []model.ToolCall{summary}
		raw, err = json.Marshal(stored)
		if len(raw) > messageToolLimit {
			stored[0].ByName = nil
			raw, err = json.Marshal(stored)
		}
	}
	return stored, raw, err
}

func collapseTools(calls []model.ToolCall) model.ToolCall {
	raw, _ := json.Marshal(calls)
	summary := model.ToolCall{Name: "_collapsed", Status: "done", Collapsed: model.ToolCallCount(calls), ByName: map[string]int{}, Bytes: len(raw)}
	for _, c := range calls {
		if c.Name == "_collapsed" && c.Collapsed > 0 {
			for name, n := range c.ByName {
				summary.ByName[name] += n
			}
		} else {
			summary.ByName[c.Name]++
		}
	}
	return summary
}
