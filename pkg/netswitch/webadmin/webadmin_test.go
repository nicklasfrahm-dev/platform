package webadmin_test

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/nicklasfrahm-dev/platform/pkg/netswitch/webadmin"
)

const (
	password = "password"
	rand     = "318649815"
	session  = "fake-session"
	hash     = "5c183d939eee1c74c1bb9055ec82d2d6"
)

// redirectPage is the page the switch returns without a session.
const redirectPage = `<html><head><title>Redirect to Login</title></head>` +
	`<script>top.location.href = "/login.cgi";</script></html>`

// fakeSwitch serves the web interface of a GS308EPP with three PoE ports.
type fakeSwitch struct {
	mu sync.Mutex
	// enabled is the PoE of the ports by their ID.
	enabled map[int]bool
	// sessionsFull makes the login report that no session is left.
	sessionsFull bool
	// loginPage is the response to a login without a session, if set.
	loginPage string
	// logoutCloses makes the switch close the connection of a logout instead
	// of answering it, and keepSession makes it keep the session then.
	logoutCloses, keepSession bool
	// logoutMethod is the only method that ends the session, if set.
	logoutMethod string
	// url is the base URL of the switch.
	url string
	// reject is the response to changes instead of SUCCESS, if set.
	reject string
	// ignoreChanges makes the switch accept changes without applying them.
	ignoreChanges bool
	// changes are the forms of the changes.
	changes []url.Values
	// loggedOut reports whether the session was ended.
	loggedOut bool
}

func newFakeSwitch(t *testing.T) (*fakeSwitch, *webadmin.Client) {
	t.Helper()

	fake := &fakeSwitch{enabled: map[int]bool{1: true, 2: false, 3: false}}
	server := httptest.NewServer(fake)
	t.Cleanup(server.Close)

	fake.url = server.URL

	return fake, webadmin.NewClient(server.URL, server.Client())
}

func (f *fakeSwitch) ServeHTTP(writer http.ResponseWriter, req *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()

	switch req.URL.Path {
	case "/login.cgi":
		f.serveLogin(writer, req)
	case "/logout.cgi":
		f.logout(writer, req)
	case "/PoEPortConfig.cgi":
		f.servePoE(writer, req)
	default:
		http.NotFound(writer, req)
	}
}

// loggedIn reports whether the request has the session and it was not ended.
func (f *fakeSwitch) loggedIn(req *http.Request) bool {
	cookie, err := req.Cookie("SID")

	return err == nil && cookie.Value == session && !f.loggedOut
}

// logout ends the session, and closes the connection instead of answering if
// logoutCloses is set.
func (f *fakeSwitch) logout(writer http.ResponseWriter, req *http.Request) {
	if !f.loggedIn(req) || (f.logoutMethod != "" && req.Method != f.logoutMethod) {
		return
	}

	f.loggedOut = !f.logoutCloses || !f.keepSession

	if f.logoutCloses {
		conn, _, err := http.NewResponseController(writer).Hijack()
		if err == nil {
			_ = conn.Close()
		}
	}
}

// serveLogin serves the login page or logs in.
func (f *fakeSwitch) serveLogin(writer http.ResponseWriter, req *http.Request) {
	if req.Method == http.MethodGet {
		_, _ = fmt.Fprintf(writer, `<form action="/login.cgi"><input id="submitPwd" name="password" type="hidden" `+
			`value=""><input type=hidden id='rand' value='%s' disabled></form>`, rand)

		return
	}

	f.login(writer, req)
}

// servePoE serves the PoE page or changes it.
func (f *fakeSwitch) servePoE(writer http.ResponseWriter, req *http.Request) {
	switch {
	case !f.loggedIn(req):
		_, _ = writer.Write([]byte(redirectPage))
	case req.Method == http.MethodGet:
		_, _ = writer.Write([]byte(f.poePage()))
	default:
		f.change(writer, req)
	}
}

// login starts a session for the hash of the password of the login.js of the
// switch, computed independently of the client.
func (f *fakeSwitch) login(writer http.ResponseWriter, req *http.Request) {
	if f.sessionsFull {
		_, _ = writer.Write([]byte("The maximum number of sessions has been reached. Wait a few minutes."))

		return
	}

	if f.loginPage != "" {
		_, _ = writer.Write([]byte(f.loginPage))

		return
	}

	if req.PostFormValue("password") == "adfd28ad11f7cbb871bdce45fee17e61" {
		http.SetCookie(writer, &http.Cookie{Name: "SID", Value: session}) //nolint:gosec // A fake of the switch.

		f.loggedOut = false
	}
}

// change applies the change of the PoE of a port.
func (f *fakeSwitch) change(writer http.ResponseWriter, req *http.Request) {
	err := req.ParseForm()
	if err != nil || req.PostForm.Get("hash") != hash {
		_, _ = writer.Write([]byte("ERROR"))

		return
	}

	f.changes = append(f.changes, req.PostForm)

	if f.reject != "" {
		_, _ = writer.Write([]byte(f.reject))

		return
	}

	var portID int

	_, _ = fmt.Sscan(req.PostForm.Get("portID"), &portID)

	if !f.ignoreChanges {
		f.enabled[portID+1] = req.PostForm.Get("ADMIN_MODE") == "1"
	}

	_, _ = writer.Write([]byte("SUCCESS"))
}

// poePage returns the PoE page in the markup of the switch.
func (f *fakeSwitch) poePage() string {
	var page strings.Builder

	page.WriteString(`<html><body><ul>`)

	for portID := 1; portID <= len(f.enabled); portID++ {
		power := "0"
		if f.enabled[portID] {
			power = "1"
		}

		_, _ = fmt.Fprintf(&page, `<li class="poe_port_list_item poePortSettingListItem index_li">
<span><input type="hidden" class="pwrMode" id="hidPwrMode" value="3"></span>
<input type="hidden" class="hidPortPwr" id="hidPortPwr" value="%s">
<input type="hidden" class="port" value="%d">
<input type="hidden" class="portName" value="cam-%d">
<input type="hidden" class="portPrio" id="hidPortPrio" value="2">
<input type="hidden" class="pwrLimitType" id="hidLimitType" value="2">
<span class="pwrLimitShow">30.0</span>
<input type="hidden" class="pwrLimit" value="30.0">
<input type="hidden" class="detecType" id="hidDetecType" value="2">
<span class="longerDetectShow">Disable</span>
<input type="hidden" class="longerDetect" value="2">
</li>`, power, portID, portID)
	}

	_, _ = fmt.Fprintf(&page, `</ul><input type=hidden name='hash' id='hash' value="%s"></body></html>`, hash)

	return page.String()
}

func TestEncryptPassword(t *testing.T) {
	t.Parallel()

	// Hashes of a transcription of the login.js of a GS308EPP with firmware
	// V2.0.0.5.
	tests := []struct {
		password string
		rand     string
		want     string
	}{
		{password: password, rand: rand, want: "adfd28ad11f7cbb871bdce45fee17e61"},
		{password: "Secret-Pass_123456789", rand: "42", want: "ce47350b2a50060cfea2db4696fa26da"},
	}

	for _, test := range tests {
		if got := webadmin.EncryptPassword(test.password, test.rand); got != test.want {
			t.Fatalf("EncryptPassword(%q, %q) = %q, want %q", test.password, test.rand, got, test.want)
		}
	}
}

func TestPoEPorts(t *testing.T) {
	t.Parallel()

	_, client := newFakeSwitch(t)

	err := client.Login(t.Context(), password)
	if err != nil {
		t.Fatal(err)
	}

	ports, err := client.PoEPorts(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	want := webadmin.PoEPort{
		ID: 1, Name: "cam-1", Enabled: true, PowerMode: "3", Priority: "2", LimitType: "2", Limit: "30.0",
		DetectionType: "2", LongerDetection: "2",
	}
	if len(ports) != 3 || ports[0] != want || ports[1].Enabled || ports[2].ID != 3 {
		t.Fatalf("got %+v, want 3 ports, starting with %+v", ports, want)
	}
}

func TestSetPoE(t *testing.T) {
	t.Parallel()

	fake, client := newFakeSwitch(t)

	err := client.Login(t.Context(), password)
	if err != nil {
		t.Fatal(err)
	}

	err = client.SetPoE(t.Context(), 2, true)
	if err != nil {
		t.Fatal(err)
	}

	want := url.Values{
		"hash": {hash}, "ACTION": {"Apply"}, "portID": {"1"}, "ADMIN_MODE": {"1"}, "PORT_PRIO": {"2"},
		"POW_MOD": {"3"}, "POW_LIMT_TYP": {"2"}, "POW_LIMT": {"30.0"}, "DETEC_TYP": {"2"}, "DISCONNECT_TYP": {"2"},
	}
	if len(fake.changes) != 1 || fake.changes[0].Encode() != want.Encode() || !fake.enabled[2] {
		t.Fatalf("got changes %v, want %v", fake.changes, want)
	}

	// A port in the state is left as it is.
	err = client.SetPoE(t.Context(), 1, true)
	if err != nil || len(fake.changes) != 1 {
		t.Fatalf("got %v and %d changes, want no change of a port that is on", err, len(fake.changes))
	}

	err = client.Logout(t.Context())
	if err != nil || !fake.loggedOut {
		t.Fatalf("got %v, want a logout", err)
	}
}

func TestSetPoEErrors(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		port    int
		setup   func(fake *fakeSwitch)
		wantErr error
	}{
		{name: "unknown port", port: 9, wantErr: webadmin.ErrUnknownPort},
		{name: "rejected", port: 1, setup: func(fake *fakeSwitch) { fake.reject = "ERROR" }, wantErr: webadmin.ErrRejected},
		{
			name: "not applied", port: 1, setup: func(fake *fakeSwitch) { fake.ignoreChanges = true },
			wantErr: webadmin.ErrNotApplied,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			fake, client := newFakeSwitch(t)
			if test.setup != nil {
				test.setup(fake)
			}

			err := client.Login(t.Context(), password)
			if err != nil {
				t.Fatal(err)
			}

			err = client.SetPoE(t.Context(), test.port, false)
			if !errors.Is(err, test.wantErr) {
				t.Fatalf("got %v, want %v", err, test.wantErr)
			}
		})
	}
}

func TestLoginErrors(t *testing.T) {
	t.Parallel()

	fake, client := newFakeSwitch(t)

	err := client.Login(t.Context(), "wrong")
	if !errors.Is(err, webadmin.ErrLoginFailed) {
		t.Fatalf("got %v, want %v", err, webadmin.ErrLoginFailed)
	}

	_, err = client.PoEPorts(t.Context())
	if !errors.Is(err, webadmin.ErrNotLoggedIn) {
		t.Fatalf("got %v, want %v", err, webadmin.ErrNotLoggedIn)
	}

	fake.mu.Lock()
	fake.sessionsFull = true
	fake.mu.Unlock()

	err = client.Login(t.Context(), password)
	if !errors.Is(err, webadmin.ErrSessionLimit) {
		t.Fatalf("got %v, want %v", err, webadmin.ErrSessionLimit)
	}
}

func TestLoginMessages(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		page    string
		wantErr error
		wantMsg string
	}{
		{
			name:    "locked",
			page:    `<div class="pwdErrStyle">Your account is temporarily locked. Try again in 5 minutes.</div>`,
			wantErr: webadmin.ErrLocked,
			wantMsg: "Try again in 5 minutes.",
		},
		{
			name: "invalid password", page: `<input type=hidden id='err_msg' value='Invalid Password'>`,
			wantErr: webadmin.ErrLoginFailed, wantMsg: "invalid password",
		},
		{
			name: "unknown", page: `<html><head><title>NETGEAR GS308EPP</title></head></html>`,
			wantErr: webadmin.ErrLoginFailed, wantMsg: `switch said "NETGEAR GS308EPP"`,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			fake, client := newFakeSwitch(t)
			fake.loginPage = test.page

			err := client.Login(t.Context(), password)
			if !errors.Is(err, test.wantErr) || !strings.Contains(err.Error(), test.wantMsg) {
				t.Fatalf("got %v, want %v with %q", err, test.wantErr, test.wantMsg)
			}
		})
	}
}

func TestLogoutClosingConnection(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name         string
		keepSession  bool
		logoutMethod string
		wantErr      error
	}{
		{name: "ended"},
		{name: "kept", keepSession: true, wantErr: webadmin.ErrSessionNotEnded},
		{name: "post", logoutMethod: http.MethodPost},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			fake, client := newFakeSwitch(t)
			fake.logoutCloses = true
			fake.keepSession = test.keepSession
			fake.logoutMethod = test.logoutMethod

			err := client.Login(t.Context(), password)
			if err != nil {
				t.Fatal(err)
			}

			err = client.Logout(t.Context())
			if !errors.Is(err, test.wantErr) {
				t.Fatalf("got %v, want %v", err, test.wantErr)
			}
		})
	}
}

func TestResume(t *testing.T) {
	t.Parallel()

	fake, client := newFakeSwitch(t)

	err := client.Login(t.Context(), password)
	if err != nil {
		t.Fatal(err)
	}

	resumed := webadmin.NewClient(fake.url, http.DefaultClient)
	resumed.Resume(client.Session())

	_, err = resumed.PoEPorts(t.Context())
	if err != nil {
		t.Fatalf("got %v, want the PoE ports with the resumed session", err)
	}

	resumed.Resume("expired")

	_, err = resumed.PoEPorts(t.Context())
	if !errors.Is(err, webadmin.ErrNotLoggedIn) {
		t.Fatalf("got %v, want %v", err, webadmin.ErrNotLoggedIn)
	}
}
