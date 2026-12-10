package eventbus

// WatchBuffer exposes watchBuffer to tests.
const WatchBuffer = watchBuffer

// Fanout exposes fanout to tests.
type Fanout struct {
	fanout *fanout
}

// NewFanout exposes newFanout to tests.
func NewFanout() Fanout {
	return Fanout{fanout: newFanout()}
}

// Subscribe exposes fanout.subscribe to tests.
func (f Fanout) Subscribe() (<-chan Envelope, func()) {
	return f.fanout.subscribe()
}

// Publish exposes fanout.publish to tests.
func (f Fanout) Publish(envelope Envelope) {
	f.fanout.publish(envelope)
}

// Close exposes fanout.close to tests.
func (f Fanout) Close() {
	f.fanout.close()
}
