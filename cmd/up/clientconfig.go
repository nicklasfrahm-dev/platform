package main

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"

	"github.com/spf13/pflag"

	"gopkg.in/yaml.v3"

	"github.com/nicklasfrahm-dev/platform/pkg/discovery"
)

// clientConfigFile is the path of the configuration of the client, relative
// to the user configuration directory, such as ~/.config on Linux.
const clientConfigFile = "up/config.yaml"

// clientConfigDirMode only lets the user read the configuration directory.
const clientConfigDirMode = 0o700

var (
	errUnknownServer = errors.New("unknown server")
	errNoServer      = errors.New("no server is used")
	errServerName    = errors.New(
		"server names may only contain letters, digits, dots, dashes, underscores, colons and brackets",
	)
)

// serverName matches the names of servers, which also name their credentials,
// such as up.example.com, localhost:8080 or [::1]:8080. Slashes are not
// allowed, so that names cannot point outside of the credentials directory.
var serverName = regexp.MustCompile(`^[A-Za-z0-9\[][A-Za-z0-9._:\[\]-]*$`)

// clientConfig is the configuration of the client. It lists the servers that
// were added with `up config add` and the one that is used.
type clientConfig struct {
	// Current is the name of the server that is used.
	Current string `yaml:"current,omitempty"`
	// Servers are the servers that were added.
	Servers []server `yaml:"servers,omitempty"`
}

// server is a server added with `up config add`.
type server struct {
	// Name identifies the server in `up config use`.
	Name string `yaml:"name"`
	// URL is the base URL of the server.
	URL string `yaml:"url"`
	// Config is the spec of the client configuration, as pulled from the
	// server.
	Config discovery.ClientConfigurationSpec `yaml:"config"`
}

// defaultClientConfigPath returns the path of the configuration of the
// client in the user configuration directory.
func defaultClientConfigPath() string {
	dir, err := os.UserConfigDir()
	if err != nil {
		// Fall back to a relative path, which is still a valid flag default.
		return filepath.FromSlash(clientConfigFile)
	}

	return filepath.Join(dir, filepath.FromSlash(clientConfigFile))
}

// loadClientConfig reads the configuration of the client from path. A
// missing file is an empty configuration.
func loadClientConfig(path string) (*clientConfig, error) {
	data, err := os.ReadFile(path) //nolint:gosec // The path is chosen by the user.
	if errors.Is(err, fs.ErrNotExist) {
		return &clientConfig{}, nil
	}

	if err != nil {
		return nil, fmt.Errorf("failed to read client configuration: %w", err)
	}

	cfg := &clientConfig{}

	err = yaml.Unmarshal(data, cfg)
	if err != nil {
		return nil, fmt.Errorf("failed to parse client configuration %s: %w", path, err)
	}

	return cfg, nil
}

// save writes the configuration to path. It replaces the file atomically and
// only the user may read it.
func (c *clientConfig) save(path string) error {
	data, err := marshalYAML(c)
	if err != nil {
		return fmt.Errorf("failed to encode client configuration: %w", err)
	}

	return writePrivateFile(path, data)
}

// marshalYAML encodes value as YAML indented by two spaces, like Kubernetes
// manifests.
func marshalYAML(value any) ([]byte, error) {
	var buf bytes.Buffer

	encoder := yaml.NewEncoder(&buf)
	encoder.SetIndent(2) //nolint:mnd // The indentation of Kubernetes manifests.

	err := encoder.Encode(value)
	if err != nil {
		return nil, fmt.Errorf("failed to encode YAML: %w", err)
	}

	err = encoder.Close()
	if err != nil {
		return nil, fmt.Errorf("failed to encode YAML: %w", err)
	}

	return buf.Bytes(), nil
}

// lookup returns the index of the server called name, or -1.
func (c *clientConfig) lookup(name string) int {
	return slices.IndexFunc(c.Servers, func(entry server) bool { return entry.Name == name })
}

// upsert adds the server or replaces the one with the same name. It reports
// whether a server was replaced.
func (c *clientConfig) upsert(added server) bool {
	if i := c.lookup(added.Name); i >= 0 {
		c.Servers[i] = added

		return true
	}

	c.Servers = append(c.Servers, added)

	return false
}

// server returns the server called name, or the current one if name is
// empty.
func (c *clientConfig) server(name string) (server, error) {
	name = cmp.Or(name, c.Current)
	if name == "" {
		return server{}, newCLIError(errNoServer).WithHint("Add a server with `up config add`.")
	}

	i := c.lookup(name)
	if i < 0 {
		return server{}, unknownServer(name)
	}

	return c.Servers[i], nil
}

// unknownServer returns the error for a server called name that is not
// configured.
func unknownServer(name string) error {
	return newCLIError(fmt.Errorf("%w %q", errUnknownServer, name)).WithHint("Add it with `up config add`.")
}

// validateServerName checks that name can name a server and its credentials.
func validateServerName(name string) error {
	if !serverName.MatchString(name) {
		return fmt.Errorf("%w: %q", errServerName, name)
	}

	return nil
}

// addConfigFlag adds the --config flag, which selects the client
// configuration.
func addConfigFlag(flags *pflag.FlagSet) *string {
	return flags.String("config", defaultClientConfigPath(), "path of the client configuration")
}

// use makes the server called name the current one.
func (c *clientConfig) use(name string) error {
	if c.lookup(name) < 0 {
		return unknownServer(name)
	}

	c.Current = name

	return nil
}
