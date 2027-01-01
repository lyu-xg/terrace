package orchestrator

import (
	"maps"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/lyu-xg/terrace/internal/model"
)

// steerMark records the live row at the point the driver reported that the
// CLI accepted a native steer. Output after it belongs below the steer, even
// when it arrives before the orchestrator records the steer.
type steerMark struct {
	Clock        model.WorkClock
	Content      string
	Calls, Trace int
	At           time.Time
}

func markLive(live *model.Message, at time.Time) *steerMark {
	return &steerMark{Clock: live.WorkClock, Content: live.Content, Calls: len(live.ToolCalls), Trace: len(live.WorkTrace), At: at}
}

// steerSplit closes the live assistant row at the mark, or at the current
// output without one. Finished output before the mark moves to a row in the
// live row's place. Tool calls still running stay with the live row, which
// continues after the steer. It also returns the text a driver may repeat
// from before the mark.
func steerSplit(live *model.Message, mark *steerMark, keepEmpty bool) (*model.SteerSplit, string) {
	if mark == nil {
		mark = markLive(live, time.Now())
	}
	calls := live.ToolCalls
	markedCalls := min(mark.Calls, len(calls))
	running := map[string]bool{}
	var doneCalls, keptCalls []model.ToolCall
	for _, call := range calls[:markedCalls] {
		if call.Status == "running" {
			running[call.ID] = true
			keptCalls = append(keptCalls, call)
		} else {
			doneCalls = append(doneCalls, call)
		}
	}
	keptCalls = append(keptCalls, calls[markedCalls:]...)
	trace := live.WorkTrace
	markedTrace := min(mark.Trace, len(trace))
	var doneTrace, keptTrace []model.WorkTraceItem
	for _, item := range trace[:markedTrace] {
		if item.Kind == "tool" && running[item.ToolID] {
			keptTrace = append(keptTrace, item)
		} else {
			doneTrace = append(doneTrace, item)
		}
	}
	keptTrace = append(keptTrace, trace[markedTrace:]...)

	remaining := cloneMessage(*live)
	if strings.HasPrefix(live.Content, mark.Content) {
		remaining.Content = strings.TrimLeftFunc(live.Content[len(mark.Content):], unicode.IsSpace)
	} else {
		// A replacement after the mark may still repeat the earlier text.
		remaining.Content = trimTranscriptPrefix(live.Content, []string{mark.Content})
	}
	remaining.CreatedAt, remaining.WorkedMS = "", 0
	// A wake or another sleep can arrive between acknowledgement and the split.
	remaining.WaitedMS = max(0, live.WaitedMS-mark.Clock.WaitedMS)
	if mark.Clock.WaitStartedMS != 0 {
		if remaining.WaitStartedMS == mark.Clock.WaitStartedMS {
			remaining.WaitStartedMS = mark.At.UnixMilli()
		} else {
			remaining.WaitedMS = max(0, remaining.WaitedMS-(mark.At.UnixMilli()-mark.Clock.WaitStartedMS))
		}
	}
	remaining.ToolCalls = cloneTools(keptCalls)
	if remaining.ToolCalls == nil {
		remaining.ToolCalls = []model.ToolCall{}
	}
	remaining.ToolCallsCount = len(remaining.ToolCalls)
	remaining.WorkTrace = cloneWorkTrace(keptTrace)
	if remaining.Usage == nil {
		remaining.Usage = map[string]any{}
	}
	split := &model.SteerSplit{LiveID: live.ID, Live: remaining}
	content := strings.TrimRightFunc(mark.Content, unicode.IsSpace)
	if !keepEmpty && strings.TrimSpace(content) == "" && len(doneCalls) == 0 && len(doneTrace) == 0 {
		return split, mark.Content
	}
	// Usage stays with the live row so the ledger counts the turn once.
	before := model.Message{
		ThreadID: live.ThreadID, Role: "assistant", AuthorLabel: live.AuthorLabel, Status: "done",
		PeerOrigin: live.PeerOrigin, Cause: live.Cause, Content: content,
		ToolCalls: cloneTools(doneCalls), WorkTrace: cloneWorkTrace(doneTrace), Usage: map[string]any{},
	}
	if startedAt, err := parseMessageTime(live.CreatedAt); err == nil && mark.At.After(startedAt) {
		before.WorkedMS = activeWorkMS(startedAt, mark.At, mark.Clock)
	}
	split.Before = &before
	return split, mark.Content
}

func (turn *activeTurn) splitSteer(driver string, live *model.Message, mark *steerMark, origin *model.ChannelOrigin, cause *model.RoutingCause) (*model.SteerSplit, string) {
	split, streamed := steerSplit(live, mark, origin.FromChat())
	if origin.FromChat() {
		before := split.Before
		before.ChannelOrigin = turn.input.origin.Inherit()
		switch {
		case !turn.input.origin.FromChat():
			before.ChannelOrigin.Outbound = suppressedReply("internal_turn")
		case turn.noReply:
			before.ChannelOrigin.Outbound = suppressedReply("channel_no_reply")
		case turn.channelSent:
			before.ChannelOrigin.Outbound = suppressedReply("channel_send")
		case before.Content == "":
			before.ChannelOrigin.Outbound = suppressedReply("empty")
		case driver == "agy":
			// ACP step boundaries are not final replies. Keep the text
			// local and carry both triggers to the final channel delivery.
			before.ChannelOrigin.Outbound = suppressedReply("interrupted")
		default:
			split.ChannelFinish = &model.ChannelFinish{Kind: "reply", Content: before.Content}
		}
		split.Live.ChannelOrigin, split.Live.Cause = origin.Inherit(), cause
	}
	return split, streamed
}

// A split strips Source from the live delivery. Keep the trigger IDs until
// the turn replies, without copying sender or quote data into assistant rows.
func (turn *activeTurn) pendingMessageIDs(split *model.SteerSplit, next *model.ChannelOrigin) []string {
	ids := turn.steeredMessageIDs
	if origin := turn.input.origin; len(ids) == 0 && origin.FromChat() {
		ids = origin.Source.MessageIDs
	}
	if split.ChannelFinish != nil {
		ids = nil
	}
	return slices.Concat(ids, next.Source.MessageIDs)
}

// A failed checkpoint must leave the active turn and its prior snapshot intact.
func (turn *activeTurn) splitRequestAnchors(split *model.SteerSplit) map[string]string {
	if len(split.RequestIDs) == 0 {
		return turn.requestAnchors
	}
	anchors := make(map[string]string, len(turn.requestAnchors)+len(split.RequestIDs))
	maps.Copy(anchors, turn.requestAnchors)
	for _, id := range split.RequestIDs {
		anchors[id] = split.Before.ID
	}
	return anchors
}

// applySteerSplitLocked points the turn at its moved live row and tells
// viewers to place the finished part before the input and the live row after.
// It reports whether the store moved the live row.
func (o *Orchestrator) applySteerSplitLocked(thread model.Thread, turn *activeTurn, split *model.SteerSplit, input *model.Message) bool {
	if !split.Applied() {
		return false
	}
	live := cloneMessage(split.Live)
	turn.live = &live
	if input != nil && input.ChannelOrigin.FromChat() {
		turn.steeredMessageIDs = turn.pendingMessageIDs(split, input.ChannelOrigin)
		// The assistant row carries only the destination. The active input
		// must retain its source so the new segment can reply automatically.
		// A human steer can also replace an internal decision turn.
		turn.input.senderRole = input.Role
		turn.input.origin, turn.input.cause = input.ChannelOrigin, live.Cause
		turn.noReply, turn.channelSent = false, false
	}
	payload := map[string]any{
		"project_id": thread.ProjectID, "thread_id": thread.ID, "message": cloneMessage(live),
	}
	if split.Before != nil {
		payload["before"] = cloneMessage(*split.Before)
	}
	if len(split.RequestIDs) != 0 {
		payload["request_ids"] = split.RequestIDs
		if turn.detached != nil {
			turn.requestAnchors = turn.detached.snapshot.RequestAnchors
		} else {
			turn.requestAnchors = turn.splitRequestAnchors(split)
		}
	}
	if input != nil {
		payload["after_id"] = input.ID
	}
	o.bus.Publish("message.split", payload)
	return true
}

// trimTranscriptPrefix drops output a driver repeats from before earlier
// splits, so the live row does not duplicate rows that already hold it.
// Segments are matched in order, ignoring the whitespace drivers put between
// messages; trimming stops at the first segment the text does not repeat.
func trimTranscriptPrefix(text string, segments []string) string {
	rest, trimmed := text, false
	for _, segment := range segments {
		segment = strings.TrimSpace(segment)
		if segment == "" {
			continue
		}
		next := strings.TrimLeftFunc(rest, unicode.IsSpace)
		if !strings.HasPrefix(next, segment) {
			break
		}
		rest, trimmed = next[len(segment):], true
	}
	if !trimmed {
		return text
	}
	return strings.TrimLeftFunc(rest, unicode.IsSpace)
}
