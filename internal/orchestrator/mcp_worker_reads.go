package orchestrator

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"unicode/utf8"

	"github.com/lyu-xg/terrace/internal/model"
)

const (
	workerReadPageBudget     = 24_000
	workerRecentToolMessages = 5
	workerDefaultChars       = 12_000
	workerMaxChars           = 16_000
)

// Positions must not silently round down or reset to the first page.
func readPosition(args map[string]any, key string) (int64, error) {
	raw, ok := args[key]
	if !ok {
		return 0, nil
	}
	switch n := raw.(type) {
	case int:
		if n >= 0 {
			return int64(n), nil
		}
	case int64:
		if n >= 0 {
			return n, nil
		}
	case float64:
		if n >= 0 && n < math.MaxInt64 && n == math.Trunc(n) {
			return int64(n), nil
		}
	case json.Number:
		if v, err := n.Int64(); err == nil && v >= 0 {
			return v, nil
		}
	}
	return 0, fmt.Errorf("%s must be a nonnegative integer", key)
}

func (o *Orchestrator) workerMessagesAfter(threadID string, after int64, limit int) ([]model.Message, bool, error) {
	// Take the persisted page and overlay under the same lock as turn completion.
	o.mu.Lock()
	defer o.mu.Unlock()
	messages, more, err := o.store.ListMessagesAfter(threadID, after, limit, true)
	if err != nil {
		return nil, false, err
	}
	state := o.threads[threadID]
	if state == nil || state.active == nil || state.active.live == nil {
		return messages, more, nil
	}
	live := state.active.live
	for i, m := range messages {
		if m.ID == live.ID {
			messages[i] = cloneMessage(*live)
			messages[i].Sequence = m.Sequence
			return messages, more, nil
		}
	}
	// An unpersisted stream belongs at the tail, never ahead of unseen rows.
	if live.Sequence > after || live.Sequence == 0 && live.Status == "streaming" {
		if more || len(messages) == limit {
			return messages, true, nil
		}
		messages = append(messages, cloneMessage(*live))
	}
	return messages, more, nil
}

func (o *Orchestrator) readWorkerMessage(threadID, messageID string, args map[string]any, maxTools int, result map[string]any) (map[string]any, error) {
	offset, err := readPosition(args, "offset")
	if err != nil {
		return nil, err
	}
	message := o.LiveMessage(threadID)
	if message == nil || message.ID != messageID {
		message, err = o.store.GetThreadMessage(threadID, messageID)
		if err != nil {
			return nil, err
		}
	}
	if message == nil {
		return nil, fmt.Errorf("Message '%s' not found in this worker thread", messageID)
	}
	defaultChars := workerDefaultChars
	if full, _ := args["full_content"].(bool); full {
		defaultChars = workerMaxChars
	}
	size := min(max(1, toolInt(args, "max_chars", defaultChars)), workerMaxChars)
	// Avoid allocating a rune array for an entire multi-megabyte transcript.
	total := utf8.RuneCountInString(message.Content)
	start := int(min(offset, int64(total)))
	end := min(start+size, total)
	byteStart := len(truncate(message.Content, start))
	preview := workerMessagePreview(*message, true, maxTools)
	preview["content"] = truncate(message.Content[byteStart:], size)
	result["messages"] = []map[string]any{preview}
	result["offset"], result["next_offset"] = start, end
	result["has_more"], result["total_chars"] = end < total, total
	return result, nil
}

// Spend the budget from the newest end for a recent window and the oldest
// end for a forward page. In both modes return messages in reading order.
func workerMessageWindow(messages []model.Message, forward, includeTools bool, maxTools int) ([]map[string]any, error) {
	page := make([]map[string]any, 0, len(messages))
	remaining := workerReadPageBudget - 2 // JSON array brackets
	for n := range messages {
		i := n
		if !forward {
			i = len(messages) - 1 - n
		}
		if n > 0 {
			remaining-- // comma
		}
		m := messages[i]
		preview := workerMessagePreview(m, includeTools || i >= len(messages)-workerRecentToolMessages, maxTools)
		size, err := workerPreviewSize(preview, remaining)
		if err != nil {
			return nil, err
		}
		if size > remaining {
			// Leave the row unconsumed so it gets a full budget on the next page.
			if len(page) > 0 {
				break
			}
			size, err = fitOversizedWorkerPreview(m, preview, remaining)
			if err != nil {
				return nil, err
			}
			if size > remaining {
				return nil, errors.New("worker message metadata exceeds page budget")
			}
		}
		remaining -= size
		page = append(page, preview)
	}
	if !forward {
		slices.Reverse(page)
	}
	return page, nil
}

func workerPreviewSize(preview map[string]any, budget int) (int, error) {
	// Skip the JSON allocation for a body that cannot possibly fit.
	if body, _ := preview["content"].(string); len(body) > budget {
		return budget + 1, nil
	}
	encoded, err := json.Marshal(preview)
	return len(encoded), err
}

// Only the first row of a page may be reduced. Prefer a complete body
// without tools, then an explicit stub with as much context as fits.
func fitOversizedWorkerPreview(m model.Message, preview map[string]any, budget int) (int, error) {
	if calls, ok := preview["tool_calls"]; ok && len(m.Content) <= budget {
		omitted := preview["tool_calls_omitted"]
		delete(preview, "tool_calls")
		preview["tool_calls_omitted"] = preview["tool_calls_total"]
		size, err := workerPreviewSize(preview, budget)
		if err != nil || size <= budget {
			return size, err
		}
		preview["tool_calls"], preview["tool_calls_omitted"] = calls, omitted
	}
	delete(preview, "content")
	delete(preview, "reply_to")
	delete(preview, "truncated_head")
	preview["body_omitted"] = true
	preview["body_chars"] = utf8.RuneCountInString(m.Content)
	preview["read_hint"] = fmt.Sprintf("read_worker_thread(thread_id=%s, message_id=%s, offset=0, max_chars=%d)", m.ThreadID, m.ID, workerDefaultChars)
	size, err := workerPreviewSize(preview, budget)
	if err != nil || size <= budget {
		return size, err
	}
	delete(preview, "tool_calls")
	preview["tool_calls_omitted"] = preview["tool_calls_total"]
	return workerPreviewSize(preview, budget)
}

func workerMessagePreview(message model.Message, includeToolCalls bool, maxTools int) map[string]any {
	total := max(len(message.ToolCalls), message.ToolCallsCount)
	preview := map[string]any{
		"id": message.ID, "sequence": message.Sequence, "role": message.Role, "author": message.AuthorLabel,
		"status": message.Status, "created_at": message.CreatedAt, "content": message.Content, "truncated_head": false,
		"tool_calls_total": total, "tool_calls_omitted": total,
	}
	if message.ReplyTo != nil {
		preview["reply_to"] = message.ReplyTo.Clone()
	}
	if !includeToolCalls {
		return preview
	}
	calls := message.ToolCalls[max(0, len(message.ToolCalls)-maxTools):]
	tools := make([]map[string]any, 0, len(calls))
	for _, call := range calls {
		text := call.Output
		if call.Status == "error" && call.Error != nil {
			text = fmt.Sprint(call.Error)
		}
		if text == "" && call.Parameters != nil {
			encoded, _ := json.Marshal(call.Parameters)
			text = string(encoded)
		}
		tools = append(tools, map[string]any{
			"name": call.Name, "status": call.Status, "preview": singleLinePreview(text, 120),
		})
	}
	preview["tool_calls"] = tools
	preview["tool_calls_omitted"] = total - len(tools)
	return preview
}
