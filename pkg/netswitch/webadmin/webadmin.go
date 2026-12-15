// Package webadmin controls the PoE ports of Netgear Plus switches, such as the
// GS308EPP, through the admin website of the switches, as their newer firmware
// no longer supports NSDP.
//
// The login is the one of the login.js of the switches, and the PoE requests
// are those of https://github.com/nitram509/ntgrrc.
package webadmin

import (
	"bytes"
	"cmp"
	"context"
	"crypto/md5" //nolint:gosec // The switch expects an MD5 hash of the password.
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/net/html"
)

// Paths of the pages of the web interface.
const (
	loginPath  = "/login.cgi"
	logoutPath = "/logout.cgi"
	poePath    = "/PoEPortConfig.cgi"
)

const (
	// sessionCookie is the cookie of the session of a login.
	sessionCookie = "SID"
	// sessionLimitText, lockedText and invalidPasswordText are the messages
	// of the login page if the switch has no session left, as some only allow
	// a single one, if it locks logins after invalid passwords and if the
	// password is invalid, as in its login.js.
	sessionLimitText    = "maximum number of sessions"
	lockedText          = "temporarily locked"
	invalidPasswordText = "invalid password"
	// loginRedirect is the title of the page the switch returns instead of
	// another page if the session is missing or expired.
	loginRedirect = "<title>Redirect to Login</title>"
	// success is the response to an applied change.
	success = "SUCCESS"
	// inputTag is the tag of the inputs that hold the values of a page.
	inputTag = "input"
	// maxBodySize limits the size of the pages that are read.
	maxBodySize = 1 << 20
	// maxErrorText limits the response quoted in an error.
	maxErrorText = 80
)

var (
	// ErrLoginFailed is returned if the switch does not start a session,
	// such as for an invalid password or while it locks out logins.
	ErrLoginFailed = errors.New("login failed")
	// ErrSessionLimit is returned if the switch has no session left.
	ErrSessionLimit = errors.New("switch has no web session left")
	// ErrLocked is returned while the switch locks logins after invalid
	// passwords.
	ErrLocked = errors.New("switch temporarily locks logins")
	// ErrSessionNotEnded is returned if the session is still valid after a
	// logout.
	ErrSessionNotEnded = errors.New("switch did not end the session")
	// ErrNotLoggedIn is returned if the session is missing or expired.
	ErrNotLoggedIn = errors.New("not logged in")
	// ErrUnexpectedPage is returned if a page lacks an element it needs.
	ErrUnexpectedPage = errors.New("unexpected page")
	// ErrUnknownPort is returned for a port the switch has no PoE for.
	ErrUnknownPort = errors.New("unknown PoE port")
	// ErrRejected is returned if the switch does not accept a change.
	ErrRejected = errors.New("switch rejected the change")
	// ErrNotApplied is returned if the switch accepts a change but its
	// settings do not show it.
	ErrNotApplied = errors.New("switch did not apply the change")
	// ErrUnexpectedStatus is returned for responses that are not 200 OK.
	ErrUnexpectedStatus = errors.New("unexpected status")
)

// PoEPort is the PoE configuration of a port. Its settings are the raw values
// of the web interface, which a change of the port sends back unchanged.
type PoEPort struct {
	// ID is the number of the port, starting at 1.
	ID      int
	Name    string
	Enabled bool
	// PowerMode is 0 for 802.3af, 1 for legacy, 2 for pre-802.3at and 3
	// for 802.3at.
	PowerMode string
	// Priority is 0 for low, 2 for high and 3 for critical.
	Priority string
	// LimitType is 0 for none, 1 for the class and 2 for Limit.
	LimitType string
	// Limit is the power limit in watts.
	Limit string
	// DetectionType is 1 for legacy, 2 for IEEE 802 and 3 for both.
	DetectionType string
	// LongerDetection is 2 if disabled and 3 if enabled.
	LongerDetection string
}

// Client is a session with the web interface of a switch.
type Client struct {
	baseURL string
	http    *http.Client
	session string
}

// NewClient returns a client of the web interface at the base URL, such as
// http://172.16.0.2, that sends its requests with the HTTP client.
func NewClient(baseURL string, httpClient *http.Client) *Client {
	return &Client{baseURL: strings.TrimSuffix(baseURL, "/"), http: httpClient}
}

// Login starts a session with the password of the web interface. Switches
// may only allow a single session, so it must be ended with Logout.
func (c *Client) Login(ctx context.Context, password string) error {
	page, err := c.get(ctx, loginPath)
	if err != nil {
		return err
	}

	rand, ok := findInput(page, func(attrs map[string]string) bool { return attrs["id"] == "rand" })
	if !ok {
		return fmt.Errorf("%w: login page has no rand", ErrUnexpectedPage)
	}

	form := url.Values{"password": {EncryptPassword(password, rand)}}

	cookies, body, err := c.do(ctx, http.MethodPost, loginPath, form)
	if err != nil {
		return err
	}

	for _, cookie := range cookies {
		if cookie.Name == sessionCookie && cookie.Value != "" {
			c.session = cookie.Value

			return nil
		}
	}

	return loginError(body)
}

// loginError returns the error of a login that started no session, from the
// message of the switch in its response, which it quotes if it is unknown.
func loginError(body []byte) error {
	lower := bytes.ToLower(body)
	message := pageMessage(body)

	switch {
	case bytes.Contains(lower, []byte(sessionLimitText)):
		return ErrSessionLimit
	case bytes.Contains(lower, []byte(lockedText)):
		return fmt.Errorf("%w: %q", ErrLocked, message)
	case bytes.Contains(lower, []byte(invalidPasswordText)):
		return fmt.Errorf("%w: invalid password", ErrLoginFailed)
	case message != "":
		return fmt.Errorf("%w: switch said %q", ErrLoginFailed, message)
	default:
		return fmt.Errorf("%w: switch gave no reason", ErrLoginFailed)
	}
}

// Session returns the session of the client, or "" if it has none, so that
// later clients can reuse it with Resume.
func (c *Client) Session() string {
	return c.session
}

// Resume reuses the session of an earlier login instead of starting another
// one, as switches may only allow a single session. Requests return
// ErrNotLoggedIn once the switch expired it.
func (c *Client) Resume(session string) {
	c.session = session
}

// Logout ends the session, if there is one. As switches differ in how they
// end sessions and may close the connection instead of answering, it tries a
// GET and then a POST of the logout page, and checks after each whether the
// session ended with a page that requires it.
func (c *Client) Logout(ctx context.Context) error {
	if c.session == "" {
		return nil
	}

	defer func() { c.session = "" }()

	var errs []error

	for _, method := range []string{http.MethodGet, http.MethodPost} {
		_, _, err := c.do(ctx, method, logoutPath, nil)
		if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
			errs = append(errs, err)

			continue
		}

		_, err = c.get(ctx, poePath)

		switch {
		case errors.Is(err, ErrNotLoggedIn):
			return nil
		case err != nil:
			return fmt.Errorf("check logout: %w", err)
		}
	}

	return errors.Join(append([]error{ErrSessionNotEnded}, errs...)...)
}

// PoEPorts returns the PoE configuration of the ports.
func (c *Client) PoEPorts(ctx context.Context) ([]PoEPort, error) {
	ports, _, err := c.poePage(ctx)

	return ports, err
}

// SetPoE turns the PoE of the port on or off, keeping its other settings,
// and checks that the switch applied it. A port that is already in the
// state is left as it is.
func (c *Client) SetPoE(ctx context.Context, portID int, enabled bool) error {
	// The hash of the page is read before every change, as it guards the
	// changes like a CSRF token.
	ports, hash, err := c.poePage(ctx)
	if err != nil {
		return err
	}

	port, err := findPort(ports, portID)
	if err != nil {
		return err
	}

	if port.Enabled == enabled {
		return nil
	}

	form := url.Values{
		"hash":           {hash},
		"ACTION":         {"Apply"},
		"portID":         {strconv.Itoa(port.ID - 1)},
		"ADMIN_MODE":     {adminMode(enabled)},
		"PORT_PRIO":      {port.Priority},
		"POW_MOD":        {port.PowerMode},
		"POW_LIMT_TYP":   {port.LimitType},
		"POW_LIMT":       {port.Limit},
		"DETEC_TYP":      {port.DetectionType},
		"DISCONNECT_TYP": {port.LongerDetection},
	}

	_, body, err := c.do(ctx, http.MethodPost, poePath, form)
	if err != nil {
		return err
	}

	if text := strings.TrimSpace(string(body)); text != success {
		return fmt.Errorf("%w for port %d: %q", ErrRejected, portID, truncate(text))
	}

	ports, _, err = c.poePage(ctx)
	if err != nil {
		return err
	}

	port, err = findPort(ports, portID)
	if err != nil {
		return err
	}

	if port.Enabled != enabled {
		return fmt.Errorf("%w for port %d", ErrNotApplied, portID)
	}

	return nil
}

// EncryptPassword returns the password field of the login, the MD5 hash of
// the characters of the password and of the rand of the login page in turns,
// followed by the rest of the longer one.
func EncryptPassword(password, rand string) string {
	first, second := []rune(password), []rune(rand)

	var merged strings.Builder

	for index := range max(len(first), len(second)) {
		if index < len(first) {
			merged.WriteRune(first[index])
		}

		if index < len(second) {
			merged.WriteRune(second[index])
		}
	}

	sum := md5.Sum([]byte(merged.String())) //nolint:gosec // The switch expects an MD5 hash.

	return hex.EncodeToString(sum[:])
}

// poePage returns the PoE configuration of the ports and the hash of the page.
func (c *Client) poePage(ctx context.Context) ([]PoEPort, string, error) {
	page, err := c.get(ctx, poePath)
	if err != nil {
		return nil, "", err
	}

	hash, ok := findInput(page, func(attrs map[string]string) bool { return attrs["id"] == "hash" })
	if !ok {
		return nil, "", fmt.Errorf("%w: PoE page has no hash", ErrUnexpectedPage)
	}

	ports, err := parsePoEPorts(page)
	if err != nil {
		return nil, "", err
	}

	return ports, hash, nil
}

// get returns the page at the path, or ErrNotLoggedIn if the switch
// redirects to its login instead.
func (c *Client) get(ctx context.Context, path string) ([]byte, error) {
	_, body, err := c.do(ctx, http.MethodGet, path, nil)
	if err != nil {
		return nil, err
	}

	if path != loginPath && bytes.Contains(body, []byte(loginRedirect)) {
		return nil, ErrNotLoggedIn
	}

	return body, nil
}

// do sends a request with the form, if any, and the session, if there is
// one, and returns the cookies and the body of the response.
func (c *Client) do(ctx context.Context, method, path string, form url.Values) ([]*http.Cookie, []byte, error) {
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}

	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, body)
	if err != nil {
		return nil, nil, fmt.Errorf("create request for %s: %w", path, err)
	}

	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}

	if c.session != "" {
		req.AddCookie(&http.Cookie{Name: sessionCookie, Value: c.session}) //nolint:gosec // Sent, not set.
	}

	res, err := c.http.Do(req)
	if err != nil {
		return nil, nil, fmt.Errorf("%s %s: %w", method, path, err)
	}

	defer func() { _ = res.Body.Close() }()

	data, err := io.ReadAll(io.LimitReader(res.Body, maxBodySize))
	if err != nil {
		return nil, nil, fmt.Errorf("read %s: %w", path, err)
	}

	if res.StatusCode != http.StatusOK {
		return nil, nil, fmt.Errorf("%w for %s %s: %s", ErrUnexpectedStatus, method, path, res.Status)
	}

	return res.Cookies(), data, nil
}

// parsePoEPorts returns the ports of the list items of the PoE page, whose
// hidden inputs hold the settings in their value, named by their class.
func parsePoEPorts(page []byte) ([]PoEPort, error) {
	var parser poeParser

	tokenizer := html.NewTokenizer(bytes.NewReader(page))

	for {
		tokenType := tokenizer.Next()
		if tokenType == html.ErrorToken {
			if errors.Is(tokenizer.Err(), io.EOF) {
				return parser.ports, nil
			}

			return nil, fmt.Errorf("parse PoE page: %w", tokenizer.Err())
		}

		err := parser.add(tokenType, tokenizer.Token())
		if err != nil {
			return nil, err
		}
	}
}

// poeParser collects the ports of the tokens of the PoE page.
type poeParser struct {
	ports []PoEPort
	// item holds the inputs of the current list item by their class, or is
	// nil outside of a list item.
	item map[string]string
}

// add adds a token of the page.
func (p *poeParser) add(tokenType html.TokenType, token html.Token) error {
	switch tokenType {
	case html.StartTagToken, html.SelfClosingTagToken:
		p.start(token)
	case html.EndTagToken:
		if token.Data != "li" || p.item == nil {
			return nil
		}

		port, err := newPoEPort(p.item)
		if err != nil {
			return err
		}

		p.ports = append(p.ports, port)
		p.item = nil
	case html.ErrorToken, html.TextToken, html.CommentToken, html.DoctypeToken:
	}

	return nil
}

// start starts a list item of a port, or adds an input to the current one.
func (p *poeParser) start(token html.Token) {
	attrs := attributes(token)

	switch {
	case token.Data == "li" && hasClass(attrs, "poePortSettingListItem"):
		p.item = make(map[string]string)
	case token.Data == inputTag && p.item != nil:
		p.item[strings.Fields(attrs["class"] + " -")[0]] = attrs["value"]
	}
}

// newPoEPort returns the port of the inputs of a list item by their class.
func newPoEPort(inputs map[string]string) (PoEPort, error) {
	portID, err := strconv.Atoi(inputs["port"])
	if err != nil {
		return PoEPort{}, fmt.Errorf("%w: PoE port %q", ErrUnexpectedPage, inputs["port"])
	}

	return PoEPort{
		ID:              portID,
		Name:            inputs["portName"],
		Enabled:         inputs["hidPortPwr"] == "1",
		PowerMode:       inputs["pwrMode"],
		Priority:        inputs["portPrio"],
		LimitType:       inputs["pwrLimitType"],
		Limit:           inputs["pwrLimit"],
		DetectionType:   inputs["detecType"],
		LongerDetection: inputs["longerDetect"],
	}, nil
}

// pageMessage returns the error message a page shows, which is the value of
// the err_msg input or the text of the pwdErrStyle element, or else its title.
func pageMessage(page []byte) string {
	message, ok := findInput(page, func(attrs map[string]string) bool {
		return attrs["id"] == "err_msg" && attrs["value"] != ""
	})
	if ok {
		return message
	}

	isError := func(token html.Token) bool { return hasClass(attributes(token), "pwdErrStyle") }
	isTitle := func(token html.Token) bool { return token.Data == "title" }

	return cmp.Or(elementText(page, isError), elementText(page, isTitle))
}

// elementText returns the text of the first element of the page that matches,
// up to its first nested element.
func elementText(page []byte, match func(html.Token) bool) string {
	var text strings.Builder

	capturing := false
	tokenizer := html.NewTokenizer(bytes.NewReader(page))

	for {
		switch tokenizer.Next() {
		case html.ErrorToken:
			return strings.TrimSpace(text.String())
		case html.StartTagToken:
			capturing = capturing || match(tokenizer.Token())
		case html.TextToken:
			if capturing {
				text.Write(tokenizer.Text())
			}
		case html.EndTagToken:
			if capturing {
				return strings.TrimSpace(text.String())
			}
		case html.SelfClosingTagToken, html.CommentToken, html.DoctypeToken:
		}
	}
}

// findInput returns the value of the first input of the page that matches.
func findInput(page []byte, match func(attrs map[string]string) bool) (string, bool) {
	tokenizer := html.NewTokenizer(bytes.NewReader(page))

	for {
		switch tokenizer.Next() {
		case html.ErrorToken:
			return "", false
		case html.StartTagToken, html.SelfClosingTagToken:
			token := tokenizer.Token()
			if attrs := attributes(token); token.Data == inputTag && match(attrs) {
				return attrs["value"], true
			}
		case html.EndTagToken, html.TextToken, html.CommentToken, html.DoctypeToken:
		}
	}
}

// findPort returns the port with the ID.
func findPort(ports []PoEPort, portID int) (PoEPort, error) {
	for _, port := range ports {
		if port.ID == portID {
			return port, nil
		}
	}

	return PoEPort{}, fmt.Errorf("%w: %d", ErrUnknownPort, portID)
}

// attributes returns the attributes of the token by their name.
func attributes(token html.Token) map[string]string {
	attrs := make(map[string]string, len(token.Attr))
	for _, attr := range token.Attr {
		attrs[attr.Key] = attr.Val
	}

	return attrs
}

// hasClass reports whether the class attribute contains the class.
func hasClass(attrs map[string]string, class string) bool {
	return slices.Contains(strings.Fields(attrs["class"]), class)
}

// adminMode returns the ADMIN_MODE of the PoE of a port.
func adminMode(enabled bool) string {
	if enabled {
		return "1"
	}

	return "0"
}

// truncate shortens the text of a response for an error.
func truncate(text string) string {
	if len(text) > maxErrorText {
		return text[:maxErrorText] + "…"
	}

	return text
}
