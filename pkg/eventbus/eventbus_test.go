package eventbus_test

import (
	"errors"
	"testing"
	"time"

	"github.com/nicklasfrahm-dev/platform/pkg/eventbus"
)

const (
	typeA = eventbus.TypePrefix + "a.happened.v1"
	typeB = eventbus.TypePrefix + "b.happened.v1"
	// testSource is the source of the events of the tests.
	testSource = "/test"
)

func TestNew(t *testing.T) {
	t.Parallel()

	occurredAt := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

	evt, err := eventbus.New(typeA, testSource, "1", "subject", occurredAt, map[string]string{"key": "value"})
	if err != nil {
		t.Fatal(err)
	}

	attributes := map[string][2]string{
		"specversion":     {evt.SpecVersion(), "1.0"},
		"type":            {evt.Type(), typeA},
		"source":          {evt.Source(), testSource},
		"id":              {evt.ID(), "1"},
		"subject":         {evt.Subject(), "subject"},
		"time":            {evt.Time().String(), occurredAt.String()},
		"datacontenttype": {evt.DataContentType(), "application/json"},
	}

	for name, values := range attributes {
		if values[0] != values[1] {
			t.Errorf("got %s %q, want %q", name, values[0], values[1])
		}
	}

	var data map[string]string

	err = evt.DataAs(&data)
	if err != nil || data["key"] != "value" {
		t.Fatalf("got data %v, %v", data, err)
	}
}

func TestNewInvalid(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name, eventType, source, id string
	}{
		{name: "missing type", source: testSource, id: "1"},
		{name: "missing source", eventType: typeA, id: "1"},
		{name: "missing id", eventType: typeA, source: testSource},
	}

	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			_, err := eventbus.New(testCase.eventType, testCase.source, testCase.id, "", time.Now(), nil)
			if !errors.Is(err, eventbus.ErrInvalidEvent) {
				t.Fatalf("got error %v, want %v", err, eventbus.ErrInvalidEvent)
			}
		})
	}
}

func TestHasPrefix(t *testing.T) {
	t.Parallel()

	evt := newEvent(t, typeA, "1")

	tests := []struct {
		prefixes []string
		want     bool
	}{
		{prefixes: nil, want: true},
		{prefixes: []string{eventbus.TypePrefix + "a."}, want: true},
		{prefixes: []string{eventbus.TypePrefix + "b.", eventbus.TypePrefix + "a."}, want: true},
		{prefixes: []string{eventbus.TypePrefix + "b."}, want: false},
	}

	for _, testCase := range tests {
		if got := eventbus.HasPrefix(evt, testCase.prefixes...); got != testCase.want {
			t.Errorf("HasPrefix(%v) = %v, want %v", testCase.prefixes, got, testCase.want)
		}
	}
}
