package client

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"slices"
)

// switchCredentialsDir holds the credentials of the switches in the
// credentials directory.
const switchCredentialsDir = "switches"

// allSwitches is the device argument that addresses every switch, which no
// switch may be called.
const allSwitches = "all"

var (
	errSwitchName = errors.New(
		"switch names may only contain letters, digits, dots, dashes, underscores, colons and brackets",
	)
	errSwitchNameAddress = errors.New(`switch names may not be "all", an IP address or a MAC address`)
)

// Switch is a network switch added with `up network switch add`. Its
// password is stored in its credentials.
type Switch struct {
	// Name identifies the switch in the place of its address.
	Name string `yaml:"name"`
	// Address is the IP address, hostname or MAC address of the switch.
	Address string `yaml:"address"`
	// Interface is the network interface the switch is reached through via
	// NSDP, if any.
	Interface string `yaml:"interface,omitempty"`
}

// SwitchCredentials are the credentials of a switch.
type SwitchCredentials struct {
	// Password is the password of the web interface of the switch, which
	// also authenticates NSDP.
	Password string `json:"password"`
	// Session is the session of the web interface of the switch, which is
	// reused until it expires, as switches may only allow a single one.
	Session string `json:"session,omitempty"`
}

// LookupSwitch returns the index of the switch called name, or -1.
func (c *Config) LookupSwitch(name string) int {
	return slices.IndexFunc(c.Switches, func(entry Switch) bool { return entry.Name == name })
}

// Switch returns the switch called name, if there is one.
func (c *Config) Switch(name string) (Switch, bool) {
	i := c.LookupSwitch(name)
	if i < 0 {
		return Switch{}, false
	}

	return c.Switches[i], true
}

// UpsertSwitch adds the switch or replaces the one with the same name. It
// reports whether a switch was replaced.
func (c *Config) UpsertSwitch(added Switch) bool {
	if i := c.LookupSwitch(added.Name); i >= 0 {
		c.Switches[i] = added

		return true
	}

	c.Switches = append(c.Switches, added)

	return false
}

// RemoveSwitch removes the switch called name. It reports whether there was
// one.
func (c *Config) RemoveSwitch(name string) bool {
	i := c.LookupSwitch(name)
	if i < 0 {
		return false
	}

	c.Switches = slices.Delete(c.Switches, i, i+1)

	return true
}

// ValidateSwitchName checks that name can name a switch and its credentials,
// and cannot be mistaken for the address of a switch.
func ValidateSwitchName(name string) error {
	if !serverName.MatchString(name) {
		return fmt.Errorf("%w: %q", errSwitchName, name)
	}

	_, macErr := net.ParseMAC(name)
	if name == allSwitches || net.ParseIP(name) != nil || macErr == nil {
		return fmt.Errorf("%w: %q", errSwitchNameAddress, name)
	}

	return nil
}

// SwitchCredentialsPath returns the path of the credentials of the switch
// called name. Names are validated when switches are added.
func SwitchCredentialsPath(configPath, name string) string {
	return filepath.Join(filepath.Dir(configPath), credentialsDir, switchCredentialsDir, name+".json")
}

// LoadSwitchCredentials reads the credentials at path, or returns nil if
// there are none.
func LoadSwitchCredentials(path string) (*SwitchCredentials, error) {
	data, err := os.ReadFile(path) //nolint:gosec // The path is derived from the client configuration.
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil //nolint:nilnil // Missing credentials are valid.
	}

	if err != nil {
		return nil, fmt.Errorf("failed to read switch credentials: %w", err)
	}

	creds := &SwitchCredentials{}

	err = json.Unmarshal(data, creds)
	if err != nil {
		return nil, fmt.Errorf("failed to parse switch credentials %s: %w", path, err)
	}

	return creds, nil
}

// Save writes the credentials to path, which only the user may read.
func (c *SwitchCredentials) Save(path string) error {
	data, err := json.MarshalIndent(c, "", "  ") //nolint:gosec // The file stores credentials.
	if err != nil {
		return fmt.Errorf("failed to encode switch credentials: %w", err)
	}

	return writePrivateFile(path, data)
}

// RemoveSwitchCredentials deletes the credentials at path, if there are any.
func RemoveSwitchCredentials(path string) error {
	err := os.Remove(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("failed to remove switch credentials: %w", err)
	}

	return nil
}
