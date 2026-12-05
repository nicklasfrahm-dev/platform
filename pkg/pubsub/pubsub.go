// Package pubsub provides an in-process, fan-out publish/subscribe broker.
package pubsub

import "sync"

// Broker fans out published values to all current subscribers. Each
// subscriber only ever holds the latest value: a slow subscriber skips
// intermediate values instead of blocking the publisher.
type Broker[T any] struct {
	mu   sync.Mutex
	subs map[chan T]struct{}
}

// NewBroker creates a broker without subscribers.
func NewBroker[T any]() *Broker[T] {
	return &Broker[T]{subs: make(map[chan T]struct{})}
}

// Subscribe registers a new subscriber. The returned function removes the
// subscription and must be called once the subscriber is done.
func (b *Broker[T]) Subscribe() (<-chan T, func()) {
	subscriber := make(chan T, 1)

	b.mu.Lock()
	b.subs[subscriber] = struct{}{}
	b.mu.Unlock()

	var once sync.Once

	return subscriber, func() {
		once.Do(func() {
			b.mu.Lock()
			delete(b.subs, subscriber)
			b.mu.Unlock()
		})
	}
}

// Publish delivers value to all subscribers without blocking.
func (b *Broker[T]) Publish(value T) {
	b.mu.Lock()
	defer b.mu.Unlock()

	for subscriber := range b.subs {
		// Drop a pending value the subscriber has not consumed yet so that
		// it always observes the latest one.
		select {
		case <-subscriber:
		default:
		}

		select {
		case subscriber <- value:
		default:
		}
	}
}
