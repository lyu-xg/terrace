package orchestrator

import (
	"crypto/rand"
	"strings"
	"sync"

	"github.com/lyu-xg/terrace/internal/model"
)

const subscriberBuffer = 256
const replayBuffer = 512

// EventBus fans out events to WebSocket subscriptions. Its zero value is ready to use.
type EventBus struct {
	chat        bool
	mu          sync.Mutex
	subscribers map[chan model.Event]struct{}
	epoch       string
	seq         uint64
	recent      [replayBuffer]model.Event
}

var _ model.EventPublisher = (*EventBus)(nil)

func NewEventBus() *EventBus {
	return &EventBus{epoch: rand.Text()}
}

// Subscribe registers a buffered subscription. The returned cancel function can
// be called more than once and closes the channel if it is still subscribed.
func (b *EventBus) Subscribe() (<-chan model.Event, func()) {
	_, _, ch, cancel := b.SubscribeAfter("", 0)
	return ch, cancel
}

type ReplayStatus struct {
	Epoch          string `json:"epoch"`
	LatestSeq      uint64 `json:"latest_seq"`
	Replayed       int    `json:"replayed"`
	ResyncRequired bool   `json:"resync_required"`
}

// SubscribeAfter captures the replay watermark and registers for the next live
// event under the same lock. The returned replay and live channel never overlap.
func (b *EventBus) SubscribeAfter(epoch string, afterSeq uint64) (ReplayStatus, []model.Event, <-chan model.Event, func()) {
	b.mu.Lock()
	b.ensureEpoch()
	status := ReplayStatus{Epoch: b.epoch, LatestSeq: b.seq, ResyncRequired: true}
	var replay []model.Event
	if epoch == b.epoch && afterSeq <= b.seq && b.seq-afterSeq <= replayBuffer {
		status.ResyncRequired = false
		status.Replayed = int(b.seq - afterSeq)
		replay = make([]model.Event, status.Replayed)
		for i := range replay {
			replay[i] = b.recent[(afterSeq+uint64(i))%replayBuffer]
		}
	}
	ch := make(chan model.Event, subscriberBuffer)
	if b.subscribers == nil {
		b.subscribers = make(map[chan model.Event]struct{})
	}
	b.subscribers[ch] = struct{}{}
	b.mu.Unlock()

	return status, replay, ch, func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		if _, subscribed := b.subscribers[ch]; subscribed {
			delete(b.subscribers, ch)
			close(ch)
		}
	}
}

func (b *EventBus) ensureEpoch() {
	if b.epoch == "" {
		b.epoch = rand.Text()
	}
}

// Publish sends the event without waiting for subscribers. Event data should be
// treated as immutable after publication.
func (b *EventBus) Publish(eventType string, payload map[string]any) {
	id, _ := payload["thread_id"].(string)
	isChat := payload["kind"] == "chat" || payload["project_id"] == model.ChatProjectID || strings.HasPrefix(id, "chat_") || strings.HasPrefix(eventType, "chat.")
	if b.chat != isChat || model.IsHeartbeatThread(id) {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.ensureEpoch()
	b.seq++
	event := model.Event{Type: eventType, Data: payload, Epoch: b.epoch, Seq: b.seq}
	b.recent[(b.seq-1)%replayBuffer] = event
	for ch := range b.subscribers {
		select {
		case ch <- event:
		default:
			delete(b.subscribers, ch)
			closeOverflow(ch)
		}
	}
}

// A buffered channel otherwise yields stale events before surfacing its close.
// Discard them so the subscriber can promptly reconnect from its last event.
func closeOverflow(ch chan model.Event) {
	for {
		select {
		case <-ch:
		default:
			close(ch)
			return
		}
	}
}
