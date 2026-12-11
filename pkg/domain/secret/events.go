package secret

import (
	"fmt"
	"strconv"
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
	// Version is the version of the secret after it was set, or before it
	// was deleted, or 0 if the provider does not track versions.
	Version int `json:"version,omitempty"`
	// Actor is the subject of the user who changed the secret through up.
	// It is empty for changes made in the secret provider itself.
	Actor string `json:"actor,omitempty"`
}

// NewEvent creates the event of a change of a secret: entry is the secret
// after it was set or before it was deleted. The secret provider is the
// source of truth, so the ID is derived from the identity and version that
// the provider reports: up and every replica that notices the change in the
// provider publish the same event, which is only delivered once. Without an
// ID from the provider, the ID is random.
func NewEvent(eventType string, data EventData, entry Entry, occurredAt time.Time) (event.Event, error) {
	subject := data.Service + "/" + data.Environment + "/" + data.Key

	eventID := uuid.NewString()
	if entry.ID != "" {
		eventID = entry.ID + "/" + entry.Key + "@" + strconv.Itoa(entry.Version)
		if eventType == EventDeleted {
			eventID = entry.ID + "/" + entry.Key + ":deleted"
		}
	}

	evt, err := eventbus.New(eventType, EventSource, eventID, subject, occurredAt, data)
	if err != nil {
		return event.Event{}, fmt.Errorf("failed to create secret event: %w", err)
	}

	return evt, nil
}
