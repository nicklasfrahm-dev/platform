package client

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"

	"github.com/nicklasfrahm-dev/platform/pkg/discovery"
)

// scopeOfflineAccess asks for a refresh token.
const scopeOfflineAccess = "offline_access"

var (
	errNoIDToken = errors.New("issuer returned no ID token")
	errNonce     = errors.New("ID token has an unexpected nonce")
)

// OIDCClient signs in with the issuer of a server.
type OIDCClient struct {
	issuer   string
	Config   oauth2.Config
	verifier *oidc.IDTokenVerifier
}

// NewOIDCClient discovers the issuer of cfg. ctx carries the HTTP client.
func NewOIDCClient(ctx context.Context, cfg *discovery.OIDC, redirectURL string) (*OIDCClient, error) {
	provider, err := oidc.NewProvider(ctx, cfg.Issuer)
	if err != nil {
		return nil, fmt.Errorf("failed to discover issuer %s: %w", cfg.Issuer, err)
	}

	// Public clients have no secret and identify themselves in the body.
	endpoint := provider.Endpoint()
	endpoint.AuthStyle = oauth2.AuthStyleInParams

	return &OIDCClient{
		issuer: cfg.Issuer,
		Config: oauth2.Config{
			ClientID:    cfg.ClientID,
			Endpoint:    endpoint,
			RedirectURL: redirectURL,
			Scopes:      clientScopes(cfg.Scopes),
		},
		verifier: provider.Verifier(&oidc.Config{ClientID: cfg.ClientID}),
	}, nil
}

// clientScopes returns the scopes of the server plus openid, which every
// OIDC request needs, and offline_access for a refresh token.
func clientScopes(scopes []string) []string {
	scopes = slices.Clone(scopes)

	for _, scope := range []string{oidc.ScopeOpenID, scopeOfflineAccess} {
		if !slices.Contains(scopes, scope) {
			scopes = append(scopes, scope)
		}
	}

	return scopes
}

// Credentials verifies the ID token of token and returns the Credentials.
// nonce is checked unless it is empty, as refreshed ID tokens carry none.
func (c *OIDCClient) Credentials(ctx context.Context, token *oauth2.Token, nonce string) (*Credentials, error) {
	raw, _ := token.Extra("id_token").(string)
	if raw == "" {
		return nil, errNoIDToken
	}

	idToken, err := c.verifier.Verify(ctx, raw)
	if err != nil {
		return nil, fmt.Errorf("failed to verify ID token: %w", err)
	}

	if nonce != "" && idToken.Nonce != nonce {
		return nil, errNonce
	}

	return &Credentials{
		Issuer:       c.issuer,
		ClientID:     c.Config.ClientID,
		IDToken:      raw,
		RefreshToken: token.RefreshToken,
		Expiry:       idToken.Expiry,
	}, nil
}
