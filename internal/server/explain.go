package server

import (
	"net/http"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/lyu-xg/terrace/internal/model"
	"github.com/lyu-xg/terrace/internal/orchestrator"
)

const (
	explainHistoryBytes = 12 << 10
	explainTargetBytes  = 16 << 10
	explainExcerptBytes = 4 << 10
)

func (s *Server) explainWorker(w http.ResponseWriter, r *http.Request) (any, error) {
	source, err := s.thread(r)
	if err != nil {
		return nil, err
	}
	if source.Role != "coordinator" || source.Status == "resolved" {
		return nil, badRequest("Choose an active Coordinator conversation")
	}
	var body struct {
		MessageID string `json:"message_id"`
		Excerpt   string `json:"excerpt"`
		Question  string `json:"question"`
	}
	if err := decodeBody(w, r, &body, jsonLimit, false); err != nil {
		return nil, err
	}
	body.MessageID = strings.TrimSpace(body.MessageID)
	excerpt := utf8Prefix(normalizeReplyExcerpt(body.Excerpt, 0), explainExcerptBytes)
	if body.MessageID == "" || excerpt == "" {
		return nil, badRequest("message_id and excerpt are required")
	}
	messages, err := s.store.ExplainMessages(source.ID, body.MessageID, 10)
	if err != nil {
		return nil, err
	}
	if len(messages) == 0 {
		return nil, badRequest("Select a completed Coordinator message in this thread")
	}
	project, err := s.store.GetProject(source.ProjectID)
	if _, err := require(project, err, "Project not found"); err != nil {
		return nil, err
	}
	if err := s.validateDriver(project.WorkerDriver); err != nil {
		return nil, err
	}

	question := utf8Prefix(normalizeReplyExcerpt(body.Question, 0), explainExcerptBytes)
	if question == "" {
		question = "Explain this excerpt"
	}
	brief := question + "\n\n> " + strings.ReplaceAll(excerpt, "\n", "\n> ")
	title := "Explain: " + truncateRunes(normalizeSingleLineLabel(excerpt), 60)
	context := "Earlier messages:\n" + explainHistory(messages[1:]) +
		"\nSelected message:\n" + explainTarget(messages[0].Content, excerpt)
	thread, err := s.orch.SpawnWorker(r.Context(), source.ProjectID, title, brief, "shared", "", nil, source.ID, true,
		orchestrator.WorkerPlacement{ExplainContext: context})
	return response{"thread": thread}, err
}

func utf8Prefix(text string, limit int) string {
	if limit <= 0 {
		return ""
	}
	if len(text) <= limit {
		return text
	}
	for limit > 0 && !utf8.RuneStart(text[limit]) {
		limit--
	}
	return text[:limit]
}

// Spend the budget newest first, including the labels and separators. Reserve
// room for earlier messages even when the most recent answer was very long.
func explainHistory(messages []model.Message) string {
	remaining := explainHistoryBytes
	lines := make([]string, 0, len(messages))
	for i, m := range messages {
		label := m.Role + ": "
		budget := remaining/(len(messages)-i) - len(label) - 1
		line := label + utf8Prefix(m.Content, budget) + "\n"
		remaining -= len(line)
		lines = append(lines, line)
	}
	slices.Reverse(lines)
	return strings.Join(lines, "")
}

func explainTarget(text, excerpt string) string {
	if len(text) <= explainTargetBytes {
		return text
	}
	at := strings.Index(text, excerpt)
	if at < 0 {
		// Browser selections can omit Markdown delimiters.
		for _, word := range strings.Fields(excerpt) {
			if len(word) >= 6 {
				if at = strings.Index(text, word); at >= 0 {
					break
				}
			}
		}
	}
	start := max(0, min(at-(explainTargetBytes-len(excerpt))/2, len(text)-explainTargetBytes))
	for start < len(text) && !utf8.RuneStart(text[start]) {
		start++
	}
	return utf8Prefix(text[start:], explainTargetBytes)
}
