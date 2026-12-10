package secret

import (
	"fmt"
	"time"

	"github.com/cloudevents/sdk-go/v2/event"
	"github.com/google/uuid"

	"github.com/nicklasfrahm-dev/platform/pkg/eventbus"
)

const (
	// EventSet is published when a secret was created or updated.
	EventSet = eventbus.TypePrefix + "secret.set.v1"
	// EventDeleted is published when a secret was deleted.
	EventDeleted = eventbus.TypePrefix + "secret.deleted.v1"
	// EventSource is the source of all secret events.
	EventSource = "/api/v1/secrets"
)

// EventTypes are the types of all secret events.
//
//nolint:gochecknoglobals // A fixed list, like the constants it holds.
var EventTypes = []string{EventSet, EventDeleted}

// EventData describes a change of a secret. Events are stored and streamed
// to clients, so they never carry the value of the secret.
type EventData struct {
	Service     string `json:"service"`
	Environment string `json:"environment"`
	Key         string `json:"key"`
	// Actor is the subject of the user who changed the secret.
	Actor string `json:"actor,omitempty"`
}

// NewEvent creates an event of a change of a secret. Every change is a new
// fact, so its ID is random.
func NewEvent(eventType string, data EventData, occurredAt time.Time) (event.Event, error) {
	subject := data.Service + "/" + data.Environment + "/" + data.Key

	evt, err := eventbus.New(eventType, EventSource, uuid.NewString(), subject, occurredAt, data)
	if err != nil {
		return event.Event{}, fmt.Errorf("failed to create secret event: %w", err)
	}

	return evt, nil
}
