package helmrepo

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

const (
	// maxTagPages bounds pagination through the tags of a chart.
	maxTagPages = 20
	// tagPageSize is the number of tags requested per page.
	tagPageSize = "1000"
)

// errInvalidChallenge is returned if a registry sends an unusable challenge.
var errInvalidChallenge = errors.New("invalid authentication challenge")

// OCIDriver reads charts stored as artifacts in OCI registries, where the
// versions of a chart are the tags of its repository. It authenticates
// anonymously using the bearer token flow of the distribution spec.
type OCIDriver struct {
	client *http.Client
}

// NewOCIDriver creates a driver that uses client for requests.
func NewOCIDriver(client *http.Client) *OCIDriver {
	return &OCIDriver{client: client}
}

// Versions implements Driver.
func (d *OCIDriver) Versions(ctx context.Context, repository *url.URL, chart string) ([]string, error) {
	host := repository.Host
	if host == "docker.io" {
		// Docker Hub serves the registry API from a different host.
		host = "registry-1.docker.io"
	}

	name := strings.Trim(repository.Path, "/") + "/" + chart
	next := &url.URL{Scheme: "https", Host: host, Path: "/v2/" + name + "/tags/list", RawQuery: "n=" + tagPageSize}

	var (
		tags  []string
		token string
	)

	for page := 0; next != nil && page < maxTagPages; page++ {
		resp, err := d.get(ctx, next, token)
		if err != nil {
			return nil, err
		}

		if resp.StatusCode == http.StatusUnauthorized && token == "" {
			challenge := resp.Header.Get("WWW-Authenticate")
			_ = resp.Body.Close()

			token, err = d.authenticate(ctx, challenge)
			if err != nil {
				return nil, err
			}

			page--

			continue
		}

		pageTags, link, err := readTags(resp, chart)
		if err != nil {
			return nil, err
		}

		tags = append(tags, pageTags...)
		next = nextPage(next, link)
	}

	return tags, nil
}

func (d *OCIDriver) get(ctx context.Context, endpoint *url.URL, token string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint.String(), nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}

	req.Header.Set("Accept", "application/json")

	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}

	resp, err := d.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("failed to request %s: %w", endpoint, err)
	}

	return resp, nil
}

func readTags(resp *http.Response, chart string) ([]string, string, error) {
	defer func() { _ = resp.Body.Close() }()

	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusNotFound:
		return nil, "", fmt.Errorf("%w: %s", ErrNotFound, chart)
	default:
		return nil, "", fmt.Errorf("%w: %s returned %s", ErrRequest, resp.Request.URL, resp.Status)
	}

	var body struct {
		Tags []string `json:"tags"`
	}

	err := json.NewDecoder(resp.Body).Decode(&body)
	if err != nil {
		return nil, "", fmt.Errorf("failed to decode tags: %w", err)
	}

	return body.Tags, resp.Header.Get("Link"), nil
}

// nextPage resolves the next page from a Link header such as
// </v2/name/tags/list?last=x&n=100>; rel="next".
func nextPage(current *url.URL, link string) *url.URL {
	target, params, ok := strings.Cut(link, ";")
	if !ok || !strings.Contains(params, `rel="next"`) {
		return nil
	}

	next, err := current.Parse(strings.Trim(strings.TrimSpace(target), "<>"))
	if err != nil {
		return nil
	}

	return next
}

// authenticate requests an anonymous pull token as described by a challenge
// such as: Bearer realm="https://ghcr.io/token",service="ghcr.io",scope="...".
func (d *OCIDriver) authenticate(ctx context.Context, challenge string) (string, error) {
	realm, err := tokenURL(challenge)
	if err != nil {
		return "", err
	}

	resp, err := d.get(ctx, realm, "")
	if err != nil {
		return "", err
	}

	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("%w: token request returned %s", ErrRequest, resp.Status)
	}

	var body struct {
		Token       string `json:"token"`
		AccessToken string `json:"access_token"` //nolint:tagliatelle // Defined by the distribution spec.
	}

	err = json.NewDecoder(resp.Body).Decode(&body)
	if err != nil {
		return "", fmt.Errorf("failed to decode token: %w", err)
	}

	if body.Token != "" {
		return body.Token, nil
	}

	return body.AccessToken, nil
}

// tokenURL builds the URL of the token endpoint from a bearer challenge.
func tokenURL(challenge string) (*url.URL, error) {
	scheme, rest, ok := strings.Cut(challenge, " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") {
		return nil, fmt.Errorf("%w: %q", errInvalidChallenge, challenge)
	}

	params := parseParams(rest)

	realm, err := url.Parse(params["realm"])
	if err != nil || realm.Scheme == "" {
		return nil, fmt.Errorf("%w: %q", errInvalidChallenge, challenge)
	}

	query := realm.Query()

	for _, key := range []string{"service", "scope"} {
		if value := params[key]; value != "" {
			query.Set(key, value)
		}
	}

	realm.RawQuery = query.Encode()

	return realm, nil
}

// parseParams parses comma-separated key="value" pairs. Values may contain
// commas inside their quotes.
func parseParams(input string) map[string]string {
	params := make(map[string]string)

	for input != "" {
		key, rest, ok := strings.Cut(strings.TrimLeft(input, ", "), "=")
		if !ok {
			break
		}

		var value string

		if strings.HasPrefix(rest, `"`) {
			end := strings.Index(rest[1:], `"`)
			if end < 0 {
				break
			}

			value, input = rest[1:end+1], rest[end+2:]
		} else {
			value, input, _ = strings.Cut(rest, ",")
		}

		params[strings.ToLower(strings.TrimSpace(key))] = value
	}

	return params
}
