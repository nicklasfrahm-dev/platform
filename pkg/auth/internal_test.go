package auth

import "testing"

const (
	claimedPicture = "https://example.com/octocat.png"
	githubUserID   = "583231"
)

func TestPicture(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		claims claims
		want   string
	}{
		{
			name:   "picture claim",
			claims: claims{Picture: claimedPicture},
			want:   claimedPicture,
		},
		{
			name: "picture claim before GitHub",
			claims: claims{
				Picture:   claimedPicture,
				Federated: federatedClaims{ConnectorID: githubConnector, UserID: githubUserID},
			},
			want: claimedPicture,
		},
		{
			name:   "GitHub connector",
			claims: claims{Federated: federatedClaims{ConnectorID: githubConnector, UserID: githubUserID}},
			want:   "https://avatars.githubusercontent.com/u/583231",
		},
		{
			name:   "GitHub connector without user ID",
			claims: claims{Federated: federatedClaims{ConnectorID: githubConnector}},
			want:   "",
		},
		{
			name:   "other connector",
			claims: claims{Federated: federatedClaims{ConnectorID: "ldap", UserID: githubUserID}},
			want:   "",
		},
		{name: "no claims", claims: claims{}, want: ""},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			got := picture(test.claims)
			if got != test.want {
				t.Fatalf("got %q, want %q", got, test.want)
			}
		})
	}
}
