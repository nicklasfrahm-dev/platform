package configuration_test

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nicklasfrahm-dev/platform/pkg/domain/configuration"
)

func TestGitHubAppToken(t *testing.T) {
	t.Parallel()

	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}

	var requests atomic.Int32

	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, req *http.Request) {
		requests.Add(1)

		if req.Method != http.MethodPost || req.URL.Path != "/app/installations/42/access_tokens" {
			t.Errorf("unexpected request %s %s", req.Method, req.URL.Path)
		}

		verifyJWT(t, &key.PublicKey, strings.TrimPrefix(req.Header.Get("Authorization"), "Bearer "))

		writer.WriteHeader(http.StatusCreated)
		_, _ = writer.Write([]byte(`{"token":"ghs_test","expires_at":"2030-01-01T00:00:00Z"}`))
	}))
	defer server.Close()

	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})

	app, err := configuration.NewGitHubApp(7, 42, keyPEM, server.URL)
	if err != nil {
		t.Fatal(err)
	}

	configuration.SetGitHubAppClock(app, func() time.Time { return time.Date(2029, 1, 1, 0, 0, 0, 0, time.UTC) })

	for range 2 {
		token, err := app.Token(t.Context())
		if err != nil {
			t.Fatal(err)
		}

		if token != "ghs_test" {
			t.Fatalf("got token %q, want %q", token, "ghs_test")
		}
	}

	if got := requests.Load(); got != 1 {
		t.Fatalf("got %d token requests, want 1 because the token is cached", got)
	}
}

func TestNewGitHubAppInvalidKey(t *testing.T) {
	t.Parallel()

	_, err := configuration.NewGitHubApp(7, 42, []byte("not a key"), "")
	if err == nil {
		t.Fatal("expected an error for an invalid key")
	}
}

func verifyJWT(t *testing.T, key *rsa.PublicKey, token string) {
	t.Helper()

	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		t.Fatalf("malformed JWT %q", token)
	}

	signature, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		t.Fatal(err)
	}

	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))

	err = rsa.VerifyPKCS1v15(key, crypto.SHA256, digest[:], signature)
	if err != nil {
		t.Fatalf("invalid JWT signature: %v", err)
	}

	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		t.Fatal(err)
	}

	var claims struct {
		Issuer string `json:"iss"`
	}

	err = json.Unmarshal(payload, &claims)
	if err != nil {
		t.Fatal(err)
	}

	if claims.Issuer != "7" {
		t.Fatalf("got issuer %q, want %q", claims.Issuer, "7")
	}
}
