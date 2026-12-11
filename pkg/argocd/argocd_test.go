package argocd_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/nicklasfrahm-dev/platform/pkg/argocd"
	"github.com/nicklasfrahm-dev/platform/pkg/domain/configuration"
	"github.com/nicklasfrahm-dev/platform/pkg/webhook"
)

const (
	repoURL = "https://github.com/nicklasfrahm-dev/platform"
	branch  = "main"
	before  = "1111111111111111111111111111111111111111"
	after   = "2222222222222222222222222222222222222222"
	// prdSecret signs the webhooks of the environment prd.
	prdSecret = "prd-secret"
)

var errNotFound = errors.New("not found")

type pushConverterCase struct {
	name    string
	payload string
	want    *argocd.Push
}

// pushPayload returns a push to the served branch with the commits.
func pushPayload(commits string) string {
	return `{"ref":"refs/heads/main","before":"` + before + `","after":"` + after + `",
		"repository":{"html_url":"` + repoURL + `","default_branch":"main"},
		"head_commit":{"timestamp":"2026-12-11T12:00:00Z"},
		"commits":[` + commits + `]}`
}

// wantPush returns the push of pushPayload with the files.
func wantPush(truncated bool, files ...string) *argocd.Push {
	return &argocd.Push{
		Repository:    repoURL,
		Branch:        branch,
		DefaultBranch: branch,
		Before:        before,
		After:         after,
		CommittedAt:   time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC),
		Files:         files,
		Truncated:     truncated,
	}
}

func pushConverterCases() []pushConverterCase {
	return []pushConverterCase{
		{
			name: "push to served branch",
			payload: pushPayload(`{"added":["b.yml"],"modified":["a.yml"],"removed":[]},
				{"added":[],"modified":["a.yml"],"removed":["c.yml"]}`),
			want: wantPush(false, "a.yml", "b.yml", "c.yml"),
		},
		{
			name:    "push with truncated commits",
			payload: pushPayload(strings.Repeat(`{"modified":["a.yml"]},`, 19) + `{"modified":["a.yml"]}`),
			want:    wantPush(true, "a.yml"),
		},
		{
			name: "push to other branch",
			payload: `{"ref":"refs/heads/feature","after":"` + after + `",
				"repository":{"html_url":"` + repoURL + `"},
				"head_commit":{"timestamp":"2026-12-11T12:00:00Z"}}`,
		},
		{
			name: "push to other repository",
			payload: `{"ref":"refs/heads/main","after":"` + after + `",
				"repository":{"html_url":"https://github.com/someone/else"},
				"head_commit":{"timestamp":"2026-12-11T12:00:00Z"}}`,
		},
		{
			name: "deleted branch",
			payload: `{"ref":"refs/heads/main","after":"0000000000000000000000000000000000000000","deleted":true,
				"repository":{"html_url":"` + repoURL + `"}}`,
		},
	}
}

func TestPushConverter(t *testing.T) {
	t.Parallel()

	for _, test := range pushConverterCases() {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			convert := argocd.PushConverter(repoURL+".git", branch)

			events, err := convert(t.Context(), webhook.Delivery{Event: "push", Payload: []byte(test.payload)})
			if err != nil {
				t.Fatalf("convert: %v", err)
			}

			if test.want == nil {
				if len(events) != 0 {
					t.Fatalf("got %d events, want none", len(events))
				}

				return
			}

			if len(events) != 1 {
				t.Fatalf("got %d events, want 1", len(events))
			}

			if got, want := events[0].ID(), branch+"@"+before+".."+after; got != want {
				t.Errorf("ID = %q, want %q", got, want)
			}

			got, err := argocd.PushFromEvent(events[0])
			if err != nil {
				t.Fatalf("decode: %v", err)
			}

			if !equalPush(got, *test.want) {
				t.Errorf("push = %+v, want %+v", got, *test.want)
			}
		})
	}
}

func equalPush(a, b argocd.Push) bool {
	return a.Repository == b.Repository && a.Branch == b.Branch && a.DefaultBranch == b.DefaultBranch &&
		a.Before == b.Before && a.After == b.After && a.CommittedAt.Equal(b.CommittedAt) &&
		slices.Equal(a.Files, b.Files) && a.Truncated == b.Truncated
}

// repository has two clusters with ArgoCD in different environments and one
// without.
func repository() fstest.MapFS {
	release := func(chart string) *fstest.MapFile {
		return &fstest.MapFile{Data: []byte("chart:\n  name: " + chart + "\n  tag: 1.0.0\n")}
	}

	return fstest.MapFS{
		"clusters/cph02/meta.yaml":                         {Data: []byte("name: cph02\ndomain: example.com\n")},
		"clusters/hel01/meta.yaml":                         {Data: []byte("name: hel01\ndomain: example.org\n")},
		"deploy/clusters/prd-cph02/argocd/argocd.yml":      release("argocd"),
		"deploy/clusters/prd-cph02/platform/dex.yml":       release("dex"),
		"deploy/clusters/stg-hel01/argocd/argocd.yml":      release("argocd"),
		"deploy/clusters/stg-hel01/platform/dex.yml":       release("dex"),
		"deploy/clusters/prd-cbf01/nicklasfrahm/authz.yml": release("authz"),
		"deploy/services/dex/00-base.yml":                  {},
	}
}

func TestTargets(t *testing.T) {
	t.Parallel()

	cph02 := argocd.Target{
		Cluster: "prd-cph02", Environment: "prd", Service: "argocd", URL: "https://argocd.cph02.example.com",
	}
	hel01 := argocd.Target{
		Cluster: "stg-hel01", Environment: "stg", Service: "argocd", URL: "https://argocd.hel01.example.org",
	}
	both, onlyCph02, onlyHel01 := []argocd.Target{cph02, hel01}, []argocd.Target{cph02}, []argocd.Target{hel01}

	tests := []struct {
		name      string
		files     []string
		truncated bool
		want      []argocd.Target
	}{
		{name: "base layer", files: []string{"deploy/services/dex/00-base.yml"}, want: both},
		{name: "environment layer", files: []string{"deploy/services/dex/10-env-stg.yml"}, want: onlyHel01},
		{name: "cluster layer", files: []string{"deploy/services/dex/20-cluster-prd-cph02.yml"}, want: onlyCph02},
		{name: "tenant layer", files: []string{"deploy/services/dex/30-tenant-platform.yml"}, want: both},
		{name: "other tenant layer", files: []string{"deploy/services/dex/30-tenant-llm.yml"}},
		{name: "service not deployed", files: []string{"deploy/services/grafana/00-base.yml"}},
		{name: "removed release file", files: []string{"deploy/clusters/stg-hel01/platform/grafana.yml"}, want: onlyHel01},
		{name: "cluster without ArgoCD", files: []string{"deploy/clusters/prd-cbf01/nicklasfrahm/authz.yml"}},
		{name: "outside of deploy", files: []string{"charts/dex/values.yaml", "cmd/up/main.go"}},
		{name: "truncated", files: []string{"cmd/up/main.go"}, truncated: true, want: both},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			got, err := argocd.Targets(repository(), argocd.Push{Files: test.files, Truncated: test.truncated})
			if err != nil {
				t.Fatalf("targets: %v", err)
			}

			if !slices.Equal(got, test.want) {
				t.Errorf("targets = %+v, want %+v", got, test.want)
			}
		})
	}
}

func TestTargetsWithoutDomain(t *testing.T) {
	t.Parallel()

	fsys := repository()
	delete(fsys, "clusters/hel01/meta.yaml")

	got, err := argocd.Targets(fsys, argocd.Push{Truncated: true})
	if !errors.Is(err, argocd.ErrNoDomain) {
		t.Errorf("err = %v, want %v", err, argocd.ErrNoDomain)
	}

	if len(got) != 1 || got[0].Cluster != "prd-cph02" {
		t.Errorf("targets = %+v, want prd-cph02 only", got)
	}
}

type fakeSource struct {
	fsys   fstest.MapFS
	synced configuration.Revision
}

func (s *fakeSource) Sync(_ context.Context, target configuration.Revision) (configuration.Revision, error) {
	s.synced = target

	return target, nil
}

func (s *fakeSource) Snapshot(context.Context) (*configuration.Snapshot, error) {
	return &configuration.Snapshot{FS: s.fsys, Revision: s.synced}, nil
}

type staticToken string

func (s staticToken) Token(context.Context) (string, error) { return string(s), nil }

type fakeSecrets map[string]string

func (s fakeSecrets) Secret(_ context.Context, service, environment, key string) (string, error) {
	secret, ok := s[service+"/"+environment+"/"+key]
	if !ok {
		return "", errNotFound
	}

	return secret, nil
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

// request is a webhook request the notifier sent.
type request struct {
	url, authorization, event string
	verified                  bool
	payload                   map[string]any
}

// recorder returns a client that records the requests and verifies their
// signature with prdSecret.
func recorder(requests *[]request) *http.Client {
	return &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		body, err := io.ReadAll(req.Body)
		if err != nil {
			return nil, fmt.Errorf("failed to read request: %w", err)
		}

		sent := request{
			url:           req.URL.String(),
			authorization: req.Header.Get("Authorization"),
			event:         req.Header.Get("X-Github-Event"),
			verified:      req.Header.Get("X-Hub-Signature-256") == webhook.Sign([]byte(prdSecret), body),
		}

		err = json.Unmarshal(body, &sent.payload)
		if err != nil {
			return nil, fmt.Errorf("failed to decode request: %w", err)
		}

		*requests = append(*requests, sent)

		return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
	})}
}

func newNotifier(source argocd.ConfigurationSource, secrets fakeSecrets, client *http.Client) *argocd.Notifier {
	return argocd.NewNotifier(argocd.Options{
		Source:  source,
		Tokens:  staticToken("jwt"),
		Secrets: secrets,
		Client:  client,
		Logger:  slog.New(slog.DiscardHandler),
	})
}

func TestNotifierHandle(t *testing.T) {
	t.Parallel()

	var requests []request

	source := &fakeSource{fsys: repository()}
	notifier := newNotifier(source, fakeSecrets{"argocd/prd/" + argocd.SecretKey: prdSecret}, recorder(&requests))

	push := *wantPush(false, "deploy/services/dex/20-cluster-prd-cph02.yml")

	evt, err := argocd.PushEvent(push)
	if err != nil {
		t.Fatalf("event: %v", err)
	}

	err = notifier.Handle(t.Context(), evt)
	if err != nil {
		t.Fatalf("handle: %v", err)
	}

	if source.synced.Commit != after {
		t.Errorf("synced %q, want %q", source.synced.Commit, after)
	}

	checkRequests(t, requests, []string{
		"https://argocd.cph02.example.com" + argocd.ServerPath,
		"https://argocd.cph02.example.com" + argocd.ApplicationSetPath,
	})
}

// checkRequests checks that the push was sent as GitHub would to the URLs.
func checkRequests(t *testing.T, requests []request, urls []string) {
	t.Helper()

	if len(requests) != len(urls) {
		t.Fatalf("sent %d requests, want %d", len(requests), len(urls))
	}

	for index, sent := range requests {
		if sent.url != urls[index] {
			t.Errorf("request %d: url = %q, want %q", index, sent.url, urls[index])
		}

		if sent.authorization != "Bearer jwt" || sent.event != "push" || !sent.verified {
			t.Errorf("request %d: authorization = %q, event = %q, verified = %v",
				index, sent.authorization, sent.event, sent.verified)
		}

		if sent.payload["ref"] != "refs/heads/main" || sent.payload["after"] != after {
			t.Errorf("request %d: payload = %v", index, sent.payload)
		}
	}
}

func TestNotifierHandleErrors(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		secrets fakeSecrets
		status  int
		wantErr error
	}{
		{name: "missing secret", secrets: fakeSecrets{}, status: http.StatusOK, wantErr: errNotFound},
		{
			name:    "empty secret",
			secrets: fakeSecrets{"argocd/prd/" + argocd.SecretKey: ""},
			status:  http.StatusOK,
			wantErr: argocd.ErrEmptySecret,
		},
		{
			name:    "rejected",
			secrets: fakeSecrets{"argocd/prd/" + argocd.SecretKey: prdSecret},
			status:  http.StatusBadRequest,
			wantErr: argocd.ErrRejected,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			client := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: test.status, Status: http.StatusText(test.status), Body: http.NoBody}, nil
			})}

			notifier := newNotifier(&fakeSource{fsys: repository()}, test.secrets, client)

			evt, err := argocd.PushEvent(*wantPush(false, "deploy/clusters/prd-cph02/platform/dex.yml"))
			if err != nil {
				t.Fatalf("event: %v", err)
			}

			err = notifier.Handle(t.Context(), evt)
			if !errors.Is(err, test.wantErr) {
				t.Errorf("err = %v, want %v", err, test.wantErr)
			}
		})
	}
}
