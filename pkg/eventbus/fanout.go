package eventbus

import "sync"

// watchBuffer is the number of events a watcher buffers before it is
// considered to have fallen behind.
const watchBuffer = 64

// fanout delivers every event to all watchers. Unlike pubsub.Broker, it
// never skips events: a watcher that falls behind is closed instead, so that
// it can resume from the last event it received.
type fanout struct {
	mu     sync.Mutex
	subs   map[chan Envelope]struct{}
	closed bool
}

func newFanout() *fanout {
	return &fanout{subs: make(map[chan Envelope]struct{})}
}

// subscribe registers a watcher. The returned function ends the watch and
// may be called multiple times.
func (f *fanout) subscribe() (<-chan Envelope, func()) {
	watcher := make(chan Envelope, watchBuffer)

	f.mu.Lock()
	defer f.mu.Unlock()

	if f.closed {
		close(watcher)

		return watcher, func() {}
	}

	f.subs[watcher] = struct{}{}

	return watcher, func() { f.remove(watcher) }
}

// publish delivers envelope to all watchers without blocking.
func (f *fanout) publish(envelope Envelope) {
	f.mu.Lock()
	defer f.mu.Unlock()

	for watcher := range f.subs {
		select {
		case watcher <- envelope:
		default:
			delete(f.subs, watcher)
			close(watcher)
		}
	}
}

// close ends all watches and rejects new ones.
func (f *fanout) close() {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.closed = true

	for watcher := range f.subs {
		delete(f.subs, watcher)
		close(watcher)
	}
}

func (f *fanout) remove(watcher chan Envelope) {
	f.mu.Lock()
	defer f.mu.Unlock()

	if _, ok := f.subs[watcher]; ok {
		delete(f.subs, watcher)
		close(watcher)
	}
}
