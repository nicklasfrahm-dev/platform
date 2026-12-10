package identity_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"

	"github.com/nicklasfrahm-dev/platform/pkg/auth"
	"github.com/nicklasfrahm-dev/platform/pkg/domain/identity"
	"github.com/nicklasfrahm-dev/platform/pkg/meta"
)

func TestGetIdentity(t *testing.T) {
	t.Parallel()

	expiry := time.Date(2026, 12, 10, 22, 0, 0, 0, time.UTC)
	jane := auth.Identity{
		Subject: "jane", Name: "Jane", Email: "jane@example.com", Groups: []string{"org:team"}, Expiry: expiry,
	}
	robot := auth.Identity{Subject: "robot", Name: "robot", Expiry: expiry}

	tests := []struct {
		name       string
		identity   *auth.Identity
		wantStatus int
		want       identity.Identity
	}{
		{name: "authenticated", identity: &jane, wantStatus: http.StatusOK, want: resource(jane, jane.Groups)},
		{name: "without groups", identity: &robot, wantStatus: http.StatusOK, want: resource(robot, []string{})},
		{name: "unauthenticated", wantStatus: http.StatusUnauthorized},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			mux := http.NewServeMux()
			identity.NewRouter().Register(mux)

			req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/whoami", nil)
			if test.identity != nil {
				req = req.WithContext(auth.WithIdentity(req.Context(), *test.identity))
			}

			recorder := httptest.NewRecorder()
			mux.ServeHTTP(recorder, req)

			if recorder.Code != test.wantStatus {
				t.Fatalf("got status %d, want %d: %s", recorder.Code, test.wantStatus, recorder.Body)
			}

			if test.wantStatus != http.StatusOK {
				return
			}

			var got identity.Identity

			err := json.Unmarshal(recorder.Body.Bytes(), &got)
			if err != nil {
				t.Fatal(err)
			}

			if !reflect.DeepEqual(got, test.want) {
				t.Fatalf("got %+v, want %+v", got, test.want)
			}
		})
	}
}

// resource returns the identity resource of user with groups.
func resource(user auth.Identity, groups []string) identity.Identity {
	return identity.Identity{
		APIVersion: meta.APIVersion,
		Kind:       identity.Kind,
		Metadata:   meta.ObjectMeta{Name: user.Subject},
		Status: identity.IdentityStatus{
			Name: user.Name, Email: user.Email, Groups: groups, Expiry: user.Expiry,
		},
	}
}
