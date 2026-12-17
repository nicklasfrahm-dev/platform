package github

import (
	"context"
	"log/slog"
)

// NewWithTokens creates a store that authenticates to the GitHub API with
// tokens instead of a GitHub App.
func NewWithTokens(cfg Config, tokens interface {
	Token(ctx context.Context) (string, error)
},
) (*Store, error) {
	store, err := New(cfg, slog.New(slog.DiscardHandler))
	if err != nil {
		return nil, err
	}

	store.tokens = tokens

	return store, nil
}

// LoadConfig reads the configuration of the store via getenv.
var LoadConfig = loadConfig //nolint:gochecknoglobals // Exported for tests.
