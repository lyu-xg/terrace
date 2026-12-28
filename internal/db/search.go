package db

import (
	"database/sql"
	"database/sql/driver"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/lyu-xg/terrace/internal/model"
	"modernc.org/sqlite"
)

func init() {
	if err := sqlite.RegisterDeterministicScalarFunction("unicode_lower", 1,
		func(_ *sqlite.FunctionContext, args []driver.Value) (driver.Value, error) {
			switch v := args[0].(type) {
			case nil:
				return nil, nil
			case string:
				return strings.ToLower(v), nil
			case []byte:
				return strings.ToLower(string(v)), nil
			default:
				return strings.ToLower(fmt.Sprint(v)), nil
			}
		}); err != nil {
		panic(fmt.Errorf("register sqlite unicode_lower: %w", err))
	}
}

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

const searchComparisonJoins = `
	LEFT JOIN worker_comparison_candidates AS wcc ON wcc.thread_id = t.id
	LEFT JOIN worker_comparisons AS wc ON wc.id = wcc.comparison_id AND wc.blind = 1 AND wc.revealed_at = ''`

const searchTitle = `CASE WHEN wc.id IS NULL THEN t.title ELSE wcc.blind_label END`
const searchMessageColumns = `m.id, t.id, ` + searchTitle + `, t.status, m.role,
	CASE WHEN wc.id IS NULL THEN m.author_label ELSE '' END, m.created_at`

// FTS5 needs a separate MATCH for content-only searches. Keep the two sets
// disjoint before ranking and limiting, including when an OR query matches
// both author and content. Column 5 is content in messages_fts.
const ftsHitColumns = `rowid AS mid, message_id, project_id, bm25(messages_fts) AS score,
	substr(snippet(messages_fts, 5, '', '', '…', 24), 1, 400) AS snippet`
const searchFTSFrom = `
	FROM (
		SELECT ` + ftsHitColumns + `, 0 AS blind FROM messages_fts WHERE messages_fts MATCH ?1
		UNION ALL
		SELECT ` + ftsHitColumns + `, 1 AS blind FROM messages_fts WHERE content MATCH ?1
	) AS hit
	JOIN messages AS m ON m.rowid = hit.mid AND m.id = hit.message_id
	JOIN threads AS t ON t.id = m.thread_id AND t.project_id = hit.project_id` + searchComparisonJoins
const searchFTSWhere = `
	WHERE hit.blind = (wc.id IS NOT NULL) AND (?2 OR t.status <> 'resolved') AND t.id NOT GLOB 'thr_heartbeat_*'`
const searchFTSOrder = `
	ORDER BY hit.score, m.created_at DESC, m.rowid DESC LIMIT ?`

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
	}, `SELECT `+searchMessageColumns+`, hit.snippet`+searchFTSFrom+searchFTSWhere+`
		AND t.role!='chat' AND t.project_id = ?`+searchFTSOrder, match, includeResolved, projectID, limit)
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
	return d.SearchGlobalScope(query, excludeProjectID, includeResolved, limit, "workspace")
}

func (d *Database) SearchGlobalScope(query, excludeProjectID string, includeResolved bool, limit int, scope string) (model.GlobalSearchResults, error) {
	if scope == "" {
		scope = "workspace"
	}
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

	threads, err := searchGlobalThreads(d.conn, lowerQuery, tokens, scope, excludeProjectID, includeResolved, limit)
	if err != nil {
		return empty, err
	}
	messages, seen, err := searchGlobalMessagesFTS(d.conn, trimmed, scope, excludeProjectID, includeResolved, limit)
	if err != nil {
		return empty, err
	}
	// FTS5 unicode61 tokenizes CJK runs as whole words; supplement up to limit with a
	// substring query on non-ASCII inputs (strictly excluding hidden_context and streaming drafts).
	if len(messages) < limit && hasNonASCII(trimmed) && utf8.RuneCountInString(trimmed) >= 2 {
		extra, err := searchGlobalMessagesSubstring(d.conn, trimmed, lowerQuery, scope, excludeProjectID, includeResolved, limit-len(messages), seen)
		if err != nil {
			return empty, err
		}
		messages = append(messages, extra...)
	}
	for i := range threads {
		threads[i].Scope = "workspace"
		if threads[i].ProjectID == model.ChatProjectID {
			threads[i].Scope = "chat"
			threads[i].ProjectID = ""
			threads[i].LastSummary = ""
		}
	}
	for i := range messages {
		messages[i].Scope = "workspace"
		if messages[i].ProjectID == model.ChatProjectID {
			messages[i].Scope = "chat"
			messages[i].ProjectID = ""
		}
	}
	return model.GlobalSearchResults{Threads: threads, Messages: messages}, nil
}

func searchGlobalThreads(q queryer, lowerQuery string, tokens []string, scope, excludeProjectID string, includeResolved bool, limit int) ([]model.RecentThread, error) {
	const haystack = `unicode_lower(CASE WHEN p.kind='chat' THEN t.title WHEN wc.id IS NULL THEN t.title || ' ' || t.last_summary
		ELSE wcc.blind_label END || CASE WHEN p.kind='chat' THEN '' ELSE ' ' || t.branch_name || ' ' || p.name END)`
	var where strings.Builder
	args := make([]any, 0, 5+len(tokens))
	where.WriteString("(?='all' OR p.kind=?) AND (? OR t.status <> 'resolved') AND t.id NOT GLOB 'thr_heartbeat_*' AND (? = '' OR t.project_id <> ?)")
	args = append(args, scope, scope, includeResolved, excludeProjectID, excludeProjectID)
	for _, tok := range tokens {
		where.WriteString(" AND instr(" + haystack + ", ?) > 0")
		args = append(args, tok)
	}
	args = append(args, lowerQuery, limit)
	return collect(q, scanRecentThread, `
		SELECT t.id, t.project_id, p.name, t.is_default, t.role, `+searchTitle+` AS visible_title, t.status,
			t.unread_count, t.workspace_mode, t.branch_name, CASE WHEN wc.id IS NULL THEN t.last_summary ELSE '' END,
			t.updated_at, `+idleTurnStatus+`
		FROM threads AS t
		JOIN projects AS p ON p.id = t.project_id`+searchComparisonJoins+`
		WHERE `+where.String()+`
		ORDER BY (instr(unicode_lower(visible_title), ?) > 0) DESC, t.updated_at DESC, t.rowid DESC
		LIMIT ?`, args...)
}

func searchGlobalMessagesFTS(q queryer, query, scope, excludeProjectID string, includeResolved bool, limit int) ([]model.GlobalMessageSearchResult, map[string]struct{}, error) {
	seen := make(map[string]struct{}, limit)
	match := ftsQuery(query)
	if match == "" {
		return []model.GlobalMessageSearchResult{}, seen, nil
	}
	messages, err := collect(q, func(s scanner) (model.GlobalMessageSearchResult, error) {
		var r model.GlobalMessageSearchResult
		err := s.Scan(&r.ProjectID, &r.ProjectName, &r.MessageID, &r.ThreadID, &r.ThreadTitle,
			&r.ThreadStatus, &r.Role, &r.AuthorLabel, &r.CreatedAt, &r.Snippet)
		return r, err
	}, `SELECT p.id, p.name, `+searchMessageColumns+`, hit.snippet`+searchFTSFrom+`
		JOIN projects AS p ON p.id = t.project_id`+searchFTSWhere+`
		AND (?3 = '' OR t.project_id <> ?3) AND (?4='all' OR p.kind=?4)`+searchFTSOrder,
		match, includeResolved, excludeProjectID, scope, limit)
	if err != nil {
		return nil, nil, err
	}
	for _, hit := range messages {
		seen[hit.MessageID] = struct{}{}
	}
	return messages, seen, nil
}

func searchGlobalMessagesSubstring(q queryer, trimmed, lowerQuery, scope, excludeProjectID string, includeResolved bool, remaining int, seen map[string]struct{}) ([]model.GlobalMessageSearchResult, error) {
	extra, err := collect(q, func(s scanner) (model.GlobalMessageSearchResult, error) {
		var r model.GlobalMessageSearchResult
		var content string
		err := s.Scan(&r.ProjectID, &r.ProjectName, &r.MessageID, &r.ThreadID, &r.ThreadTitle,
			&r.ThreadStatus, &r.Role, &r.AuthorLabel, &r.CreatedAt, &content)
		if err != nil {
			return r, err
		}
		r.Snippet = buildTextSnippet(content, trimmed, 160)
		return r, nil
	}, `SELECT p.id, p.name, `+searchMessageColumns+`, m.content
		FROM messages AS m
		JOIN threads AS t ON t.id = m.thread_id
		JOIN projects AS p ON p.id = t.project_id`+searchComparisonJoins+`
		WHERE (?='all' OR p.kind=?) AND m.status <> 'streaming' AND trim(m.content, char(9,10,11,12,13,32)) <> ''
			AND (? OR t.status <> 'resolved') AND t.id NOT GLOB 'thr_heartbeat_*'
			AND (? = '' OR t.project_id <> ?)
			AND instr(unicode_lower(CASE WHEN wc.id IS NULL THEN m.content || ' ' || m.author_label ELSE m.content END), ?) > 0
		ORDER BY m.created_at DESC, m.rowid DESC LIMIT ?`,
		scope, scope, includeResolved, excludeProjectID, excludeProjectID, lowerQuery, remaining+len(seen))
	if err != nil {
		return nil, err
	}
	out := make([]model.GlobalMessageSearchResult, 0, min(remaining, len(extra)))
	for _, hit := range extra {
		if len(out) >= remaining {
			break
		}
		if _, dup := seen[hit.MessageID]; dup {
			continue
		}
		seen[hit.MessageID] = struct{}{}
		out = append(out, hit)
	}
	return out, nil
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
			SELECT `+columns+` FROM messages
			WHERE thread_id = ? AND (created_at, rowid) <= (SELECT created_at, rowid FROM target)
			ORDER BY created_at DESC, rowid DESC LIMIT 5
		), after AS (
			SELECT `+columns+` FROM messages
			WHERE thread_id = ? AND (created_at, rowid) > (SELECT created_at, rowid FROM target)
			ORDER BY created_at ASC, rowid ASC LIMIT 4
		)
		SELECT `+messageReadColumns+` FROM (SELECT * FROM before UNION ALL SELECT * FROM after)
		ORDER BY created_at ASC, sequence ASC`, threadID, messageID, threadID, threadID)
}
