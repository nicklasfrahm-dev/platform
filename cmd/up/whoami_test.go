package main

import (
	"testing"
	"time"

	"github.com/nicklasfrahm-dev/platform/pkg/domain/identity"
	"github.com/nicklasfrahm-dev/platform/pkg/meta"
)

func TestWhoami(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		token   string
		wantOut []string
		wantErr string
	}{
		{
			name:  "signed in",
			token: testIDToken,
			wantOut: []string{
				"Server:  prd (http://", "User:    Jane <jane@example.com>\n", "Subject: jane\n",
				"Groups:  org:team\n", "Expires: ", "(in 1h)",
			},
		},
		{name: "revoked token", token: "revoked", wantErr: wantRejected},
		{name: "without credentials", wantErr: "Hint: Run `up login prd` to sign in."},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			upServer := newUpServer(t, func(token string) bool { return token == testIDToken })
			sess, _ := newTestSession(t, oidcServer(upServer.URL, testIssuer))

			if test.token != "" {
				creds := credentials{
					Issuer: testIssuer, ClientID: "up", IDToken: test.token,
					Expiry: time.Now().Add(time.Hour),
				}

				err := creds.save(credentialsPath(sess.configPath, testName))
				if err != nil {
					t.Fatal(err)
				}
			}

			out, err := run(t, "", "whoami", "--config", sess.configPath)
			assertError(t, err, test.wantErr)
			assertOutput(t, out, test.wantOut)
		})
	}
}

func TestExpiresIn(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 10, 21, 0, 0, 0, time.UTC)

	tests := []struct {
		name   string
		expiry time.Time
		want   string
	}{
		{name: "hours and minutes", expiry: now.Add(90*time.Minute + 20*time.Second), want: "(in 1h30m)"},
		{name: "whole hours", expiry: now.Add(2 * time.Hour), want: "(in 2h)"},
		{name: "minutes", expiry: now.Add(10 * time.Minute), want: "(in 10m)"},
		{name: "expired", expiry: now.Add(-time.Second), want: "(expired)"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			got := expiresIn(test.expiry, now)
			assertOutput(t, got, []string{test.expiry.UTC().Format(time.RFC3339), test.want})
		})
	}
}

func TestDisplayName(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name, user, email, subject, want string
	}{
		{name: "name and email", user: "Jane", email: testEmail, want: "Jane <" + testEmail + ">"},
		{name: "name is the email", user: testEmail, email: testEmail, want: testEmail},
		{name: "name only", user: "bot", want: "bot"},
		{name: "email only", email: testEmail, want: testEmail},
		{name: "subject only", subject: "abc", want: "abc"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			user := identity.Identity{
				Metadata: meta.ObjectMeta{Name: test.subject},
				Status:   identity.IdentityStatus{Name: test.user, Email: test.email},
			}

			if got := displayName(user); got != test.want {
				t.Fatalf("got %q, want %q", got, test.want)
			}
		})
	}
}
