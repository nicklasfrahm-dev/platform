package network

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/nicklasfrahm-dev/platform/cmd/up/internal/cli"
	"github.com/nicklasfrahm-dev/platform/cmd/up/internal/client"
)

// maxPasswordSize limits the password read from stdin.
const maxPasswordSize = 1 << 10

// Hints of the errors of the commands that manage the stored switches.
const (
	listSwitchesHint = "List the switches with `up network switch list`."
	pipePasswordHint = "Pipe the password to stdin, such as `up network switch add NAME --address ADDRESS < " +
		"password.txt`, or run the command in a terminal to be prompted."
	addSwitchHint = "Store the switch and its password with `up network switch add`, or pass --password."
)

var (
	errUnknownSwitch = errors.New("unknown switch")
	errNoAddress     = errors.New("no address given")
)

// device is a DEVICE argument with what the client configuration stores for
// it, if it names a stored switch.
type device struct {
	// name is the name of the stored switch, or empty.
	name string
	// address is the address of the stored switch, or the argument itself.
	address string
	// iface, password and session are the stored ones, or empty.
	iface    string
	password string
	session  string
}

// resolveDevice returns the device of a DEVICE argument, which may name a
// switch stored in the client configuration at configPath.
func resolveDevice(configPath, arg string) (device, error) {
	cfg, err := client.LoadConfig(configPath)
	if err != nil {
		return device{}, err
	}

	entry, ok := cfg.Switch(arg)
	if !ok {
		return device{address: arg}, nil
	}

	creds, err := client.LoadSwitchCredentials(client.SwitchCredentialsPath(configPath, entry.Name))
	if err != nil {
		return device{}, err
	}

	resolved := device{name: entry.Name, address: entry.Address, iface: entry.Interface}
	if creds != nil {
		resolved.password = creds.Password
		resolved.session = creds.Session
	}

	return resolved, nil
}

// storeSession stores the session of the web interface of the switch called
// name, or removes it if session is empty.
func storeSession(configPath, name, session string) error {
	path := client.SwitchCredentialsPath(configPath, name)

	creds, err := client.LoadSwitchCredentials(path)
	if err != nil {
		return err
	}

	if creds == nil {
		creds = &client.SwitchCredentials{}
	}

	creds.Session = session

	return creds.Save(path)
}

// newAddSwitchCommand returns the command that stores a switch and its
// password.
func newAddSwitchCommand(configPath *string) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "add NAME",
		Short: "Store a switch and its password",
		Long: "Store the switch called NAME in the client configuration, so that the other commands accept NAME " +
			"in the place of its address and use its interface and password unless --interface or --password are " +
			"given. The password of the web interface of the switch is prompted for without echoing it if stdin " +
			"is a terminal, and read from stdin otherwise. It is stored in a file next to the client " +
			"configuration that only the user may read. Adding a stored switch again replaces it.",
		Args: cobra.ExactArgs(1),
	}

	address := cmd.Flags().String("address", "", "IP address, hostname or MAC address of the switch")
	iface := cmd.Flags().StringP("interface", "i", "", "network interface to reach the switch through via NSDP")

	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		return storeSwitch(cmd, *configPath, client.Switch{Name: args[0], Address: *address, Interface: *iface})
	}

	return cmd
}

// storeSwitch stores the switch in the client configuration at configPath and
// the password it reads in its credentials.
func storeSwitch(cmd *cobra.Command, configPath string, entry client.Switch) error {
	err := client.ValidateSwitchName(entry.Name)
	if err != nil {
		return cli.NewError(err)
	}

	if entry.Address == "" {
		return cli.NewError(errNoAddress).WithHint("Pass the address of the switch with --address.")
	}

	cfg, err := client.LoadConfig(configPath)
	if err != nil {
		return err
	}

	password, err := readPassword(cmd.InOrStdin(), cmd.ErrOrStderr(), entry.Name)
	if err != nil {
		return err
	}

	path := client.SwitchCredentialsPath(configPath, entry.Name)

	session, err := keptSession(cfg, path, entry)
	if err != nil {
		return err
	}

	// The password is stored first, so that a switch is never stored without
	// the password it was added with.
	creds := &client.SwitchCredentials{Password: password, Session: session}

	err = creds.Save(path)
	if err != nil {
		return err
	}

	verb := "Added"
	if cfg.UpsertSwitch(entry) {
		verb = "Updated"
	}

	err = cfg.Save(configPath)
	if err != nil {
		return err
	}

	_, err = fmt.Fprintln(cmd.OutOrStdout(),
		cli.NewStyler(cmd.OutOrStdout()).Success(fmt.Sprintf("%s switch %s.", verb, entry.Name)))

	return err //nolint:wrapcheck // Writing to the output only fails with it.
}

// keptSession returns the stored session of a switch that is added again at
// the same address, which stays valid, so that it is kept instead of being
// left open on the switch.
func keptSession(cfg *client.Config, path string, entry client.Switch) (string, error) {
	previous, ok := cfg.Switch(entry.Name)
	if !ok || previous.Address != entry.Address {
		return "", nil
	}

	creds, err := client.LoadSwitchCredentials(path)
	if err != nil || creds == nil {
		return "", err
	}

	return creds.Session, nil
}

// newListSwitchesCommand returns the command that lists the stored switches.
func newListSwitchesCommand(configPath *string) *cobra.Command {
	return &cobra.Command{
		Use:     "list",
		Aliases: []string{"ls"},
		Short:   "List the stored switches",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := client.LoadConfig(*configPath)
			if err != nil {
				return err
			}

			if len(cfg.Switches) == 0 {
				_, err = fmt.Fprintln(cmd.OutOrStdout(), "No switches. Add one with `up network switch add`.")

				return err //nolint:wrapcheck // Writing to the output only fails with it.
			}

			rows := make([][]string, len(cfg.Switches))
			for index, entry := range cfg.Switches {
				creds, err := client.LoadSwitchCredentials(client.SwitchCredentialsPath(*configPath, entry.Name))
				if err != nil {
					return err
				}

				password := "-"
				if creds != nil && creds.Password != "" {
					password = "stored"
				}

				rows[index] = []string{entry.Name, entry.Address, orDash(entry.Interface), password}
			}

			return printTable(cmd.OutOrStdout(), []string{nameColumn, "ADDRESS", interfaceColumn, "PASSWORD"}, rows)
		},
	}
}

// newRemoveSwitchCommand returns the command that removes a stored switch.
func newRemoveSwitchCommand(configPath *string) *cobra.Command {
	return &cobra.Command{
		Use:     "remove NAME",
		Aliases: []string{"rm"},
		Short:   "Remove a stored switch and its password",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			name := args[0]

			cfg, err := client.LoadConfig(*configPath)
			if err != nil {
				return err
			}

			if !cfg.RemoveSwitch(name) {
				return cli.NewError(fmt.Errorf("%w %q", errUnknownSwitch, name)).WithHint(listSwitchesHint)
			}

			err = cfg.Save(*configPath)
			if err != nil {
				return err
			}

			err = client.RemoveSwitchCredentials(client.SwitchCredentialsPath(*configPath, name))
			if err != nil {
				return err
			}

			_, err = fmt.Fprintln(cmd.OutOrStdout(),
				cli.NewStyler(cmd.OutOrStdout()).Success(fmt.Sprintf("Removed switch %s.", name)))

			return err //nolint:wrapcheck // Writing to the output only fails with it.
		},
	}
}

// readPassword prompts for the password of the switch without echoing it if
// stdin is a terminal, and reads all of stdin otherwise.
func readPassword(stdin io.Reader, prompt io.Writer, name string) (string, error) {
	if file, ok := stdin.(*os.File); ok && cli.IsTerminal(file) {
		_, _ = fmt.Fprintf(prompt, "Password of %s (hidden): ", name)

		password, err := term.ReadPassword(int(file.Fd()))

		_, _ = fmt.Fprintln(prompt)

		if err != nil {
			return "", fmt.Errorf("failed to read password: %w", err)
		}

		if len(password) == 0 {
			return "", cli.NewError(errNoPassword).WithHint("Type the password of " + name + " and press Enter.")
		}

		return string(password), nil
	}

	data, err := io.ReadAll(io.LimitReader(stdin, maxPasswordSize))
	if err != nil {
		return "", fmt.Errorf("failed to read password from stdin: %w", err)
	}

	password := strings.TrimSuffix(strings.TrimSuffix(string(data), "\n"), "\r")
	if password == "" {
		return "", cli.NewError(errNoPassword).WithHint(pipePasswordHint)
	}

	return password, nil
}
