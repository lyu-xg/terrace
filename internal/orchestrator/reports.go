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

type workerUpdate struct {
	Body        string
	WorkerTitle string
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
	return fmt.Sprintf("\n\n[\u2026 %d chars omitted \u2014 use read_worker_thread(%s, message_id=%s, full_content=true) for the full text]\n\n",
		omitted, threadID, messageID)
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
		// Once a reply is queued, only its own turn may reopen the request.
		// The turn that originally asked the question can still be finishing.
		if request != nil && request.Status == "answering" && (turn.input.requestID != request.ID || turn.requestReopened) {
			return fresh, nil
		}
		report := summary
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
		if status == "done" && request != nil && request.Owner != "user" && request.Status == "pending" {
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
	activity := ""
	threads, err := o.store.ListThreads(worker.ProjectID)
	if err != nil {
		logTurnError(worker.ID, "read other worker activity for Coordinator report", err)
	} else {
		running := 0
		for _, thread := range threads {
			if thread.Role == "worker" && thread.ID != worker.ID {
				if state := o.threads[thread.ID]; state != nil && state.active != nil && state.active.live != nil {
					running++
				}
			}
		}
		activity = fmt.Sprintf(" (%d other worker(s) still running)", running)
	}
	titled := *worker
	titled.Title = truncate(worker.Title, 200)
	branch := worker.BranchName
	if branch == "" {
		branch = "shared"
	}
	ref := threadLink(titled)
	if o.promptConfig.HeadlessPersona {
		title := singleLine(titled.Title)
		if title == "" {
			title = titled.ID
		}
		ref = fmt.Sprintf("%s (`%s`)", title, titled.ID)
	}
	body := fmt.Sprintf("[Worker Update] %s\n- Status: **%s**%s\n- Branch: `%s`\n- Report:\n%s",
		ref, status, activity, branch, report)
	payload, err := json.Marshal(workerUpdate{Body: body, WorkerTitle: titled.Title})
	return model.PendingCoordinatorUpdate{
		ProjectID: worker.ProjectID, WorkerThreadID: worker.ID, PayloadJSON: string(payload),
	}, err
}

func (o *Orchestrator) drainCoordinatorLocked(projectID string) error {
	if o.closed || o.deletingProjects[projectID] {
		return nil
	}
	coord, err := o.store.GetCoordinatorThread(projectID)
	if err != nil || coord == nil {
		return err
	}
	state := o.stateLocked(coord.ID)
	if state.active != nil || state.paused || state.settling != nil || coord.PendingRequest != nil {
		return nil
	}
	defer o.pruneLocked(coord.ID, state)
	item, err := o.store.PeekNextQueuedTurn(coord.ID)
	if err != nil || item != nil {
		return err
	}
	return o.flushWorkerUpdatesLocked(coord, state)
}

func (o *Orchestrator) flushWorkerUpdatesLocked(thread *model.Thread, state *threadState) error {
	rows, err := o.store.ListCoordinatorUpdates(thread.ProjectID)
	if err != nil || len(rows) == 0 {
		return err
	}
	var bodies, titles, ids []string
	seen := make(map[string]bool)
	byteCount := 0
	delivery := rows[0].DeliveryMessageID
	for _, row := range rows {
		if row.DeliveryMessageID != delivery {
			break
		}
		var update workerUpdate
		if err := json.Unmarshal([]byte(row.PayloadJSON), &update); err != nil {
			return fmt.Errorf("decode Coordinator update %s: %w", row.ID, err)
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
		senderRole: "worker_report", prompt: strings.Join(bodies, workerReportSeparator),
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
			if thread.PendingRequest == nil || thread.PendingRequest.Status != "answering" {
				continue
			}
			state := o.stateLocked(thread.ID)
			if state.active == nil && !state.paused {
				_, err := o.startNextLocked(&thread, state, "")
				if err != nil {
					return err
				}
			}
			o.pruneLocked(thread.ID, state)
		}
		coord, err := o.store.GetCoordinatorThread(project.ID)
		if err != nil {
			return err
		}
		updates, err := o.store.ListCoordinatorUpdates(project.ID)
		if err != nil {
			return err
		}
		if coord != nil && len(updates) != 0 {
			state := o.stateLocked(coord.ID)
			if state.active == nil && !state.paused {
				// A previously queued direct user turn still takes priority.
				if _, err := o.startNextLocked(coord, state, ""); err != nil {
					return err
				}
			}
			o.pruneLocked(coord.ID, state)
		}
	}
	return nil
}
