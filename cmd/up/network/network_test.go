package network

import (
	"bytes"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nicklasfrahm-dev/platform/cmd/up/internal/cli"
	"github.com/nicklasfrahm-dev/platform/pkg/netswitch/nsdp"
)

// run runs `up network` with the args and an empty client configuration, and
// returns its output.
func run(t *testing.T, args ...string) (string, error) {
	t.Helper()

	return runWith(t, filepath.Join(t.TempDir(), "config.yaml"), "", args...)
}

// runWith runs `up network` with the args, the client configuration at
// configPath and stdin, and returns its output.
func runWith(t *testing.T, configPath, stdin string, args ...string) (string, error) {
	t.Helper()

	var out bytes.Buffer

	if len(args) > 0 && args[0] == switchCmd {
		args = append(args, "--config", configPath)
	}

	cmd := RootCommand()
	cmd.SetArgs(args)
	cmd.SetIn(strings.NewReader(stdin))
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SilenceErrors = true
	cmd.SilenceUsage = true

	err := cmd.Execute()

	return out.String(), err
}

func TestKeys(t *testing.T) {
	t.Parallel()

	out, err := run(t, switchCmd, "keys")
	if err != nil {
		t.Fatal(err)
	}

	for _, want := range []string{"ID  ", "0x0003  name", "yes", "0x0C00  portspeeds", "[1:1G 2:Down]"} {
		if !strings.Contains(out, want) {
			t.Fatalf("got %q, want it to contain %q", out, want)
		}
	}
}

// Arguments of the tests of the errors.
const (
	switchCmd = "switch"
	getCmd    = "get"
	setCmd    = "set"
	nameKey   = "name"
	testIP    = "10.0.0.2"
	ifaceFlag = "-i"
	pwFlag    = "-p"
)

// errorTest is a command that must fail with an error and a hint.
type errorTest struct {
	name     string
	args     []string
	wantErr  error
	wantHint string
}

// runErrorTests runs the commands of the tests and checks their errors.
func runErrorTests(t *testing.T, tests []errorTest) {
	t.Helper()

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			_, err := run(t, append([]string{switchCmd}, test.args...)...)
			if !errors.Is(err, test.wantErr) {
				t.Fatalf("got %v, want %v", err, test.wantErr)
			}

			if hint := cli.HintOf(err); hint != test.wantHint {
				t.Fatalf("got hint %q, want %q", hint, test.wantHint)
			}
		})
	}
}

func TestScanErrors(t *testing.T) {
	t.Parallel()

	_, err := run(t, switchCmd, "scan", ifaceFlag, "does-not-exist")
	if err == nil || !strings.Contains(err.Error(), "does-not-exist") {
		t.Fatalf("got %v, want an error for the unknown interface", err)
	}
}

func TestGetErrors(t *testing.T) {
	t.Parallel()

	runErrorTests(t, []errorTest{
		{
			name:     "invalid device",
			args:     []string{getCmd, "switch-0", nameKey, ifaceFlag, "lo"},
			wantErr:  nsdp.ErrInvalidTarget,
			wantHint: targetHint,
		},
		{
			name:     "unknown key",
			args:     []string{getCmd, nsdp.AllDevices, "bogus", ifaceFlag, "lo"},
			wantErr:  nsdp.ErrUnknownKey,
			wantHint: keysHint,
		},
		{
			name:     "authenticated all devices without interface",
			args:     []string{getCmd, nsdp.AllDevices, nameKey, pwFlag, "x"},
			wantErr:  nsdp.ErrAuthAllDevices,
			wantHint: authAllHint,
		},
		{
			name:     "authenticated all devices",
			args:     []string{getCmd, nsdp.AllDevices, nameKey, ifaceFlag, "lo", pwFlag, "x"},
			wantErr:  nsdp.ErrAuthAllDevices,
			wantHint: authAllHint,
		},
	})
}

func TestSetErrors(t *testing.T) {
	t.Parallel()

	runErrorTests(t, []errorTest{
		{
			name:     "without password",
			args:     []string{setCmd, testIP, "name=x", ifaceFlag, "lo"},
			wantErr:  errNoPassword,
			wantHint: noPasswordHint,
		},
		{
			name:     "without equals sign",
			args:     []string{setCmd, testIP, nameKey, ifaceFlag, "lo", pwFlag, "x"},
			wantErr:  errInvalidValue,
			wantHint: invalidValueHint,
		},
		{
			name:     "read-only key",
			args:     []string{setCmd, testIP, "portcount=5", ifaceFlag, "lo", pwFlag, "x"},
			wantErr:  nsdp.ErrNotWritable,
			wantHint: keysHint,
		},
		{
			name:     "invalid value",
			args:     []string{setCmd, testIP, "ip=switch", ifaceFlag, "lo", pwFlag, "x"},
			wantErr:  nsdp.ErrInvalidValue,
			wantHint: invalidValueHint,
		},
		{
			name:    "all devices",
			args:    []string{setCmd, nsdp.AllDevices, "name=x", ifaceFlag, "lo", pwFlag, "x"},
			wantErr: nsdp.ErrWriteAllDevices,
		},
		// Without an interface, invalid writes fail before the switch is
		// located on the network.
		{
			name:     "read-only key without interface",
			args:     []string{setCmd, testIP, "portcount=5", pwFlag, "x"},
			wantErr:  nsdp.ErrNotWritable,
			wantHint: keysHint,
		},
	})
}

func TestParseValues(t *testing.T) {
	t.Parallel()

	values, err := parseValues([]string{"Name=switch-0", "ip=10.0.0.2", "name=a=b"})
	if err != nil {
		t.Fatal(err)
	}

	if len(values) != 2 || values["name"] != "a=b" || values["ip"] != "10.0.0.2" {
		t.Fatalf("got %v, want name=a=b and ip=10.0.0.2", values)
	}
}
