package client

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// testPassword is the password of the switches of the tests.
const testPassword = "secret"

func TestValidateSwitchName(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		wantErr error
	}{
		{name: "gs308epp-0001"},
		{name: "../escape", wantErr: errSwitchName},
		{name: "a/b", wantErr: errSwitchName},
		{name: "all", wantErr: errSwitchNameAddress},
		{name: "172.16.0.2", wantErr: errSwitchNameAddress},
		{name: "c8:9e:43:ac:71:a8", wantErr: errSwitchNameAddress},
	}

	for _, test := range tests {
		err := ValidateSwitchName(test.name)
		if !errors.Is(err, test.wantErr) {
			t.Fatalf("ValidateSwitchName(%q) = %v, want %v", test.name, err, test.wantErr)
		}
	}
}

func TestConfigSwitches(t *testing.T) {
	t.Parallel()

	cfg := &Config{}

	if cfg.UpsertSwitch(Switch{Name: "a", Address: "10.0.0.1"}) {
		t.Fatal("got a replaced switch, want an added one")
	}

	if !cfg.UpsertSwitch(Switch{Name: "a", Address: "10.0.0.2"}) {
		t.Fatal("got an added switch, want a replaced one")
	}

	entry, ok := cfg.Switch("a")
	if !ok || entry.Address != "10.0.0.2" || len(cfg.Switches) != 1 {
		t.Fatalf("got %+v, want switch a at 10.0.0.2", cfg.Switches)
	}

	if !cfg.RemoveSwitch("a") || cfg.RemoveSwitch("a") || len(cfg.Switches) != 0 {
		t.Fatalf("got %+v, want switch a removed once", cfg.Switches)
	}
}

func TestSwitchCredentials(t *testing.T) {
	t.Parallel()

	configPath := filepath.Join(t.TempDir(), "config.yaml")
	path := SwitchCredentialsPath(configPath, "a")

	creds, err := LoadSwitchCredentials(path)
	if err != nil || creds != nil {
		t.Fatalf("got %+v, %v, want no credentials", creds, err)
	}

	err = (&SwitchCredentials{Password: testPassword}).Save(path)
	if err != nil {
		t.Fatal(err)
	}

	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("got %v, %v, want a file only the user may read", info, err)
	}

	creds, err = LoadSwitchCredentials(path)
	if err != nil || creds == nil || creds.Password != testPassword {
		t.Fatalf("got %+v, %v, want the password", creds, err)
	}
}

func TestRemoveSwitchCredentials(t *testing.T) {
	t.Parallel()

	path := SwitchCredentialsPath(filepath.Join(t.TempDir(), "config.yaml"), "a")

	err := (&SwitchCredentials{Password: testPassword}).Save(path)
	if err != nil {
		t.Fatal(err)
	}

	err = RemoveSwitchCredentials(path)
	if err != nil {
		t.Fatal(err)
	}

	err = RemoveSwitchCredentials(path)
	if err != nil {
		t.Fatalf("got %v, want no error for missing credentials", err)
	}
}
