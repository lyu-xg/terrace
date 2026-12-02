package driver

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/sys/unix"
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
	file, err := os.OpenFile(path, os.O_RDONLY|unix.O_NONBLOCK, 0)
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
	TotalTokenUsage    object           `json:"total_token_usage"`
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
// and context window when app-server omits them.
func readCodexRolloutContextUsage(path string) (contextTokens, contextWindow int) {
	readCodexRolloutUsage(path, func(info *codexTokenCountInfo) bool {
		if info.LastTokenUsage == nil {
			return false
		}
		// OpenAI/Codex input_tokens includes cached_input_tokens.
		contextTokens = max(info.LastTokenUsage.InputTokens, info.LastTokenUsage.CachedInputTokens)
		contextWindow = info.ModelContextWindow
		return contextTokens > 0
	})
	return contextTokens, contextWindow
}

func codexRolloutPath(sessionID string) string {
	if !validSessionFileComponent(sessionID) {
		return ""
	}
	suffix := "-" + sessionID + ".jsonl"
	for _, root := range codexSessionRoots() {
		remaining := 10_000
		if found := findCodexRolloutFile(root, suffix, 4, &remaining); found != "" {
			return found
		}
	}
	return ""
}

func readCodexRolloutUsage(rolloutPath string, match func(*codexTokenCountInfo) bool) {
	if rolloutPath == "" {
		return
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
		return match(info)
	})
}

// findCodexRolloutFile searches Codex's YYYY/MM/DD rollout tree newest-first
// within a shared budget for directory entries, including nonmatching files.
func findCodexRolloutFile(dir, suffix string, maxDepth int, remaining *int) string {
	if *remaining <= 0 {
		return ""
	}
	folder, err := os.OpenFile(dir, os.O_RDONLY|unix.O_DIRECTORY, 0)
	if err != nil {
		return ""
	}
	entries, _ := folder.ReadDir(*remaining)
	folder.Close()
	*remaining -= len(entries)
	slices.SortFunc(entries, func(a, b os.DirEntry) int {
		return strings.Compare(b.Name(), a.Name())
	})
	for _, entry := range entries {
		path := filepath.Join(dir, entry.Name())
		if entry.Type().IsRegular() && strings.HasSuffix(entry.Name(), suffix) {
			return path
		}
		if maxDepth > 0 && entry.IsDir() {
			if found := findCodexRolloutFile(path, suffix, maxDepth-1, remaining); found != "" {
				return found
			}
		}
	}
	return ""
}
