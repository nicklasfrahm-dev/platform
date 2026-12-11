// Package api embeds the OpenAPI specification of the up API. Every operation
// is tagged with the domain that serves it, which generates the operations of
// its tag from the specification.
package api

import (
	"context"
	_ "embed"
	"fmt"

	"github.com/getkin/kin-openapi/openapi3"
)

// specification is the OpenAPI specification of the up API.
//
//go:embed openapi.yaml
var specification []byte

// YAML returns the OpenAPI specification as YAML.
func YAML() []byte {
	return specification
}

// Load parses and validates the OpenAPI specification. References are
// resolved, but keep the name of the schema they refer to.
func Load(ctx context.Context) (*openapi3.T, error) {
	loader := openapi3.NewLoader()

	doc, err := loader.LoadFromData(specification)
	if err != nil {
		return nil, fmt.Errorf("failed to load OpenAPI specification: %w", err)
	}

	err = doc.Validate(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to validate OpenAPI specification: %w", err)
	}

	return doc, nil
}
