package orchestrator

import (
	"sync"
	"testing"
)

func TestEventBusReplayWindow(t *testing.T) {
	var bus EventBus
	first, _, _, cancel := bus.SubscribeAfter("", 0)
	cancel()
	if first.Epoch == "" || first.LatestSeq != 0 || !first.ResyncRequired {
		t.Fatalf("initial hello = %+v", first)
	}
	for i := 1; i <= replayBuffer+2; i++ {
		bus.Publish("update", map[string]any{"index": i})
	}
	for _, tc := range []struct {
		name  string
		epoch string
		after uint64
		count int
		reset bool
	}{
		{"oldest retained", first.Epoch, 2, replayBuffer, false},
		{"latest", first.Epoch, replayBuffer + 2, 0, false},
		{"evicted", first.Epoch, 1, 0, true},
		{"future", first.Epoch, replayBuffer + 3, 0, true},
		{"other epoch", NewEventBus().epoch, replayBuffer + 2, 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			status, missed, _, cancel := bus.SubscribeAfter(tc.epoch, tc.after)
			defer cancel()
			if status.Epoch != first.Epoch || status.LatestSeq != replayBuffer+2 ||
				status.ResyncRequired != tc.reset || status.Replayed != tc.count || len(missed) != tc.count {
				t.Fatalf("hello = %+v, buffered events = %d", status, len(missed))
			}
			for index, event := range missed {
				want := tc.after + uint64(index) + 1
				if event.Epoch != first.Epoch || event.Seq != want || event.Data["index"] != int(want) {
					t.Fatalf("missing event %d: %+v", want, event)
				}
			}
		})
	}
}

func TestEventBusReplayAndLiveWatermark(t *testing.T) {
	bus := NewEventBus()
	var publishers sync.WaitGroup
	const count = 96
	publishers.Go(func() {
		for range count {
			bus.Publish("update", nil)
		}
	})
	status, replay, live, cancel := bus.SubscribeAfter(bus.epoch, 0)
	defer cancel()
	publishers.Wait()
	if status.ResyncRequired || status.Replayed != len(replay) || status.LatestSeq != uint64(len(replay)) {
		t.Fatalf("hello = %+v, replay count = %d", status, len(replay))
	}
	for i, event := range replay {
		if event.Seq != uint64(i+1) {
			t.Fatalf("replay: got seq %d, want %d", event.Seq, i+1)
		}
	}
	for seq := status.LatestSeq + 1; seq <= count; seq++ {
		if event := receive(t, live); event.Seq != seq {
			t.Fatalf("live: got seq %d, want %d", event.Seq, seq)
		}
	}
	select {
	case event := <-live:
		t.Fatalf("unexpected event after final sequence: %+v", event)
	default:
	}
}
