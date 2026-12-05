package pubsub_test

import (
	"testing"

	"github.com/nicklasfrahm-dev/platform/pkg/pubsub"
)

func TestBrokerKeepsLatestValue(t *testing.T) {
	t.Parallel()

	broker := pubsub.NewBroker[int]()

	values, unsubscribe := broker.Subscribe()
	defer unsubscribe()

	broker.Publish(1)
	broker.Publish(2)

	if got := <-values; got != 2 {
		t.Fatalf("got %d, want the latest value 2", got)
	}

	unsubscribe()
	broker.Publish(3)

	select {
	case got := <-values:
		t.Fatalf("got %d after unsubscribing", got)
	default:
	}
}
