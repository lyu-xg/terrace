package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/lyu-xg/terrace/internal/model"
)

const (
	workerReportLimit      = 12_000
	workerReportBodyLimit  = 2_000
	workerReportFieldLimit = 160
	workerReportBatchBytes = 64 * 1024
	workerReportSeparator  = "\n\n---\n\n"
)

// Older worker clients could request direct user escalation.
func normalizeWorkerReport(status, owner string) (string, string) {
	if status == "needs_user" || owner == "user" {
		return "blocked", "coordinator"
	}
	return status, owner
}

func attentionStatus(status string) bool {
	return status == "blocked" || status == "needs_user"
}

func capWorkerReport(content, threadID, messageID string) string {
	if header, body, ok := splitWorkerReport(content); ok {
		count := utf8.RuneCountInString(body)
		if count <= workerReportBodyLimit {
			return content
		}
		preview := truncate(body, workerReportBodyLimit)
		if newline := strings.LastIndexByte(preview, '\n'); newline > 0 {
			preview = strings.TrimSuffix(preview[:newline], "\r")
		}
		separator := "\n\n"
		if strings.HasSuffix(header, "\r") {
			separator = "\n\r\n"
		}
		return header + separator + preview +
			workerReportOmission(count-utf8.RuneCountInString(preview), threadID, messageID)
	}
	count := utf8.RuneCountInString(content)
	if count <= workerReportLimit {
		return content
	}
	kept := workerReportLimit - utf8.RuneCountInString(workerReportOmission(count, threadID, messageID))
	head := kept / 2
	return truncate(content, head) + workerReportOmission(count-kept, threadID, messageID) + tail(content, kept-head)
}

func workerReportOmission(omitted int, threadID, messageID string) string {
	return fmt.Sprintf("\n\n[\u2026 %d chars omitted \u2014 use read_worker_thread(thread_id=%s, message_id=%s, offset=0, max_chars=%d) and follow next_offset while has_more]\n\n",
		omitted, threadID, messageID, workerMaxChars)
}

var workerReportLabels = [][5]string{
	{"Outcome", "Commit", "Verification", "Risks", "Needs from user"},
	{"结果", "提交", "验证", "风险", "需用户决定"},
}

func splitWorkerReport(content string) (header, body string, ok bool) {
	lines := strings.SplitN(content, "\n", 7)
	if len(lines) < 5 || len(lines) == 6 || len(lines) == 7 && strings.TrimSuffix(lines[5], "\r") != "" {
		return "", "", false
	}
	for _, labels := range workerReportLabels {
		valid := true
		for i, label := range labels {
			value, found := strings.CutPrefix(strings.TrimSuffix(lines[i], "\r"), label+" | ")
			if !found || strings.TrimSpace(value) == "" || utf8.RuneCountInString(value) > workerReportFieldLimit ||
				strings.ContainsAny(value, "\r\v\f\u0085\u2028\u2029") {
				valid = false
				break
			}
		}
		if valid {
			header := strings.Join(lines[:5], "\n")
			if len(lines) == 7 {
				body = lines[6]
			}
			return header, body, true
		}
	}
	return "", "", false
}

// reportAsk returns the decision on the last line of a worker report header
// ("Needs from user | ..."), or "" when the reply has no header or asks nothing.
// The header is the five labelled lines that end the reply's first paragraph,
// read by splitWorkerReport. Some runtimes put progress lines above it in that
// paragraph, so those are allowed when every line of the paragraph is plain
// text. Later paragraphs never count.
func reportAsk(content string) string {
	var lines []string
	for rest := strings.TrimSpace(content); rest != ""; {
		line, next, _ := strings.Cut(rest, "\n")
		if strings.TrimSpace(line) == "" {
			break
		}
		if !plainReportLine(line) {
			return ""
		}
		lines = append(lines, line)
		rest = next
	}
	if len(lines) < 5 {
		return ""
	}
	header, _, ok := splitWorkerReport(strings.Join(lines[len(lines)-5:], "\n"))
	if !ok {
		return ""
	}
	_, value, _ := strings.Cut(header[strings.LastIndexByte(header, '\n')+1:], " | ")
	value = unwrapEmphasis(strings.TrimSpace(value))
	if noReportAsk(value) {
		return ""
	}
	return value
}

// plainReportLine reports whether a line stays in a plain paragraph in the
// web transcript (static/app/markdown.js), so a header after it is the reply's
// own. It is stricter than the renderer: any code fence marker, or a quote,
// heading, list item, rule, display math or table separator at the start of
// the line, rejects it. reportAsk in static/app/approvals.js mirrors it.
func plainReportLine(line string) bool {
	if strings.Contains(line, "```") || strings.Contains(line, "~~~") {
		return false
	}
	text := strings.TrimLeft(strings.TrimSuffix(line, "\r"), " \t")
	if text == "" {
		return true
	}
	switch {
	case text[0] == '>' || text[0] == '#':
		return false
	case strings.HasPrefix(text, "$$") || strings.HasPrefix(text, `\[`):
		return false
	case strings.Trim(text, " \t|:-") == "" && strings.Contains(text, "|"):
		return false
	}
	if marker := text[0]; marker == '-' || marker == '*' || marker == '_' {
		// A rule: three or more of one marker, with only spaces or tabs between.
		if strings.Trim(text, string(marker)+" \t") == "" && strings.Count(text, string(marker)) >= 3 {
			return false
		}
	}
	digits := len(text) - len(strings.TrimLeft(text, "0123456789"))
	switch rest := text[digits:]; {
	case digits == 0 && (text[0] == '-' || text[0] == '*' || text[0] == '+') && len(text) > 1 && (text[1] == ' ' || text[1] == '\t'):
		return false
	case digits > 0 && len(rest) > 1 && rest[0] == '.' && (rest[1] == ' ' || rest[1] == '\t'):
		return false
	}
	return true
}

// unwrapEmphasis removes one bold or italic pair that wraps the whole value,
// such as **text** or _text_. Unpaired or inner markers stay.
func unwrapEmphasis(value string) string {
	if value == "" || value[0] != '*' && value[0] != '_' {
		return value
	}
	marker := value[:1]
	lead := len(value) - len(strings.TrimLeft(value, marker))
	trail := len(value) - len(strings.TrimRight(value, marker))
	if lead != trail || lead > 3 || len(value) <= 2*lead {
		return value
	}
	inner := value[lead : len(value)-lead]
	if strings.Contains(inner, marker) || strings.TrimSpace(inner) != inner {
		return value
	}
	return inner
}

func noReportAsk(value string) bool {
	switch strings.ToLower(strings.TrimRight(value, ".。")) {
	case "", "none", "n/a", "无", "没有", "暂无", "-", "--", "—", "–":
		return true
	}
	return false
}

func (o *Orchestrator) signalWorker(ctx context.Context, thread *model.Thread, status, summary, details, kind, owner string) (*model.Thread, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	fresh, err := o.requireThreadLocked(thread.ID)
	if err != nil {
		return nil, err
	}
	state := o.threads[thread.ID]
	if fresh.ProjectID != thread.ProjectID || fresh.Role != "worker" || fresh.Status == "resolved" ||
		state == nil || state.active == nil || state.active.live == nil || state.active.reason != "" ||
		state.settling != nil || o.closed {
		return nil, errors.New("Worker thread has no active turn or is closing")
	}
	turn := state.active
	request := fresh.PendingRequest
	var updated *model.Thread
	if attentionStatus(status) {
		if kind == "authorization" {
			owner = "coordinator"
		}
		// Once a reply is queued, only its own turn may reopen the request.
		// The turn that originally asked the question can still be finishing.
		if request != nil && request.Status == "answering" && (turn.input.requestID != request.ID || turn.requestReopened) {
			return fresh, nil
		}
		// Keep independent channel deliveries isolated. A local follow-up
		// may replace a parent handoff, but cannot finish it by saying done.
		if request != nil && request.Status == "pending" && request.SourceMessageID != turn.live.ID &&
			request.ID != turn.input.dependencyID && (!request.PendingCoordinatorHandoff() ||
			!request.ChannelOrigin.SameRequest(turn.input.origin)) {
			return nil, model.ErrRequestUnavailable
		}
		report := summary + "\n\nRequest kind: " + kind
		if kind == "authorization" {
			report = "Authorization blocker. No approval was granted. " + summary
		}
		if details != "" {
			report += "\n\nDetails:\n" + details
		}
		update, err := o.workerUpdateLocked(fresh, status, report)
		if err != nil {
			return nil, err
		}
		updated, err = o.store.UpsertThreadRequest(model.ThreadRequest{
			ProjectID: fresh.ProjectID, ThreadID: fresh.ID, Kind: kind, Owner: owner,
			Question: summary, SourceMessageID: turn.live.ID, NotifyCoordinator: true,
		}, update)
		if err != nil {
			return nil, err
		}
		if request != nil && request.ID == turn.input.requestID {
			turn.requestReopened = true
		}
	} else {
		if status == "done" && request != nil && request.Owner != "user" && request.Status == "pending" &&
			(request.ID == turn.input.dependencyID || (request.Kind != "authorization" && request.SourceMessageID == turn.live.ID)) {
			if _, err := o.store.FinishPendingRequest(fresh.ID, request.ID, "completed", "running", summary); err != nil {
				return nil, err
			}
		}
		threadStatus := "running"
		if request.NeedsUserInput() {
			threadStatus = "waiting_user"
		}
		patch := model.ThreadPatch{Status: &threadStatus, LastSummary: &summary}
		if turn.detached != nil {
			updated, err = o.updateDetachedReportLocked(thread.ID, turn, patch, status)
		} else {
			updated, err = o.store.UpdateThread(thread.ID, patch)
		}
		if err != nil {
			return nil, err
		}
	}
	if updated == nil {
		return nil, ErrThreadNotFound
	}
	turn.signal = status
	if turn.input.taskAttempt != "" && !attentionStatus(status) {
		// The terminal message transaction owns the stage receipt.
		o.wakeTasks()
	}
	if turn.detached != nil && attentionStatus(status) {
		logTurnError(thread.ID, "persist detached report state", o.saveDetachedStateLocked(turn, state.steers))
	}
	activity := workerActivity(turn.live)
	updated.IsRunning = true
	if tool, ok := activity["current_tool"].(string); ok {
		updated.CurrentTool = &tool
	}
	updated.LivePreview, _ = activity["live_preview"].(string)
	o.publishThread(updated)
	if attentionStatus(status) {
		logTurnError(thread.ID, "deliver worker handoff", o.drainCoordinatorLocked(thread.ProjectID))
	}
	return updated, nil
}

func (o *Orchestrator) workerUpdateLocked(worker *model.Thread, status, report string) (model.PendingCoordinatorUpdate, error) {
	return o.workerUpdateForOrigin(worker, status, report, o.activeDeliveryLocked(worker.ID), o.activeCauseLocked(worker.ID))
}
func (o *Orchestrator) workerUpdateForOrigin(worker *model.Thread, status, report string, origin *model.ChannelOrigin, cause *model.RoutingCause) (model.PendingCoordinatorUpdate, error) {
	titled := *worker
	titled.Title = truncate(worker.Title, 200)
	branch := worker.BranchName
	if branch == "" {
		branch = "shared"
	}
	header := "[Worker Update]"
	ref := threadLink(titled)
	if o.promptConfig.HeadlessPersona {
		header = "[Background Task Update]"
		title := singleLine(titled.Title)
		if title == "" {
			title = titled.ID
		}
		ref = fmt.Sprintf("%s (`%s`)", title, titled.ID)
	}
	body := fmt.Sprintf("%s %s\n- Status: **%s**\n- Branch: `%s`\n- Report:\n%s",
		header, ref, status, branch, report)
	payload, err := json.Marshal(model.WorkerUpdatePayload{Origin: origin, Cause: cause, Body: body, WorkerTitle: titled.Title})
	return model.PendingCoordinatorUpdate{
		ProjectID: worker.ProjectID, WorkerThreadID: worker.ID, PayloadJSON: string(payload),
	}, err
}

func (o *Orchestrator) drainCoordinatorLocked(projectID string) error {
	if o.closed || o.deletingProjects[projectID] {
		return nil
	}
	return o.deliverCoordinatorReportsLocked(projectID, false)
}

func (o *Orchestrator) deliverCoordinatorReportsLocked(projectID string, replay bool) error {
	targets, err := o.store.ListCoordinatorUpdateTargets(projectID)
	if err != nil {
		return err
	}
	var deliveryErr error
	for _, id := range targets {
		// A single failed recipient must not prevent other Coordinators from receiving reports.
		if err := o.deliverCoordinatorReportLocked(id, replay); err != nil && !errors.Is(err, ErrGuardPaused) && !errors.Is(err, ErrDriverUnavailable) {
			deliveryErr = errors.Join(deliveryErr, fmt.Errorf("deliver reports to %s: %w", id, err))
		}
	}
	return deliveryErr
}

func (o *Orchestrator) deliverCoordinatorReportLocked(id string, replay bool) error {
	// Only a serving process can reattach detached supervisors.
	if o.closed || o.serverOwned[id] {
		return nil
	}
	coord, err := o.store.GetThread(id)
	if err != nil || coord == nil || o.deletingProjects[coord.ProjectID] || coord.PendingRequest != nil {
		return err
	}
	state := o.stateLocked(id)
	defer o.pruneLocked(id, state)
	if state.active != nil || state.paused || state.settling != nil {
		return nil
	}
	if replay {
		// Restore queued work ahead of a persisted worker report.
		_, err := o.startNextLocked(coord, state, nil)
		return err
	}
	item, err := o.store.PeekNextQueuedTurn(id)
	if err != nil || item != nil {
		return err
	}
	return o.flushWorkerUpdatesLocked(coord, state)
}

func (o *Orchestrator) flushWorkerUpdatesLocked(thread *model.Thread, state *threadState) error {
	rows, err := o.store.ListCoordinatorUpdates(thread.ID)
	if err != nil || len(rows) == 0 {
		return err
	}
	var bodies, titles, ids []string
	seen := make(map[string]bool)
	byteCount := 0
	var origin *model.ChannelOrigin
	var cause *model.RoutingCause
	delivery := rows[0].DeliveryMessageID
	for _, row := range rows {
		if row.DeliveryMessageID != delivery {
			break
		}
		var update model.WorkerUpdatePayload
		if err := json.Unmarshal([]byte(row.PayloadJSON), &update); err != nil {
			return fmt.Errorf("decode Coordinator update %s: %w", row.ID, err)
		}
		if len(ids) == 0 {
			origin, cause = update.Origin, update.Cause
		} else {
			// Pre-upgrade updates already recorded together must be acked
			// together. Their unprovable cause stays frozen.
			legacyClaim := delivery != "" && cause == nil && update.Cause == nil
			if !origin.SameRequest(update.Origin) || (!legacyClaim && !cause.SameCause(update.Cause)) {
				break
			}
		}
		if row.RequestID != "" {
			update.Body = "[Handoff " + row.RequestID + "]\n" + update.Body
		}
		byteCount += len(workerReportSeparator) + len(update.Body)
		if delivery == "" && len(ids) > 0 && byteCount > workerReportBatchBytes {
			break
		}
		ids = append(ids, row.ID)
		bodies = append(bodies, update.Body)
		if !seen[row.WorkerThreadID] {
			titles = append(titles, update.WorkerTitle)
			seen[row.WorkerThreadID] = true
		}
	}
	label := "Worker: " + titles[0]
	if len(ids) > 1 {
		workers := strings.Join(titles[:min(len(titles), 4)], ", ")
		if extra := len(titles) - 4; extra > 0 {
			workers += fmt.Sprintf(" (+%d more)", extra)
		}
		label = fmt.Sprintf("%d Worker Updates: %s", len(ids), workers)
	}
	return o.startLocked(thread, state, turnInput{
		origin: origin, cause: cause, senderRole: "worker_report", prompt: strings.Join(bodies, workerReportSeparator),
		authorLabel: label, updateIDs: ids, preRecorded: delivery != "",
	})
}

func (o *Orchestrator) replayHandoffsLocked() error {
	projects, err := o.store.ListProjects()
	if err != nil {
		return err
	}
	for _, project := range projects {
		threads, err := o.store.ListThreads(project.ID)
		if err != nil {
			return err
		}
		for _, thread := range threads {
			if err := o.replayChannelHeadLocked(&thread); err != nil && !errors.Is(err, ErrDriverUnavailable) {
				return err
			}
			if o.serverOwned[thread.ID] || thread.PendingRequest == nil || thread.PendingRequest.Status != "answering" {
				continue
			}
			state := o.stateLocked(thread.ID)
			if state.active == nil && !state.paused {
				_, err := o.startNextLocked(&thread, state, nil)
				if err != nil && !errors.Is(err, ErrDriverUnavailable) {
					return err
				}
			}
			o.pruneLocked(thread.ID, state)
		}
		if err := o.recoverComparisonsLocked(project.ID); err != nil {
			return err
		}
		if err := o.deliverCoordinatorReportsLocked(project.ID, true); err != nil {
			return err
		}
	}
	return nil
}
