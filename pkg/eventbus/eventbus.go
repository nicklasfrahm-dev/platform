// Package eventbus distributes CloudEvents between the replicas of up and to
// clients of its API. Events are persisted, so that replicas catch up after a
// reconnect, and identified by their source and ID, so that the same fact can
// be published by multiple producers, such as a webhook and a poll, and is
// delivered only once.
//
// Subscriptions are delivered either to every replica (Broadcast), such as to
// invalidate in-memory state, or to exactly one replica per event
// (Exclusive), such as to open a pull request. The event types and their
// payloads are described by the AsyncAPI document served at
// /api/v1/asyncapi.yaml.
package eventbus

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/cloudevents/sdk-go/v2/event"
)

// TypePrefix is the prefix of the types of all events published by up.
const TypePrefix = "dev.nicklasfrahm.up."

// ErrInvalidEvent is returned if an event violates the CloudEvents
// specification.
var ErrInvalidEvent = errors.New("invalid event")

// Publisher publishes events.
type Publisher interface {
	// Publish stores and distributes events. Events whose source and ID
	// have been published before are ignored.
	Publish(ctx context.Context, events ...event.Event) error
}

// Handler handles an event. Errors of exclusive subscriptions cause the event
// to be retried.
type Handler func(ctx context.Context, evt event.Event) error

// Delivery controls which replicas a subscription is delivered to.
type Delivery int

const (
	// Broadcast delivers every event to every replica.
	Broadcast Delivery = iota
	// Exclusive delivers every event to a single replica, which claims it.
	// Failed or abandoned events are retried by another sweep.
	Exclusive
)

// String implements fmt.Stringer.
func (d Delivery) String() string {
	if d == Exclusive {
		return "exclusive"
	}

	return "broadcast"
}

// Subscription registers a handler for events of the given types.
type Subscription struct {
	// Name identifies the subscription. Exclusive subscriptions with the same
	// name on different replicas compete for the same events.
	Name string
	// Types are the event types to handle. Without types, all events are
	// handled.
	Types []string
	// Delivery controls which replicas handle an event.
	Delivery Delivery
	// Handler handles the events.
	Handler Handler
}

// matches reports whether the subscription handles events of type t.
func (s Subscription) matches(t string) bool {
	return len(s.Types) == 0 || slices.Contains(s.Types, t)
}

// Envelope is a stored event with its position in the log.
type Envelope struct {
	// Sequence is the position of the event in the log. It increases with
	// every stored event, but events may become visible out of order.
	Sequence int64
	Event    event.Event
}

// New creates a JSON event and validates it. The ID must be unique within
// source and should be derived from the fact the event describes, so that
// publishing the same fact twice yields the same ID.
func New(eventType, source, id, subject string, occurredAt time.Time, data any) (event.Event, error) {
	evt := event.New()
	evt.SetType(eventType)
	evt.SetSource(source)
	evt.SetID(id)
	evt.SetTime(occurredAt)

	if subject != "" {
		evt.SetSubject(subject)
	}

	err := evt.SetData(event.ApplicationJSON, data)
	if err != nil {
		return event.Event{}, fmt.Errorf("%w: failed to encode data: %w", ErrInvalidEvent, err)
	}

	err = evt.Validate()
	if err != nil {
		return event.Event{}, fmt.Errorf("%w: %w", ErrInvalidEvent, err)
	}

	return evt, nil
}

// HasPrefix reports whether the type of evt starts with any of the
// prefixes. Without prefixes, all events match.
func HasPrefix(evt event.Event, prefixes ...string) bool {
	if len(prefixes) == 0 {
		return true
	}

	for _, prefix := range prefixes {
		if strings.HasPrefix(evt.Type(), prefix) {
			return true
		}
	}

	return false
}
