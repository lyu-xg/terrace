package db

import (
	"database/sql"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/lyu-xg/terrace/internal/model"
)

// Index maintenance runs in the same transaction as message writes, including
// foreign-key cascades from a deleted thread or project.
func migrateMessageSearch(tx *sql.Tx) error {
	_, err := tx.Exec(`
		CREATE VIRTUAL TABLE IF NOT EXISTS messages_fts USING fts5(
			message_id UNINDEXED, project_id UNINDEXED, thread_id UNINDEXED, role UNINDEXED,
			author_label, content
		);
		INSERT INTO messages_fts(rowid, message_id, project_id, thread_id, role, author_label, content)
		SELECT m.rowid, m.id, t.project_id, m.thread_id, m.role, m.author_label, m.content
		FROM messages AS m JOIN threads AS t ON t.id = m.thread_id
		WHERE m.status <> 'streaming' AND trim(m.content, char(9,10,11,12,13,32)) <> '';

		CREATE TRIGGER messages_fts_insert AFTER INSERT ON messages
		WHEN new.status <> 'streaming' AND trim(new.content, char(9,10,11,12,13,32)) <> ''
		BEGIN
			INSERT INTO messages_fts(rowid, message_id, project_id, thread_id, role, author_label, content)
			SELECT new.rowid, new.id, t.project_id, new.thread_id, new.role, new.author_label, new.content
			FROM threads AS t WHERE t.id = new.thread_id;
		END;

		CREATE TRIGGER messages_fts_update AFTER UPDATE OF content, status, author_label ON messages
		WHEN (old.status <> 'streaming' OR new.status <> 'streaming')
			AND (old.content IS NOT new.content OR old.status IS NOT new.status OR old.author_label IS NOT new.author_label)
		BEGIN
			DELETE FROM messages_fts WHERE rowid = old.rowid;
			INSERT INTO messages_fts(rowid, message_id, project_id, thread_id, role, author_label, content)
			SELECT new.rowid, new.id, t.project_id, new.thread_id, new.role, new.author_label, new.content
			FROM threads AS t WHERE t.id = new.thread_id
				AND new.status <> 'streaming' AND trim(new.content, char(9,10,11,12,13,32)) <> '';
		END;

		CREATE TRIGGER messages_fts_delete AFTER DELETE ON messages
		BEGIN
			DELETE FROM messages_fts WHERE rowid = old.rowid;
		END;
	`)
	return err
}

func (d *Database) SearchMessages(projectID, query string, includeResolved bool, limit int) ([]model.MessageSearchResult, error) {
	match := ftsQuery(query)
	if match == "" || limit < 1 {
		return []model.MessageSearchResult{}, nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return collect(d.conn, func(s scanner) (model.MessageSearchResult, error) {
		var result model.MessageSearchResult
		err := s.Scan(&result.MessageID, &result.ThreadID, &result.ThreadTitle, &result.ThreadStatus,
			&result.Role, &result.AuthorLabel, &result.CreatedAt, &result.Snippet)
		return result, err
	}, `SELECT m.id, t.id, t.title, t.status, m.role, m.author_label, m.created_at,
		substr(snippet(messages_fts, -1, '', '', '…', 24), 1, 400)
		FROM messages_fts
		JOIN messages AS m ON m.rowid = messages_fts.rowid AND m.id = messages_fts.message_id
		JOIN threads AS t ON t.id = m.thread_id
		WHERE t.project_id = ? AND messages_fts.project_id = t.project_id
			AND messages_fts MATCH ? AND (? OR t.status <> 'resolved')
		ORDER BY bm25(messages_fts), m.created_at DESC, m.rowid DESC LIMIT ?`,
		projectID, match, includeResolved, limit)
}

func hasNonASCII(s string) bool {
	for _, r := range s {
		if r > unicode.MaxASCII {
			return true
		}
	}
	return false
}

func buildTextSnippet(content, needle string, maxRunes int) string {
	clean := strings.Join(strings.Fields(content), " ")
	runes := []rune(clean)
	if len(runes) <= maxRunes {
		return clean
	}
	lowerClean := strings.ToLower(clean)
	lowerNeedle := strings.ToLower(needle)
	byteIdx := strings.Index(lowerClean, lowerNeedle)
	if byteIdx < 0 {
		return string(runes[:maxRunes-1]) + "…"
	}
	matchStart := min(utf8.RuneCountInString(lowerClean[:byteIdx]), len(runes))
	start := max(0, matchStart-maxRunes/3)
	end := min(len(runes), start+maxRunes)
	if end-start < maxRunes && start > 0 {
		start = max(0, end-maxRunes)
	}
	var out strings.Builder
	if start > 0 {
		out.WriteString("…")
	}
	out.WriteString(string(runes[start:end]))
	if end < len(runes) {
		out.WriteString("…")
	}
	return out.String()
}

// SearchGlobal searches threads (title, last_summary, branch, project name) and settled messages across all projects.
// When excludeProjectID is non-empty, that project is excluded before applying LIMIT.
func (d *Database) SearchGlobal(query, excludeProjectID string, includeResolved bool, limit int) (model.GlobalSearchResults, error) {
	empty := model.GlobalSearchResults{
		Threads:  []model.RecentThread{},
		Messages: []model.GlobalMessageSearchResult{},
	}
	trimmed := strings.TrimSpace(query)
	if trimmed == "" || limit < 1 {
		return empty, nil
	}
	lowerQuery := strings.ToLower(trimmed)
	tokens := strings.Fields(lowerQuery)
	if len(tokens) > 8 {
		tokens = tokens[:8]
	}

	d.mu.Lock()
	defer d.mu.Unlock()

	// Filter threads in Go using Unicode-aware strings.ToLower so non-ASCII case folding
	// (e.g. "École" vs "école") matches consistently across all projects.
	allThreads, err := collect(d.conn, scanRecentThread, `
		SELECT t.id, t.project_id, p.name, t.role, t.title, t.status,
			t.unread_count, t.workspace_mode, t.branch_name, t.last_summary, t.updated_at
		FROM threads AS t
		JOIN projects AS p ON p.id = t.project_id
		WHERE (? OR t.status <> 'resolved')
			AND (? = '' OR t.project_id <> ?)
		ORDER BY t.updated_at DESC, t.rowid DESC`, includeResolved, excludeProjectID, excludeProjectID)
	if err != nil {
		return empty, err
	}
	var titleHits, otherHits []model.RecentThread
	for _, t := range allThreads {
		lowerTitle := strings.ToLower(t.Title)
		haystack := lowerTitle + " " + strings.ToLower(t.LastSummary) + " " + strings.ToLower(t.BranchName) + " " + strings.ToLower(t.ProjectName)
		matched := true
		for _, tok := range tokens {
			if !strings.Contains(haystack, tok) {
				matched = false
				break
			}
		}
		if !matched {
			continue
		}
		if strings.Contains(lowerTitle, lowerQuery) {
			titleHits = append(titleHits, t)
		} else {
			otherHits = append(otherHits, t)
		}
	}
	threads := make([]model.RecentThread, 0, min(limit, len(titleHits)+len(otherHits)))
	for _, group := range [][]model.RecentThread{titleHits, otherHits} {
		for _, t := range group {
			if len(threads) >= limit {
				break
			}
			threads = append(threads, t)
		}
	}

	messages := []model.GlobalMessageSearchResult{}
	seenMessages := make(map[string]struct{}, limit)
	if match := ftsQuery(trimmed); match != "" {
		messages, err = collect(d.conn, func(s scanner) (model.GlobalMessageSearchResult, error) {
			var r model.GlobalMessageSearchResult
			err := s.Scan(&r.ProjectID, &r.ProjectName, &r.MessageID, &r.ThreadID, &r.ThreadTitle,
				&r.ThreadStatus, &r.Role, &r.AuthorLabel, &r.CreatedAt, &r.Snippet)
			return r, err
		}, `SELECT p.id, p.name, m.id, t.id, t.title, t.status, m.role, m.author_label, m.created_at,
			substr(snippet(messages_fts, -1, '', '', '…', 24), 1, 400)
			FROM messages_fts
			JOIN messages AS m ON m.rowid = messages_fts.rowid AND m.id = messages_fts.message_id
			JOIN threads AS t ON t.id = m.thread_id
			JOIN projects AS p ON p.id = t.project_id
			WHERE messages_fts MATCH ? AND (? OR t.status <> 'resolved')
				AND (? = '' OR t.project_id <> ?)
			ORDER BY bm25(messages_fts), m.created_at DESC, m.rowid DESC LIMIT ?`,
			match, includeResolved, excludeProjectID, excludeProjectID, limit)
		if err != nil {
			return empty, err
		}
		for _, hit := range messages {
			seenMessages[hit.MessageID] = struct{}{}
		}
	}

	// FTS5 unicode61 tokenizes CJK runs as whole words; supplement up to limit with a read-only
	// substring query on non-ASCII inputs (strictly excluding hidden_context and streaming drafts).
	if len(messages) < limit && hasNonASCII(trimmed) && utf8.RuneCountInString(trimmed) >= 2 {
		remaining := limit - len(messages)
		extra, err := collect(d.conn, func(s scanner) (model.GlobalMessageSearchResult, error) {
			var r model.GlobalMessageSearchResult
			var content string
			err := s.Scan(&r.ProjectID, &r.ProjectName, &r.MessageID, &r.ThreadID, &r.ThreadTitle,
				&r.ThreadStatus, &r.Role, &r.AuthorLabel, &r.CreatedAt, &content)
			if err != nil {
				return r, err
			}
			r.Snippet = buildTextSnippet(content, trimmed, 160)
			return r, nil
		}, `SELECT p.id, p.name, m.id, t.id, t.title, t.status, m.role, m.author_label, m.created_at, m.content
			FROM messages AS m
			JOIN threads AS t ON t.id = m.thread_id
			JOIN projects AS p ON p.id = t.project_id
			WHERE m.status <> 'streaming' AND trim(m.content, char(9,10,11,12,13,32)) <> ''
				AND (? OR t.status <> 'resolved')
				AND (? = '' OR t.project_id <> ?)
				AND (instr(m.content || ' ' || m.author_label, ?) > 0 OR instr(lower(m.content || ' ' || m.author_label), ?) > 0)
			ORDER BY m.created_at DESC, m.rowid DESC LIMIT ?`,
			includeResolved, excludeProjectID, excludeProjectID, trimmed, lowerQuery, remaining+len(seenMessages))
		if err != nil {
			return empty, err
		}
		for _, hit := range extra {
			if len(messages) >= limit {
				break
			}
			if _, dup := seenMessages[hit.MessageID]; dup {
				continue
			}
			seenMessages[hit.MessageID] = struct{}{}
			messages = append(messages, hit)
		}
	}

	return model.GlobalSearchResults{Threads: threads, Messages: messages}, nil
}

// ListMessageContext returns a bounded chronological window around an exact
// message, including the target. It returns an empty window for another thread's ID.
func (d *Database) ListMessageContext(threadID, messageID string, includeToolCalls bool) ([]model.Message, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	columns := projectMessageColumns(includeToolCalls)
	return collect(d.conn, scanMessage, `
		WITH target AS (
			SELECT created_at, rowid FROM messages WHERE thread_id = ? AND id = ?
		), before AS (
			SELECT rowid AS seq, `+columns+` FROM messages
			WHERE thread_id = ? AND (created_at, rowid) <= (SELECT created_at, rowid FROM target)
			ORDER BY created_at DESC, rowid DESC LIMIT 5
		), after AS (
			SELECT rowid AS seq, `+columns+` FROM messages
			WHERE thread_id = ? AND (created_at, rowid) > (SELECT created_at, rowid FROM target)
			ORDER BY created_at ASC, rowid ASC LIMIT 4
		)
		SELECT `+messageReadColumns+` FROM (SELECT * FROM before UNION ALL SELECT * FROM after)
		ORDER BY created_at ASC, seq ASC`, threadID, messageID, threadID, threadID)
}
