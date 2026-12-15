package network

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/nicklasfrahm-dev/platform/cmd/up/internal/cli"
	"github.com/nicklasfrahm-dev/platform/pkg/netswitch/webadmin"
)

const (
	poeCmd      = "poe"
	poePassword = "password"
	loginPage   = "/login.cgi"
)

// poeSwitch serves the web interface of a switch with two PoE ports, of which
// port 1 is on.
type poeSwitch struct {
	mu           sync.Mutex
	enabled      [3]bool
	sessionsFull bool
	loggedOut    bool
	// session is the valid session, and logins counts the sessions started.
	session string
	logins  int
}

func (s *poeSwitch) ServeHTTP(writer http.ResponseWriter, req *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()

	switch {
	case req.URL.Path == loginPage && req.Method == http.MethodGet:
		_, _ = writer.Write([]byte(`<input type=hidden id='rand' value='1'>`))
	case req.URL.Path == loginPage:
		s.login(writer, req)
	case !s.validSession(req):
		_, _ = writer.Write([]byte(`<html><head><title>Redirect to Login</title></head></html>`))
	case req.URL.Path == "/logout.cgi":
		s.loggedOut = true
		s.session = ""
	case req.Method == http.MethodGet:
		_, _ = writer.Write([]byte(s.page()))
	default:
		s.enabled[1+int(req.PostFormValue("portID")[0]-'0')] = req.PostFormValue("ADMIN_MODE") == "1"
		_, _ = writer.Write([]byte("SUCCESS"))
	}
}

// login starts a new session for the password, unless no session is left.
func (s *poeSwitch) login(writer http.ResponseWriter, req *http.Request) {
	if s.sessionsFull {
		_, _ = writer.Write([]byte("The maximum number of sessions has been reached."))

		return
	}

	if req.PostFormValue("password") == webadmin.EncryptPassword(poePassword, "1") {
		s.logins++
		s.session = fmt.Sprintf("session-%d", s.logins)
		http.SetCookie(writer, &http.Cookie{Name: "SID", Value: s.session}) //nolint:gosec // A fake of the switch.
	}
}

// validSession reports whether the request has the valid session.
func (s *poeSwitch) validSession(req *http.Request) bool {
	cookie, err := req.Cookie("SID")

	return err == nil && s.session != "" && cookie.Value == s.session
}

func (s *poeSwitch) page() string {
	var page strings.Builder

	for portID := 1; portID < len(s.enabled); portID++ {
		power := "0"
		if s.enabled[portID] {
			power = "1"
		}

		_, _ = fmt.Fprintf(&page, `<li class="poePortSettingListItem"><input class="hidPortPwr" value="%s">`+
			`<input class="port" value="%d"><input class="pwrMode" value="3"><input class="portPrio" value="0">`+
			`<input class="pwrLimitType" value="2"><input class="pwrLimit" value="30.0"></li>`, power, portID)
	}

	page.WriteString(`<input id="hash" value="hash">`)

	return page.String()
}

func newPoESwitch(t *testing.T) (*poeSwitch, string) {
	t.Helper()

	fake := &poeSwitch{enabled: [3]bool{false, true, false}}
	server := httptest.NewServer(fake)
	t.Cleanup(server.Close)

	return fake, server.URL
}

func TestPoE(t *testing.T) {
	t.Parallel()

	fake, device := newPoESwitch(t)

	out, err := run(t, switchCmd, poeCmd, "on", device, "1,2", pwFlag, poePassword)
	if err != nil {
		t.Fatal(err)
	}

	if !strings.Contains(out, "Turned PoE of port 1, 2 of "+device+" on.") || !fake.enabled[1] || !fake.enabled[2] {
		t.Fatalf("got %q and ports %v, want both ports on", out, fake.enabled)
	}

	out, err = run(t, switchCmd, poeCmd, "status", device, pwFlag, poePassword)
	if err != nil {
		t.Fatal(err)
	}

	header := "PORT  NAME  POE  MODE     PRIORITY  LIMIT"
	for _, want := range []string{header, "2     -     on   802.3at  low       30.0 W"} {
		if !strings.Contains(out, want) {
			t.Fatalf("got %q, want it to contain %q", out, want)
		}
	}

	if !fake.loggedOut {
		t.Fatal("got no logout, want one after every command")
	}
}

func TestPoEErrors(t *testing.T) {
	t.Parallel()

	fake, device := newPoESwitch(t)
	fake.sessionsFull = true

	runErrorTests(t, []errorTest{
		{name: "without password", args: []string{poeCmd, "status", device}, wantErr: errNoPassword,
			wantHint: poePasswordHint},
		{name: "invalid port", args: []string{poeCmd, "off", device, "0", pwFlag, poePassword},
			wantErr: errInvalidPort, wantHint: invalidPortHint},
		{name: "session limit", args: []string{poeCmd, "off", device, "1", pwFlag, poePassword},
			wantErr: webadmin.ErrSessionLimit, wantHint: sessionLimitHint},
	})
}

func TestPoEHints(t *testing.T) {
	t.Parallel()

	if hint := cli.HintOf(poeError(webadmin.ErrLoginFailed)); hint != loginFailedHint {
		t.Fatalf("got %q, want %q", hint, loginFailedHint)
	}

	if poeError(nil) != nil {
		t.Fatal("got an error for nil, want nil")
	}
}
