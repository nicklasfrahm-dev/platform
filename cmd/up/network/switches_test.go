package network

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nicklasfrahm-dev/platform/cmd/up/internal/client"
	"github.com/nicklasfrahm-dev/platform/pkg/netswitch/nsdp"
)

const (
	switchName   = "gs308e-0001"
	addCmd       = "add"
	addressFlag  = "--address"
	switchSecret = "secret"
)

// mustRun runs `up network` like runWith and fails the test unless the
// command succeeds with an output that contains want.
func mustRun(t *testing.T, configPath, stdin, want string, args ...string) {
	t.Helper()

	out, err := runWith(t, configPath, stdin, args...)
	if err != nil || !strings.Contains(out, want) {
		t.Fatalf("up network %s: got %q, %v, want %q", strings.Join(args, " "), out, err, want)
	}
}

func TestSwitchLifecycle(t *testing.T) {
	t.Parallel()

	configPath := filepath.Join(t.TempDir(), "config.yaml")
	credsPath := client.SwitchCredentialsPath(configPath, switchName)

	mustRun(t, configPath, switchSecret+"\n", "Added switch "+switchName+".",
		switchCmd, addCmd, switchName, addressFlag, testIP, ifaceFlag, "lo")

	creds, err := client.LoadSwitchCredentials(credsPath)
	if err != nil || creds == nil || creds.Password != switchSecret {
		t.Fatalf("got %+v, %v, want the password stored", creds, err)
	}

	config, err := os.ReadFile(configPath) //nolint:gosec // A temporary file of the test.
	if err != nil || strings.Contains(string(config), switchSecret) {
		t.Fatalf("got %q, %v, want a configuration without the password", config, err)
	}

	mustRun(t, configPath, "", switchName+"  "+testIP+"  lo         stored", switchCmd, "list")
	mustRun(t, configPath, switchSecret, "Updated switch "+switchName+".",
		switchCmd, addCmd, switchName, addressFlag, "10.0.0.3")
	mustRun(t, configPath, "", "Removed switch "+switchName+".", switchCmd, "remove", switchName)

	_, err = os.Stat(credsPath)
	if !os.IsNotExist(err) {
		t.Fatalf("got %v, want the credentials removed", err)
	}

	mustRun(t, configPath, "", "No switches.", switchCmd, "list")
}

func TestSwitchErrors(t *testing.T) {
	t.Parallel()

	_, err := run(t, switchCmd, addCmd, nsdp.AllDevices, addressFlag, testIP)
	if err == nil || !strings.Contains(err.Error(), `may not be "all"`) {
		t.Fatalf("got %v, want an error for a switch called all", err)
	}

	runErrorTests(t, []errorTest{
		{
			name: "add without address", args: []string{addCmd, switchName},
			wantErr: errNoAddress, wantHint: "Pass the address of the switch with --address.",
		},
		{
			name: "add without password", args: []string{addCmd, switchName, addressFlag, testIP},
			wantErr: errNoPassword, wantHint: pipePasswordHint,
		},
		{
			name: "remove unknown", args: []string{"remove", switchName},
			wantErr: errUnknownSwitch, wantHint: listSwitchesHint,
		},
	})
}

// TestStoredSwitch checks that commands use the interface and password of a
// stored switch. Without them, they would fail before the errors checked.
func TestStoredSwitch(t *testing.T) {
	t.Parallel()

	configPath := filepath.Join(t.TempDir(), "config.yaml")

	_, err := runWith(t, configPath, switchSecret, switchCmd, addCmd, switchName, addressFlag, testIP,
		ifaceFlag, "lo")
	if err != nil {
		t.Fatal(err)
	}

	_, err = runWith(t, configPath, "", switchCmd, getCmd, switchName, "bogus")
	if !errors.Is(err, nsdp.ErrUnknownKey) {
		t.Fatalf("got %v, want %v with the stored interface", err, nsdp.ErrUnknownKey)
	}

	_, err = runWith(t, configPath, "", switchCmd, setCmd, switchName, "portcount=5")
	if !errors.Is(err, nsdp.ErrNotWritable) {
		t.Fatalf("got %v, want %v with the stored interface and password", err, nsdp.ErrNotWritable)
	}
}

func TestPoEStoredSwitch(t *testing.T) {
	t.Parallel()

	fake, device := newPoESwitch(t)
	configPath := filepath.Join(t.TempDir(), "config.yaml")

	_, err := runWith(t, configPath, poePassword, switchCmd, addCmd, switchName, addressFlag, device)
	if err != nil {
		t.Fatal(err)
	}

	out, err := runWith(t, configPath, "", switchCmd, poeCmd, "on", switchName, "2")
	if err != nil || !fake.enabled[2] {
		t.Fatalf("got %q, %v and ports %v, want port 2 on with the stored password", out, err, fake.enabled)
	}
}
