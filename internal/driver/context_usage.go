package driver

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
)

const contextLogTailLimit = 16 << 20 // 16 MiB bound when scanning session logs backward

func validSessionFileComponent(id string) bool {
	return id != "" && id != "." && id != ".." &&
		!strings.ContainsAny(id, "/\\") && filepath.Base(id) == id
}

// scanJSONLinesBackward scans non-empty lines from EOF toward the start of
// path (bounded to the trailing maxBytes) in O(N) time and memory, stopping
// as soon as match returns true.
func scanJSONLinesBackward(path string, maxBytes int64, match func(line []byte) bool) {
	file, err := os.Open(path)
	if err != nil {
		return
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
		return
	}
	const chunkSize = 64 * 1024
	offset := info.Size()
	minOffset := int64(0)
	if maxBytes > 0 && offset > maxBytes {
		minOffset = offset - maxBytes
	}
	buf := make([]byte, chunkSize)
	// carryParts stores pieces of a line crossing chunk boundaries in reverse
	// order (rightmost piece first) so joining happens at most once per line.
	var carryParts [][]byte
	var carryLen int
	assembleCarry := func(prefix []byte) []byte {
		if len(carryParts) == 0 {
			return prefix
		}
		out := make([]byte, len(prefix)+carryLen)
		pos := copy(out, prefix)
		for i := len(carryParts) - 1; i >= 0; i-- {
			pos += copy(out[pos:], carryParts[i])
		}
		carryParts = carryParts[:0]
		carryLen = 0
		return out
	}

	for offset > minOffset {
		readSize := min(int64(chunkSize), offset-minOffset)
		offset -= readSize
		n, readErr := file.ReadAt(buf[:readSize], offset)
		if n <= 0 {
			return
		}
		if readErr != nil && !errors.Is(readErr, io.EOF) {
			return
		}
		chunk := buf[:n]
		lastNL := bytes.LastIndexByte(chunk, '\n')
		if lastNL < 0 {
			piece := make([]byte, len(chunk))
			copy(piece, chunk)
			carryParts = append(carryParts, piece)
			carryLen += len(piece)
			continue
		}
		// Rightmost fragment in this chunk completes the pending carry line.
		if line := bytes.TrimSpace(assembleCarry(chunk[lastNL+1:])); len(line) > 0 && match(line) {
			return
		}
		// Scan all remaining complete lines strictly inside chunk[:lastNL].
		end := lastNL
		for {
			nl := bytes.LastIndexByte(chunk[:end], '\n')
			if nl < 0 {
				break
			}
			if line := bytes.TrimSpace(chunk[nl+1 : end]); len(line) > 0 && match(line) {
				return
			}
			end = nl
		}
		if end > 0 {
			piece := make([]byte, end)
			copy(piece, chunk[:end])
			carryParts = append(carryParts, piece)
			carryLen += end
		}
	}
	if offset == 0 && carryLen > 0 {
		if line := bytes.TrimSpace(assembleCarry(nil)); len(line) > 0 {
			match(line)
		}
	}
}

type agyTranscriptStep struct {
	Type                string `json:"type"`
	Status              string `json:"status"`
	InputTokens         int    `json:"input_tokens"`
	CacheReadTokens     int    `json:"cache_read_tokens"`
	CacheCreationTokens int    `json:"cache_creation_tokens"`
	CacheWriteTokens    int    `json:"cache_write_tokens"`
}

// readAgyTranscriptContextTokens reads the single-call prompt token count from
// the latest PLANNER_RESPONSE entry in agy's local conversation transcript.
// agy's stream-json result.usage reports cumulative session totals across all
// steps, whereas each PLANNER_RESPONSE entry records one model call's prompt size.
func readAgyTranscriptContextTokens(conversationID string) int {
	if !validSessionFileComponent(conversationID) {
		return 0
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return 0
	}
	path := filepath.Join(home, ".gemini", "antigravity-cli", "brain", conversationID, ".system_generated", "logs", "transcript.jsonl")
	var ctxTokens int
	scanJSONLinesBackward(path, contextLogTailLimit, func(line []byte) bool {
		if !bytes.Contains(line, []byte(`"PLANNER_RESPONSE"`)) {
			return false
		}
		var step agyTranscriptStep
		if err := json.Unmarshal(line, &step); err != nil || step.Type != "PLANNER_RESPONSE" {
			return false
		}
		cacheCreate := max(step.CacheCreationTokens, step.CacheWriteTokens)
		total := step.InputTokens + step.CacheReadTokens + cacheCreate
		if total <= 0 {
			return false
		}
		ctxTokens = total
		return true
	})
	return ctxTokens
}

type codexRolloutTokenLine struct {
	Type    string `json:"type"`
	Payload struct {
		Type string               `json:"type"`
		Info *codexTokenCountInfo `json:"info"`
	} `json:"payload"`
	Info *codexTokenCountInfo `json:"info"`
}

type codexTokenCountInfo struct {
	LastTokenUsage     *codexTokenUsage `json:"last_token_usage"`
	ModelContextWindow int              `json:"model_context_window"`
}

type codexTokenUsage struct {
	InputTokens           int `json:"input_tokens"`
	CachedInputTokens     int `json:"cached_input_tokens"`
	CacheWriteInputTokens int `json:"cache_write_input_tokens"`
}

func codexSessionRoots() []string {
	if explicit := strings.TrimSpace(os.Getenv("TERRACE_CODEX_SESSIONS")); explicit != "" {
		return []string{explicit}
	}
	codexHome := strings.TrimSpace(os.Getenv("CODEX_HOME"))
	if codexHome == "" {
		home, err := os.UserHomeDir()
		if err != nil || home == "" {
			return nil
		}
		codexHome = filepath.Join(home, ".codex")
	}
	return []string{
		filepath.Join(codexHome, "sessions"),
		filepath.Join(codexHome, "archived_sessions"),
	}
}

// readCodexRolloutContextUsage reads the latest single-request prompt occupancy
// (last_token_usage) and model_context_window from Codex's local rollout log.
// codex exec --json turn.completed usage reports cumulative session totals.
func readCodexRolloutContextUsage(sessionID string) (contextTokens, contextWindow int) {
	if !validSessionFileComponent(sessionID) {
		return 0, 0
	}
	suffix := "-" + sessionID + ".jsonl"
	var rolloutPath string
	for _, root := range codexSessionRoots() {
		if found := findCodexRolloutFile(root, suffix, 4); found != "" {
			rolloutPath = found
			break
		}
	}
	if rolloutPath == "" {
		return 0, 0
	}
	scanJSONLinesBackward(rolloutPath, contextLogTailLimit, func(line []byte) bool {
		if !bytes.Contains(line, []byte(`"token_count"`)) {
			return false
		}
		var entry codexRolloutTokenLine
		if err := json.Unmarshal(line, &entry); err != nil {
			return false
		}
		var info *codexTokenCountInfo
		switch {
		case entry.Payload.Type == "token_count" && entry.Payload.Info != nil:
			info = entry.Payload.Info
		case entry.Type == "token_count" && entry.Info != nil:
			info = entry.Info
		default:
			return false
		}
		if info.LastTokenUsage == nil {
			return false
		}
		// OpenAI/Codex input_tokens includes cached_input_tokens.
		ctx := max(info.LastTokenUsage.InputTokens, info.LastTokenUsage.CachedInputTokens)
		if ctx <= 0 {
			return false
		}
		contextTokens = ctx
		if info.ModelContextWindow > 0 {
			contextWindow = info.ModelContextWindow
		}
		return true
	})
	return contextTokens, contextWindow
}

// findCodexRolloutFile searches Codex's YYYY/MM/DD rollout tree newest-first.
func findCodexRolloutFile(dir, suffix string, maxDepth int) string {
	if maxDepth < 0 {
		return ""
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return ""
	}
	// os.ReadDir sorts ascending; iterate in reverse so newest YYYY/MM/DD and timestamps match first.
	for i := len(entries) - 1; i >= 0; i-- {
		entry := entries[i]
		name := entry.Name()
		if !entry.IsDir() {
			if strings.HasSuffix(name, suffix) {
				return filepath.Join(dir, name)
			}
			continue
		}
		if maxDepth > 0 {
			if found := findCodexRolloutFile(filepath.Join(dir, name), suffix, maxDepth-1); found != "" {
				return found
			}
		}
	}
	return ""
}
