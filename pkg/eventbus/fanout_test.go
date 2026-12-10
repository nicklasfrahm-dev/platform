package eventbus_test

import (
	"testing"

	"github.com/nicklasfrahm-dev/platform/pkg/eventbus"
)

func TestFanoutDelivers(t *testing.T) {
	t.Parallel()

	fan := eventbus.NewFanout()
	first, stopFirst := fan.Subscribe()
	second, stopSecond := fan.Subscribe()

	defer stopFirst()
	defer stopSecond()

	fan.Publish(eventbus.Envelope{Sequence: 1})

	for _, watcher := range []<-chan eventbus.Envelope{first, second} {
		if got := <-watcher; got.Sequence != 1 {
			t.Fatalf("got sequence %d, want 1", got.Sequence)
		}
	}
}

func TestFanoutClosesSlowWatchers(t *testing.T) {
	t.Parallel()

	fan := eventbus.NewFanout()
	watcher, stop := fan.Subscribe()

	for sequence := range int64(eventbus.WatchBuffer + 1) {
		fan.Publish(eventbus.Envelope{Sequence: sequence})
	}

	count := 0
	for range watcher {
		count++
	}

	if count != eventbus.WatchBuffer {
		t.Fatalf("got %d events before the watch closed, want %d", count, eventbus.WatchBuffer)
	}

	// Stopping a closed watch must not close it again.
	stop()
}

func TestFanoutClose(t *testing.T) {
	t.Parallel()

	fan := eventbus.NewFanout()
	watcher, stop := fan.Subscribe()

	fan.Close()
	stop()

	if _, ok := <-watcher; ok {
		t.Fatal("got an event, want the watch to be closed")
	}

	late, _ := fan.Subscribe()
	if _, ok := <-late; ok {
		t.Fatal("got an event, want watches after closing to be closed")
	}
}
