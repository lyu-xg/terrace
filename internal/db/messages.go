package db

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/lyu-xg/terrace/internal/model"
)

const messageColumnsBeforeTools = `id, thread_id, role, author_label, content, `
const messageColumnsAfterTools = `, usage_json, attachments_json, status, created_at, hidden_context, forwarded_user_intent, reply_to_json, work_trace_json, worked_ms, peer_json, peer_origin,channel_origin_json,cause_json,runtime_notice,remote_peer_json`
const messageColumns = messageColumnsBeforeTools + `tool_calls_json` + messageColumnsAfterTools
const messageReadColumns = `sequence, ` + messageColumns + `, omitted_tool_count, dispatch_tools_json`

func projectMessageColumns(includeToolCalls bool) string {
	if includeToolCalls {
		return `rowid AS sequence, ` + messageColumns + `, 0 AS omitted_tool_count, '' AS dispatch_tools_json`
	}
	return `rowid AS sequence, ` + messageColumnsBeforeTools +
		`CASE WHEN status = 'streaming' THEN tool_calls_json ELSE '[]' END AS tool_calls_json` +
		messageColumnsAfterTools + `,
		CASE WHEN status = 'streaming' OR tool_calls_json = '[]' THEN 0
		     WHEN json_valid(tool_calls_json) THEN json_array_length(tool_calls_json) +
		        CASE WHEN instr(tool_calls_json, '"_collapsed"') > 0 THEN
		          (SELECT coalesce(sum(json_extract(value,'$.collapsed') - 1), 0)
		           FROM json_each(tool_calls_json)
		           WHERE type='object' AND json_extract(value,'$.name')='_collapsed'
		             AND json_extract(value,'$.collapsed') > 0)
		        ELSE 0 END
		     ELSE 0 END AS omitted_tool_count,
		CASE WHEN COALESCE(status, '') != 'streaming' AND json_valid(tool_calls_json)
		          AND json_array_length(tool_calls_json) > 0
		          AND (instr(lower(tool_calls_json), 'spawn_worker') > 0
		               OR instr(lower(tool_calls_json), 'message_worker') > 0)
		     THEN tool_calls_json
		     ELSE '' END AS dispatch_tools_json`
}

// ErrQueuedTurnUnavailable indicates a requested queued turn has already been claimed or removed.
var ErrQueuedTurnUnavailable = errors.New("queued turn is no longer available")

func encodeReplyTo(ref *model.ReplyRef) (string, error) {
	if ref == nil {
		return "", nil
	}
	data, err := json.Marshal(ref)
	if err != nil {
		return "", err
	}
	return string(data), nil
}

func decodeReplyTo(raw string) *model.ReplyRef {
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "null" {
		return nil
	}
	var ref model.ReplyRef
	if err := json.Unmarshal([]byte(raw), &ref); err != nil {
		return nil
	}
	if strings.TrimSpace(ref.MessageID) == "" {
		return nil
	}
	if ref.BlockIndex != nil && *ref.BlockIndex < 0 {
		ref.BlockIndex = nil
	}
	return &ref
}

func encodeWorkTrace(items []model.WorkTraceItem) (string, error) {
	if len(items) == 0 {
		return "[]", nil
	}
	data, err := json.Marshal(items)
	if err != nil {
		return "", err
	}
	return string(data), nil
}

func decodeWorkTrace(raw string) []model.WorkTraceItem {
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "[]" || raw == "null" {
		return nil
	}
	var items []model.WorkTraceItem
	if err := json.Unmarshal([]byte(raw), &items); err != nil || len(items) == 0 {
		return nil
	}
	return items
}

func scanMessage(s scanner) (model.Message, error) {
	var m model.Message
	var tools, usage, attachments, replyTo, workTrace, dispatchTools, peer, origin, cause, notice, remotePeer string
	var omittedCount int
	if err := s.Scan(&m.Sequence, &m.ID, &m.ThreadID, &m.Role, &m.AuthorLabel, &m.Content, &tools,
		&usage, &attachments, &m.Status, &m.CreatedAt, &m.HiddenContext, &m.ForwardedUserIntent, &replyTo,
		&workTrace, &m.WorkedMS, &peer, &m.PeerOrigin, &origin, &cause, &notice, &remotePeer,
		&omittedCount, &dispatchTools); err != nil {
		return m, err
	}
	if err := decodeJSON(notice, &m.RuntimeNotice, nil); err != nil {
		return m, err
	}
	if err := readInputCause(cause, &m.Cause, &m.ChoiceRequestID); err != nil {
		return m, err
	}
	if err := readChannelOrigin(origin, &m.ChannelOrigin); err != nil {
		return m, err
	}
	if peer != "" {
		if err := json.Unmarshal([]byte(peer), &m.Peer); err != nil {
			return m, err
		}
	}
	if err := decodeJSON(remotePeer, &m.RemotePeer, nil); err != nil {
		slog.Warn("ignoring invalid remote_peer_json", "message_id", m.ID, "thread_id", m.ThreadID, "error", err)
		m.RemotePeer = nil
	}
	m.ReplyTo = decodeReplyTo(replyTo)
	m.WorkTrace = decodeWorkTrace(workTrace)
	if m.WorkedMS < 0 {
		m.WorkedMS = 0
	}
	var err error
	m.ToolCalls, err = decodeToolCalls(tools)
	if err != nil {
		return m, err
	}
	m.ToolCallsCount = model.ToolCallCount(m.ToolCalls) + omittedCount
	m.ToolCallsOmitted = omittedCount > 0
	if len(m.ToolCalls) > 0 {
		m.DispatchedThreads = extractDispatchedThreads(m.ToolCalls)
	} else if dispatchTools != "" {
		m.DispatchedThreads = extractDispatchedThreadsFromJSON(dispatchTools)
	}
	if err := decodeJSON(usage, &m.Usage, map[string]any{}); err != nil {
		return m, err
	}
	err = decodeJSON(attachments, &m.Attachments, []model.PublicAttachment{})
	return m, err
}

func (d *Database) GetThreadMessage(threadID, messageID string) (*model.Message, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return one(d.conn.QueryRow("SELECT "+projectMessageColumns(true)+" FROM messages WHERE thread_id=? AND id=?",
		threadID, messageID), scanMessage)
}

// GetThreadMessageSummary fetches a message without decoding heavy or legacy
// malformed tool_calls_json payloads.
func (d *Database) GetThreadMessageSummary(threadID, messageID string) (*model.Message, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return one(d.conn.QueryRow("SELECT "+projectMessageColumns(false)+" FROM messages WHERE thread_id=? AND id=?",
		threadID, messageID), scanMessage)
}

func (d *Database) ListMessages(threadID string, limit int) ([]model.Message, error) {
	return d.listMessages(threadID, limit, true)
}

func (d *Database) ListMessagesSummary(threadID string, limit int) ([]model.Message, error) {
	return d.listMessages(threadID, limit, false)
}

// ExplainMessages returns the selected assistant message followed by the most
// recent visible conversation, newest first. Never load tools or hidden context.
func (d *Database) ExplainMessages(threadID, messageID string, preceding int) ([]model.Message, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return collect(d.conn, func(s scanner) (model.Message, error) {
		var m model.Message
		err := s.Scan(&m.Role, &m.Content)
		return m, err
	}, `SELECT role, content FROM messages
		WHERE thread_id=? AND (created_at, rowid) <= (
			SELECT created_at, rowid FROM messages
			WHERE thread_id=? AND id=? AND role='assistant' AND status<>'streaming'
				AND trim(content) <> '')
		AND role IN ('user','assistant','channel_outbound') AND trim(content) <> ''
		-- Only the explicitly selected message may include an external turn.
		AND (id=? OR json_extract(nullif(cause_json,''),'$.external_origin') IS NULL)
		AND NOT (role='user' AND (hidden_context LIKE 'Approval %'
			OR hidden_context LIKE 'The authenticated owner approved the federated draft.%'
			OR hidden_context LIKE 'The authenticated owner denied the federated draft.%')
			AND content IN ('Approval approved.', 'Approval denied.'))
		ORDER BY created_at DESC, rowid DESC LIMIT ?`, threadID, threadID, messageID, messageID, preceding+1)
}

func (d *Database) ListMessagesBefore(threadID, beforeID string, limit int, includeToolCalls bool) ([]model.Message, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	var createdAt string
	var rowID int64
	err := d.conn.QueryRow(
		`SELECT created_at, rowid FROM messages WHERE thread_id=? AND id=?`,
		threadID, beforeID,
	).Scan(&createdAt, &rowID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrMessageNotFound
	}
	if err != nil {
		return nil, err
	}
	return collect(d.conn, scanMessage, `SELECT `+messageReadColumns+` FROM (
		SELECT `+projectMessageColumns(includeToolCalls)+`
		FROM messages
		WHERE thread_id=? AND (created_at, rowid) < (?, ?)
		ORDER BY created_at DESC, rowid DESC LIMIT ?
	) ORDER BY created_at ASC, sequence ASC`, threadID, createdAt, rowID, limit)
}

// GetThreadMessageSequence resolves an ID only within the selected thread.
func (d *Database) GetThreadMessageSequence(threadID, messageID string) (int64, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	var seq int64
	err := d.conn.QueryRow("SELECT rowid FROM messages WHERE thread_id=? AND id=?", threadID, messageID).Scan(&seq)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrMessageNotFound
	}
	return seq, err
}

// ListMessagesAfter pages in insertion order, independent of timestamp edits.
func (d *Database) ListMessagesAfter(threadID string, afterSeq int64, limit int, includeToolCalls bool) ([]model.Message, bool, error) {
	if limit < 1 {
		return nil, false, errors.New("message page limit must be positive")
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	messages, err := collect(d.conn, scanMessage, `SELECT `+projectMessageColumns(includeToolCalls)+`
		FROM messages WHERE thread_id=? AND rowid > ? ORDER BY rowid ASC LIMIT ?`, threadID, afterSeq, limit+1)
	if err != nil {
		return nil, false, err
	}
	if len(messages) > limit {
		return messages[:limit], true, nil
	}
	return messages, false, nil
}

// LatestUserIntent ignores generated approval replies and worker notifications.
func (d *Database) LatestUserIntent(threadID string) (string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	var content string
	err := d.conn.QueryRow(`SELECT content FROM messages WHERE thread_id=?
		AND TRIM(content, char(9, 10, 13, 32)) <> ''
		AND ((role='user' AND hidden_context = '')
			OR (role='coordinator' AND COALESCE(forwarded_user_intent, hidden_context <> '')))
		ORDER BY created_at DESC, rowid DESC LIMIT 1`, threadID).Scan(&content)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return content, err
}

func (d *Database) listMessages(threadID string, limit int, includeToolCalls bool) ([]model.Message, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return collect(d.conn, scanMessage, `SELECT `+messageReadColumns+` FROM (
		SELECT `+projectMessageColumns(includeToolCalls)+`
		FROM messages WHERE thread_id=? ORDER BY created_at DESC, rowid DESC LIMIT ?
	) ORDER BY created_at ASC, sequence ASC`, threadID, limit)
}

// GetThreadToolCalls returns nil for an unknown message and an empty slice for a message with no calls.
func (d *Database) GetThreadToolCalls(threadID, messageID string) ([]model.ToolCall, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	var raw string
	err := d.conn.QueryRow("SELECT tool_calls_json FROM messages WHERE thread_id=? AND id=?",
		threadID, messageID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return decodeToolCalls(raw)
}

func (d *Database) CreateMessage(m model.Message, queuedTurnIDs []string) (*model.Message, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if m.Role == "assistant" && len(m.Usage) > 0 {
		delete(d.meters, m.ThreadID)
	}
	msg, err := transaction(d.conn, func(tx *sql.Tx) (*model.Message, error) {
		created, err := createMessage(tx, m, queuedTurnIDs)
		if err != nil || created == nil || len(queuedTurnIDs) == 0 {
			return created, err
		}
		// A recovered detached continuation may fall back to an in-process
		// turn. Keep its replay marker until the input is durably claimed.
		_, err = tx.Exec("DELETE FROM detached_continuations WHERE thread_id=?", m.ThreadID)
		return created, err
	})
	if err == nil && msg == nil {
		return nil, model.ErrFederationTurnDiscarded
	}
	return msg, err
}

// CreateSteerMessage records input accepted into a running turn and splits the
// turn's live assistant row around it in the same transaction.
func (d *Database) CreateSteerMessage(m model.Message, queuedTurnIDs []string, split *model.SteerSplit) (*model.Message, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return transaction(d.conn, func(tx *sql.Tx) (*model.Message, error) {
		return recordSteerMessage(tx, m, queuedTurnIDs, split)
	})
}

func recordSteerMessage(tx *sql.Tx, m model.Message, ids []string, split *model.SteerSplit) (*model.Message, error) {
	created, err := createMessage(tx, m, ids)
	if err != nil || created == nil {
		return nil, err
	}
	// A native notification has no separate turn to settle its exchange.
	if created.Role == model.RoleRemotePeerNotify {
		if _, err := tx.Exec(`UPDATE federation_exchanges SET state='completed',updated_at=?
			WHERE local_thread_id=? AND request_message_id=? AND state='inbound_running'`, now(), m.ThreadID, created.ID); err != nil {
			return nil, err
		}
	}
	if split != nil {
		err = splitLiveMessage(tx, m.ThreadID, split, created)
	}
	return created, err
}

// splitLiveMessage moves the output streamed before an accepted input into a
// new row at the live row's position. The live row keeps its ID and moves
// after the input. Timestamps are strictly ordered (before < input < live),
// even when the clock has not advanced or went back, so the order never
// depends on rowid.
func splitLiveMessage(tx *sql.Tx, threadID string, split *model.SteerSplit, input *model.Message) error {
	var startedAt string
	err := tx.QueryRow(`SELECT created_at FROM messages
		WHERE thread_id=? AND id=? AND role='assistant' AND status='streaming'`, threadID, split.LiveID).Scan(&startedAt)
	if errors.Is(err, sql.ErrNoRows) {
		// The turn settled first, so its row already precedes the input.
		split.Before = nil
		return nil
	}
	if err != nil {
		return err
	}
	// A request belongs to the segment that issued it, even if the tool
	// ran before the first text delta or the answer already closed it.
	split.RequestIDs, err = collect(tx, func(s scanner) (string, error) {
		var id string
		err := s.Scan(&id)
		return id, err
	}, "SELECT id FROM thread_requests WHERE thread_id=? AND source_message_id=?", threadID, split.LiveID)
	if err != nil {
		return err
	}
	if split.Before == nil && len(split.RequestIDs) != 0 {
		split.Before = &model.Message{
			ThreadID: threadID, Role: "assistant", Status: "done", AuthorLabel: split.Live.AuthorLabel,
			PeerOrigin: split.Live.PeerOrigin, Cause: split.Live.Cause,
		}
	}
	if split.Before != nil {
		before, err := createMessage(tx, *split.Before, nil)
		if err != nil {
			return err
		}
		if _, err := tx.Exec("UPDATE messages SET created_at=? WHERE id=?", startedAt, before.ID); err != nil {
			return err
		}
		if len(split.RequestIDs) != 0 {
			if _, err := tx.Exec(`UPDATE thread_requests SET source_message_id=?
				WHERE thread_id=? AND source_message_id=?`, before.ID, threadID, split.LiveID); err != nil {
				return err
			}
		}
		if finish := split.ChannelFinish; finish != nil {
			origin, err := insertChannelOutput(tx, before.ID, *finish)
			if errors.Is(err, model.ErrChannelSecretBlocked) {
				// The driver already accepted this steer. Retire the old
				// delivery even when its text cannot leave the server.
				origin = before.ChannelOrigin.Inherit()
				origin.Outbound = &model.ChannelOutbound{Mode: "silent", DeliveryStatus: "suppressed", SilentReason: "secret_blocked"}
				_, err = tx.Exec("UPDATE messages SET channel_origin_json=? WHERE id=?", encodeOrigin(origin), before.ID)
			}
			if err != nil {
				return err
			}
			before.ChannelOrigin = origin
		}
		before.CreatedAt = startedAt
		split.Before = before
	}
	if input.CreatedAt <= startedAt {
		input.CreatedAt = laterTimestamp(startedAt)
		if _, err := tx.Exec("UPDATE messages SET created_at=? WHERE id=?", input.CreatedAt, input.ID); err != nil {
			return err
		}
	}
	live := split.Live
	live.CreatedAt = laterTimestamp(input.CreatedAt)
	live.WorkedMS = 0
	fields, err := messageFields(model.MessagePatch{
		Content: &live.Content, ToolCalls: &live.ToolCalls, WorkTrace: &live.WorkTrace,
		WorkedMS: &live.WorkedMS, Usage: &live.Usage,
	})
	if err != nil {
		return err
	}
	if input.ChannelOrigin.FromChat() {
		fields.add("channel_origin_json", encodeOrigin(live.ChannelOrigin))
		fields.add("cause_json", encodeInputCause(live.Cause, ""))
	}
	fields.add("created_at", live.CreatedAt)
	if err := fields.apply(tx, "messages", split.LiveID); err != nil {
		return err
	}
	split.Live = live
	return nil
}

// laterTimestamp returns now, or the first instant after the given timestamp
// when the clock has not moved past it. Ties would fall back to rowid order.
func laterTimestamp(after string) string {
	next := now()
	if next > after {
		return next
	}
	at, err := time.Parse(timestampLayout, after)
	if err != nil {
		return next
	}
	return at.Add(time.Microsecond).UTC().Format(timestampLayout)
}

func createMessage(tx *sql.Tx, m model.Message, queuedTurnIDs []string) (*model.Message, error) {
	m.ID = defaultString(m.ID, newID("msg"))
	if model.IsHeartbeatThread(m.ThreadID) {
		if err := linkHeartbeatMessage(tx, m); err != nil {
			return nil, err
		}
	}
	m.Status = defaultString(m.Status, "done")
	m.CreatedAt = now()
	if m.Role == model.RoleChannelOutbound {
		// Keep the displayed transcript in insertion order across clock adjustments.
		var previous string
		if err := tx.QueryRow("SELECT coalesce(max(created_at),'') FROM messages WHERE thread_id=?", m.ThreadID).Scan(&previous); err != nil {
			return nil, err
		}
		m.CreatedAt = laterTimestamp(previous)
	}
	m.ToolCalls = nonNil(m.ToolCalls)
	m.ToolCallsOmitted = false
	m.Attachments = nonNil(m.Attachments)
	m.ReplyTo = m.ReplyTo.Clone()
	if m.Usage == nil {
		m.Usage = map[string]any{}
	}
	stored, tools, err := prepareToolCalls(m.ToolCalls)
	m.ToolCalls = stored
	m.ToolCallsCount = model.ToolCallCount(stored)
	m.DispatchedThreads = extractDispatchedThreads(stored)
	if err != nil {
		return nil, err
	}
	usage, err := json.Marshal(m.Usage)
	if err != nil {
		return nil, err
	}
	attachments, err := json.Marshal(m.Attachments)
	if err != nil {
		return nil, err
	}

	if len(queuedTurnIDs) > 0 {
		parts := make([]string, 0, len(queuedTurnIDs))
		hiddenParts := make([]string, 0, len(queuedTurnIDs))
		for _, id := range queuedTurnIDs {
			var content, hidden, requestID, sender, replyTo, origin, cause string
			var notify bool
			err := tx.QueryRow("DELETE FROM queued_turns WHERE thread_id=? AND id=? RETURNING content, hidden_context, request_id, sender_role, reply_to_json,channel_origin_json,cause_json,notify_coordinator_on_done",
				m.ThreadID, id).Scan(&content, &hidden, &requestID, &sender, &replyTo, &origin, &cause, &notify)
			if errors.Is(err, sql.ErrNoRows) {
				if isInboundRemoteRole(m.Role) && len(queuedTurnIDs) == 1 {
					// Pause, revoke or expiry won the race after the queue peek.
					return nil, nil
				}
				return nil, fmt.Errorf("%w: %s", ErrQueuedTurnUnavailable, id)
			}
			if err != nil {
				return nil, err
			}
			if _, err := tx.Exec("UPDATE deferred_worker_reports SET notify=? WHERE queue_id=?", notify, id); err != nil {
				return nil, err
			}
			if err := readInputCause(cause, &m.Cause, &m.ChoiceRequestID); err != nil {
				return nil, err
			}
			if len(queuedTurnIDs) != 1 || m.Role != "user" {
				m.ChoiceRequestID = ""
			}
			if isInboundRemoteRole(sender) {
				if len(queuedTurnIDs) != 1 || sender != m.Role {
					return nil, ErrQueuedTurnUnavailable
				}
				if !m.Cause.IsExternal() {
					return nil, nil
				}
				return claimRemoteTurn(tx, m.ThreadID, id, sender)
			}
			if origin != "" {
				if err := readChannelOrigin(origin, &m.ChannelOrigin); err != nil {
					return nil, err
				}
			}
			if requestID != "" {
				req, err := getOpenRequest(tx, m.ThreadID)
				if err != nil {
					return nil, err
				}
				if req == nil || req.ID != requestID || req.Status != "answering" || m.Role != sender {
					return nil, model.ErrRequestUnavailable
				}
				userReply := sender == "user" && req.Owner == "user"
				handoffReply := sender == "coordinator" || (sender == "user" && req.Owner == "coordinator")
				if !userReply && !(handoffReply && req.Approval == nil && len(queuedTurnIDs) == 1) {
					return nil, model.ErrRequestUnavailable
				}
				if req.Approval != nil {
					if len(queuedTurnIDs) != 1 {
						return nil, model.ErrApprovalUnavailable
					}
					if recordedID, replay := strings.CutPrefix(req.ResolutionSummary, approvalReplyRecorded); replay {
						recorded, err := one(tx.QueryRow("SELECT "+projectMessageColumns(true)+
							" FROM messages WHERE thread_id=? AND id=?", m.ThreadID, recordedID), scanMessage)
						if err == nil && recorded == nil {
							err = ErrMessageNotFound
						}
						return recorded, err
					}
					if _, err := tx.Exec("UPDATE thread_requests SET resolution_summary=? WHERE id=?",
						approvalReplyRecorded+m.ID, req.ID); err != nil {
						return nil, err
					}
				}
			}
			if hidden != "" {
				hiddenParts = append(hiddenParts, hidden)
			}
			if ref := decodeReplyTo(replyTo); ref != nil && m.ReplyTo == nil {
				m.ReplyTo = ref
			}
			if content != "" {
				parts = append(parts, content)
			}
		}
		m.Content = strings.Join(parts, "\n\n")
		if len(hiddenParts) > 0 {
			m.HiddenContext = strings.Join(hiddenParts, "\n\n")
		}
	}

	replyToJSON, err := encodeReplyTo(m.ReplyTo)
	if err != nil {
		return nil, err
	}
	workTraceJSON, err := encodeWorkTrace(m.WorkTrace)
	if err != nil {
		return nil, err
	}
	if m.WorkedMS < 0 {
		m.WorkedMS = 0
	}
	peer := ""
	if m.Peer != nil {
		b, err := json.Marshal(m.Peer)
		if err != nil {
			return nil, err
		}
		peer = string(b)
	}
	remotePeer := ""
	if m.RemotePeer != nil {
		b, err := json.Marshal(m.RemotePeer)
		if err != nil {
			return nil, err
		}
		remotePeer = string(b)
	}
	notice, err := json.Marshal(m.RuntimeNotice)
	if err != nil {
		return nil, err
	}
	inserted, err := tx.Exec("INSERT INTO messages ("+messageColumns+") VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)",
		m.ID, m.ThreadID, m.Role, m.AuthorLabel, m.Content, string(tools), string(usage),
		string(attachments), m.Status, m.CreatedAt, m.HiddenContext, m.ForwardedUserIntent, replyToJSON, workTraceJSON, m.WorkedMS, peer, m.PeerOrigin, encodeOrigin(m.ChannelOrigin), encodeInputCause(m.Cause, m.ChoiceRequestID), string(notice), remotePeer)
	if err != nil {
		return nil, err
	}
	m.Sequence, err = inserted.LastInsertId()
	if err != nil {
		return nil, err
	}
	for _, id := range m.CoordinatorUpdateIDs {
		claimed, err := affected(tx.Exec(`UPDATE pending_coordinator_updates
			SET payload_json=json_set(payload_json, '$.DeliveryMessageID', ?)
			WHERE id=? AND COALESCE(json_extract(payload_json, '$.DeliveryMessageID'), '')='' AND target_thread_id=? AND ?='worker_report'`,
			m.ID, id, m.ThreadID, m.Role))
		if err != nil {
			return nil, err
		}
		if !claimed {
			return nil, fmt.Errorf("Coordinator update %s is no longer available", id)
		}
	}
	// Peer entries are committed independently of an assistant turn and can
	// arrive while a thread is waiting for an approval.
	unread := 0
	if m.Peer != nil && m.Role != "peer_audit" || m.RemotePeer != nil && m.Role != model.RoleRemotePeerSent {
		unread = 1
	}
	if m.Role == model.RoleChannelOutbound {
		_, err = tx.Exec("UPDATE threads SET updated_at=?,unread_count=unread_count+(status!='resolved') WHERE id=?", m.CreatedAt, m.ThreadID)
	} else {
		_, err = tx.Exec("UPDATE threads SET updated_at=?,unread_count=unread_count+? WHERE id=?", m.CreatedAt, unread, m.ThreadID)
	}
	return &m, err
}

func (d *Database) UpdateMessage(messageID string, patch model.MessagePatch) error {
	fields, err := messageFields(patch)
	if err != nil {
		return err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	// Ordinary stream flushes copy the already accounted delta. A legacy
	// checkpoint or a changed attribution needs a fresh replay on next use.
	if patch.AuthorLabel != nil || patch.Usage != nil && len(*patch.Usage) > 0 && (*patch.Usage)["accounting"] != "delta" {
		var id string
		if err := d.conn.QueryRow("SELECT thread_id FROM messages WHERE id=?", messageID).Scan(&id); err == nil {
			delete(d.meters, id)
		} else if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
	}
	if patch.TaskAttemptID == "" && patch.OutboundSeenSeq == 0 && patch.ChannelInterruption == nil && patch.ChannelFinish == nil && patch.PeerCompletion == nil && patch.RequestResolution == nil && patch.RequestAsk == "" && patch.CoordinatorUpdate == nil && len(patch.CoordinatorUpdateAcks) == 0 && patch.DetachedFinish == nil {
		return fields.apply(d.conn, "messages", messageID)
	}
	var receipt *model.Message
	var answerPeer *model.PeerRef
	var origin *model.ChannelOrigin
	_, err = transaction(d.conn, func(tx *sql.Tx) (struct{}, error) {
		if err := fields.apply(tx, "messages", messageID); err != nil {
			return struct{}{}, err
		}
		if patch.TaskAttemptID != "" {
			// A synthetic boot settlement never carries a stage receipt.
			if _, err := tx.Exec(`UPDATE project_task_attempts SET message_id=?,turn_ok=?,head_sha=COALESCE(NULLIF(?,''),head_sha) WHERE id=? AND message_id IS NULL AND state IN ('running','cancelled') AND thread_id=(SELECT thread_id FROM messages WHERE id=? AND role='assistant')`, messageID, patch.TaskTurnOK, patch.TaskTurnHead, patch.TaskAttemptID, messageID); err != nil {
				return struct{}{}, err
			}
		}
		if patch.RequestResolution != nil {
			if err := resolveAnswer(tx, messageID, *patch.RequestResolution); err != nil {
				return struct{}{}, err
			}
		}
		if patch.RequestAsk != "" {
			if err := setRequestAsk(tx, messageID, patch.RequestAsk); err != nil {
				return struct{}{}, err
			}
		}
		if u := patch.CoordinatorUpdate; u != nil {
			if patch.DeferredQueueID != "" {
				_, err := tx.Exec("INSERT INTO deferred_worker_reports(message_id,queue_id,notify,project_id,worker_id,payload_json) VALUES(?,?,?,?,?,?)",
					messageID, patch.DeferredQueueID, patch.DeferredNotify, u.ProjectID, u.WorkerThreadID, u.PayloadJSON)
				if err != nil {
					return struct{}{}, err
				}
			} else if err := insertCoordinatorUpdate(tx, *u); err != nil {
				return struct{}{}, err
			}
		}
		for _, id := range patch.CoordinatorUpdateAcks {
			if _, err := tx.Exec(`DELETE FROM pending_coordinator_updates WHERE id=? AND target_thread_id=(
				SELECT t.id FROM threads AS t JOIN messages AS m ON m.thread_id=t.id
				WHERE m.id=? AND t.role='coordinator')`, id, messageID); err != nil {
				return struct{}{}, err
			}
		}
		if next := patch.ChannelInterruption; next != nil {
			if _, err := tx.Exec("UPDATE messages SET channel_interrupted=1 WHERE id=?", messageID); err != nil {
				return struct{}{}, err
			}
			if len(next.Steers) > 0 {
				if err := saveContinuation(tx, next.ThreadID, messageID, *next); err != nil {
					return struct{}{}, err
				}
			} else if _, err := tx.Exec("DELETE FROM detached_continuations WHERE thread_id=? AND message_id=?", next.ThreadID, messageID); err != nil {
				return struct{}{}, err
			}
		}
		if patch.OutboundSeenSeq > 0 {
			if _, err := tx.Exec(`UPDATE threads SET outbound_seen_seq=max(outbound_seen_seq,?)
 WHERE id=(SELECT thread_id FROM messages WHERE id=? AND role='assistant' AND status='done')`, patch.OutboundSeenSeq, messageID); err != nil {
				return struct{}{}, err
			}
		}
		if patch.ChannelFinish != nil {
			if origin, err = insertChannelOutput(tx, messageID, *patch.ChannelFinish); err != nil {
				return struct{}{}, err
			}
		}
		if completion := patch.PeerCompletion; completion != nil {
			answerID := ""
			if completion.LinkAnswer {
				answerID = messageID
			}
			if completion.Requeue && !completion.LinkAnswer {
				receipt, err = requeueSteeredPeer(tx, completion.Delivery, completion.Body)
			} else {
				receipt, err = finishPeerDelivery(tx, completion.Delivery, completion.Body, answerID)
				if err == nil {
					answerPeer, err = linkPeerAnswer(tx, answerID, receipt)
				}
			}
			if err != nil {
				return struct{}{}, err
			}
		}
		if patch.DetachedFinish != nil {
			return struct{}{}, finishDetached(tx, messageID, *patch.DetachedFinish)
		}
		return struct{}{}, nil
	})
	if err == nil && patch.ChannelFinish != nil {
		patch.ChannelFinish.Origin = origin
	}
	if err == nil && patch.PeerCompletion != nil {
		patch.PeerCompletion.Receipt = receipt
		patch.PeerCompletion.AnswerPeer = answerPeer
	}
	return err
}

// setRequestAsk states the open clarification or legacy user request as the
// decision from that message's report. The thread summary follows when it
// still shows the old question. Approval requests keep their own action.
func setRequestAsk(tx *sql.Tx, messageID, ask string) error {
	var id, threadID, question string
	err := tx.QueryRow(`SELECT r.id, r.thread_id, r.question FROM thread_requests AS r
		WHERE r.thread_id=(SELECT thread_id FROM messages WHERE id=?) AND r.source_message_id=?
		AND r.status='pending' AND (r.owner='user' OR r.kind='clarification')
		AND NOT EXISTS (SELECT 1 FROM approvals WHERE request_id=r.id)`, messageID, messageID).Scan(&id, &threadID, &question)
	if errors.Is(err, sql.ErrNoRows) || err == nil && question == ask {
		return nil
	}
	if err != nil {
		return err
	}
	if _, err := tx.Exec("UPDATE thread_requests SET question=? WHERE id=?", ask, id); err != nil {
		return err
	}
	_, err = tx.Exec("UPDATE threads SET last_summary=? WHERE id=? AND last_summary=?", ask, threadID, question)
	return err
}

func messageFields(patch model.MessagePatch) (patchFields, error) {
	var fields patchFields
	if patch.ChannelOrigin != nil {
		fields.add("channel_origin_json", encodeOrigin(patch.ChannelOrigin))
	}
	if patch.RuntimeNotice != nil {
		raw, err := json.Marshal(patch.RuntimeNotice)
		if err != nil {
			return fields, err
		}
		fields.add("runtime_notice", string(raw))
	}
	addOptional(&fields, "author_label", patch.AuthorLabel)
	addOptional(&fields, "content", patch.Content)
	addOptional(&fields, "status", patch.Status)
	if patch.ToolCalls != nil {
		data, err := encodeToolCalls(*patch.ToolCalls)
		if err != nil {
			return fields, err
		}
		fields.add("tool_calls_json", string(data))
	}
	if patch.WorkTrace != nil {
		encoded, err := encodeWorkTrace(*patch.WorkTrace)
		if err != nil {
			return fields, err
		}
		fields.add("work_trace_json", encoded)
	}
	if patch.WorkedMS != nil {
		worked := *patch.WorkedMS
		if worked < 0 {
			worked = 0
		}
		fields.add("worked_ms", worked)
	}
	if patch.Usage != nil {
		usage := *patch.Usage
		if usage == nil {
			usage = map[string]any{}
		}
		data, err := json.Marshal(usage)
		if err != nil {
			return fields, err
		}
		fields.add("usage_json", string(data))
	}
	return fields, nil
}
