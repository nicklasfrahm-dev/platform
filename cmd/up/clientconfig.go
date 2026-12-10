package main

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"

	"gopkg.in/yaml.v3"

	"github.com/nicklasfrahm-dev/platform/pkg/discovery"
)

// clientConfigFile is the path of the configuration of the client, relative
// to the user configuration directory, such as ~/.config on Linux.
const clientConfigFile = "up/config.yaml"

// clientConfigDirMode only lets the user read the configuration directory.
const clientConfigDirMode = 0o700

var errUnknownServer = errors.New("unknown server")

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

	dir := filepath.Dir(path)

	err = os.MkdirAll(dir, clientConfigDirMode)
	if err != nil {
		return fmt.Errorf("failed to create configuration directory: %w", err)
	}

	tmp, err := os.CreateTemp(dir, ".config-*.yaml")
	if err != nil {
		return fmt.Errorf("failed to create client configuration: %w", err)
	}

	defer func() { _ = os.Remove(tmp.Name()) }()

	_, err = tmp.Write(data)
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}

	if err != nil {
		return fmt.Errorf("failed to write client configuration: %w", err)
	}

	err = os.Rename(tmp.Name(), path)
	if err != nil {
		return fmt.Errorf("failed to save client configuration: %w", err)
	}

	return nil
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

// use makes the server called name the current one.
func (c *clientConfig) use(name string) error {
	if c.lookup(name) < 0 {
		return fmt.Errorf("%w %q, add it with `up config add`", errUnknownServer, name)
	}

	c.Current = name

	return nil
}
