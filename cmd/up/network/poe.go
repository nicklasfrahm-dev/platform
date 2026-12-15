package network

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/nicklasfrahm-dev/platform/cmd/up/internal/cli"
	"github.com/nicklasfrahm-dev/platform/pkg/netswitch/webadmin"
)

// defaultPoETimeout is how long a request to the web interface may take, which
// is slow on switches such as the GS308EPP.
const defaultPoETimeout = 30 * time.Second

// Hints of the errors of the PoE commands.
const (
	poePasswordHint = "Pass the password of the web interface of the switch with --password, or store it " +
		"with `up network switch add`."
	poePortHint      = "List the PoE ports with `up network switch poe status`."
	invalidPortHint  = "Pass ports such as 1 2 or 1,2."
	sessionLimitHint = "The switch may only allow a single web session. Log out of its web interface or " +
		"wait a few minutes."
	loginFailedHint     = "Check the password. The switch locks logins for a while after invalid passwords."
	lockedHint          = "Wait as long as the switch says before trying again, as every try may extend the lock."
	sessionExpiredHint  = "The session of the web interface expired. Run the command again."
	poeDeviceHint       = "Pass the IP address or hostname of the web interface of the switch."
	maxPoEDeviceArgs    = 1
	minPoESwitchArgs    = 2
	poeOn, poeOff       = "on", "off"
	poeStatusCommand    = "status"
	httpScheme          = "http://"
	poeLimitTypeNone    = "0"
	poeLimitTypeClass   = "1"
	poeLimitTypeUser    = "2"
	poeLimitWattsSuffix = " W"
)

var errInvalidPort = errors.New("invalid port")

// newPoECommand returns the commands that show and switch the PoE of the
// ports of a switch.
func newPoECommand(configPath *string) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "poe",
		Short: "Show and switch the PoE of the ports of a switch",
		Long: "Show and switch the PoE of the ports of a Netgear Plus PoE switch, such as the GS308EPP, through its " +
			"web interface, as newer firmware of these switches no longer supports NSDP. Every command logs in with " +
			"the password of the web interface and logs out again, as the switch may only allow a single session.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return cmd.Help()
		},
	}

	cmd.AddCommand(newPoEStatusCommand(configPath), newPoESwitchCommand(configPath, true),
		newPoESwitchCommand(configPath, false))

	return cmd
}

// poeOptions are the flags of the PoE commands.
type poeOptions struct {
	password string
	timeout  time.Duration
	// configPath is the path of the client configuration, which stores the
	// switches.
	configPath *string
}

// addFlags adds the flags of the options to the command.
func (o *poeOptions) addFlags(cmd *cobra.Command) {
	cmd.Flags().StringVarP(&o.password, "password", "p", "", "password of the web interface of the switch")
	cmd.Flags().DurationVarP(&o.timeout, "timeout", "t", defaultPoETimeout, "time every request may take")
}

// session runs run with a session of the web interface of the device. For a
// stored switch, it reuses the stored session and only logs in once the switch
// expired it, as switches may only allow a single session. For other devices,
// it logs in and out again, even if the command is interrupted.
func (o *poeOptions) session(
	cmd *cobra.Command, device string, run func(context.Context, *webadmin.Client) error,
) error {
	resolved, err := resolveDevice(*o.configPath, device)
	if err != nil {
		return err
	}

	password := cmp.Or(o.password, resolved.password)
	if password == "" && resolved.session == "" {
		return cli.NewError(errNoPassword).WithHint(poePasswordHint)
	}

	ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	client := webadmin.NewClient(webadminURL(resolved.address), &http.Client{Timeout: o.timeout})

	if resolved.name != "" {
		return poeError(o.reuseSession(ctx, client, resolved, password, run))
	}

	return poeError(o.oneOffSession(ctx, client, password, run))
}

// reuseSession runs run with the stored session of the switch, and logs in and
// stores the new session if there is none or the switch expired it. Commands
// are idempotent and find an expired session before they change anything, so
// they are run again after the login.
func (o *poeOptions) reuseSession(
	ctx context.Context, client *webadmin.Client, stored device, password string,
	run func(context.Context, *webadmin.Client) error,
) error {
	if stored.session != "" {
		client.Resume(stored.session)

		err := run(ctx, client)
		if !errors.Is(err, webadmin.ErrNotLoggedIn) {
			return err
		}
	}

	if password == "" {
		return cli.NewError(errNoPassword).WithHint(poePasswordHint)
	}

	err := client.Login(ctx, password)
	if err != nil {
		return err //nolint:wrapcheck // poeError adds the hints.
	}

	err = storeSession(*o.configPath, stored.name, client.Session())
	if err != nil {
		return err
	}

	return run(ctx, client)
}

// oneOffSession runs run with a new session, which it ends afterwards, even if
// the command is interrupted.
func (o *poeOptions) oneOffSession(
	ctx context.Context, client *webadmin.Client, password string,
	run func(context.Context, *webadmin.Client) error,
) error {
	err := client.Login(ctx, password)
	if err != nil {
		return err //nolint:wrapcheck // poeError adds the hints.
	}

	defer func() {
		logoutCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), o.timeout)
		defer cancel()

		err := client.Logout(logoutCtx)
		if err != nil {
			slog.Warn("Failed to log out of the web interface of the switch, which may refuse logins until the "+
				"session expires", "error", err)
		}
	}()

	return run(ctx, client)
}

// newLogoutSwitchCommand returns the command that ends the stored session of
// a switch.
func newLogoutSwitchCommand(configPath *string) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "logout NAME",
		Short: "End the stored web session of a switch",
		Long: "End the session of the web interface of the switch stored as NAME, which the PoE commands keep to " +
			"reuse it, as the switch may only allow a single session. This frees the session for the web interface " +
			"in a browser.",
		Args: cobra.ExactArgs(1),
	}

	timeout := cmd.Flags().DurationP("timeout", "t", defaultPoETimeout, "time every request may take")

	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		stored, err := resolveDevice(*configPath, args[0])
		if err != nil {
			return err
		}

		if stored.name == "" {
			return cli.NewError(fmt.Errorf("%w %q", errUnknownSwitch, args[0])).WithHint(listSwitchesHint)
		}

		message := "No session of " + stored.name + " is stored."

		if stored.session != "" {
			client := webadmin.NewClient(webadminURL(stored.address), &http.Client{Timeout: *timeout})
			client.Resume(stored.session)

			// The session stays stored if the switch keeps it, so that it is
			// reused instead of being left open.
			err = client.Logout(cmd.Context())
			if err != nil {
				return poeError(err)
			}

			err = storeSession(*configPath, stored.name, "")
			if err != nil {
				return err
			}

			message = "Logged out of " + stored.name + "."
		}

		_, err = fmt.Fprintln(cmd.OutOrStdout(), cli.NewStyler(cmd.OutOrStdout()).Success(message))

		return err //nolint:wrapcheck // Writing to the output only fails with it.
	}

	return cmd
}

// webadminURL returns the base URL of the web interface at the address.
func webadminURL(address string) string {
	if strings.Contains(address, "://") {
		return address
	}

	return httpScheme + address
}

// newPoEStatusCommand returns the command that shows the PoE of the ports.
func newPoEStatusCommand(configPath *string) *cobra.Command {
	opts := &poeOptions{configPath: configPath}

	cmd := &cobra.Command{
		Use:   poeStatusCommand + " DEVICE",
		Short: "Show the PoE of the ports of a switch",
		Long: "Show the PoE configuration of the ports of the switch whose web interface has the IP address or " +
			"hostname DEVICE. DEVICE may also name a switch stored with `up network switch add`, whose password is " +
			"used unless --password is given.",
		Args: cobra.ExactArgs(maxPoEDeviceArgs),
		RunE: func(cmd *cobra.Command, args []string) error {
			return opts.session(cmd, args[0], func(ctx context.Context, client *webadmin.Client) error {
				ports, err := client.PoEPorts(ctx)
				if err != nil {
					return err //nolint:wrapcheck // poeError adds the hints.
				}

				rows := make([][]string, len(ports))
				for index, port := range ports {
					state := poeOff
					if port.Enabled {
						state = poeOn
					}

					rows[index] = []string{strconv.Itoa(port.ID), orDash(port.Name), state,
						powerModeName(port.PowerMode), priorityName(port.Priority), limitName(port)}
				}

				return printTable(cmd.OutOrStdout(), []string{"PORT", nameColumn, "POE", "MODE", "PRIORITY", "LIMIT"},
					rows)
			})
		},
	}

	opts.addFlags(cmd)

	return cmd
}

// newPoESwitchCommand returns the command that turns the PoE of ports on or
// off.
func newPoESwitchCommand(configPath *string, enabled bool) *cobra.Command {
	opts := &poeOptions{configPath: configPath}

	state := poeOff
	if enabled {
		state = poeOn
	}

	cmd := &cobra.Command{
		Use:   state + " DEVICE PORT...",
		Short: "Turn the PoE of ports of a switch " + state,
		Long: "Turn the PoE of the ports PORT, numbered from 1, of the switch whose web interface has the IP " +
			"address or hostname DEVICE " + state + ", keeping their other PoE settings. DEVICE may also name a " +
			"switch stored with `up network switch add`. Ports that already are " +
			state + " are left as they are. Turning the PoE of a port off cuts the power of the device on it.",
		Args: cobra.MinimumNArgs(minPoESwitchArgs),
		RunE: func(cmd *cobra.Command, args []string) error {
			ports, err := parsePorts(args[1:])
			if err != nil {
				return err
			}

			err = opts.session(cmd, args[0], func(ctx context.Context, client *webadmin.Client) error {
				for _, port := range ports {
					err := client.SetPoE(ctx, port, enabled)
					if err != nil {
						return err //nolint:wrapcheck // poeError adds the hints.
					}
				}

				return nil
			})
			if err != nil {
				return err
			}

			_, err = fmt.Fprintln(cmd.OutOrStdout(), cli.NewStyler(cmd.OutOrStdout()).Success(
				fmt.Sprintf("Turned PoE of port %s of %s %s.", joinInts(ports), args[0], state)))

			return err //nolint:wrapcheck // Writing to the output only fails with it.
		},
	}

	opts.addFlags(cmd)

	return cmd
}

// parsePorts returns the ports of PORT arguments, which may also be lists
// separated by commas.
func parsePorts(args []string) ([]int, error) {
	var ports []int

	for _, arg := range args {
		for field := range strings.SplitSeq(arg, ",") {
			port, err := strconv.Atoi(strings.TrimSpace(field))
			if err != nil || port < 1 {
				return nil, cli.NewError(fmt.Errorf("%w: %q", errInvalidPort, field)).WithHint(invalidPortHint)
			}

			ports = append(ports, port)
		}
	}

	return ports, nil
}

// poeError adds hints to the errors of the web interface.
func poeError(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, webadmin.ErrSessionLimit):
		return cli.NewError(err).WithHint(sessionLimitHint)
	case errors.Is(err, webadmin.ErrLocked):
		return cli.NewError(err).WithHint(lockedHint)
	case errors.Is(err, webadmin.ErrLoginFailed):
		return cli.NewError(err).WithHint(loginFailedHint)
	case errors.Is(err, webadmin.ErrNotLoggedIn):
		return cli.NewError(err).WithHint(sessionExpiredHint)
	case errors.Is(err, webadmin.ErrUnknownPort):
		return cli.NewError(err).WithHint(poePortHint)
	case errors.Is(err, webadmin.ErrUnexpectedPage):
		return cli.NewError(err).WithHint(poeDeviceHint)
	default:
		return cli.NewError(err)
	}
}

// powerModeName returns the name of the PoE power mode of a port.
func powerModeName(mode string) string {
	names := map[string]string{"0": "802.3af", "1": "legacy", "2": "pre-802.3at", "3": "802.3at"}

	return nameOr(names, mode)
}

// priorityName returns the name of the PoE priority of a port.
func priorityName(priority string) string {
	names := map[string]string{"0": "low", "2": "high", "3": "critical"}

	return nameOr(names, priority)
}

// limitName returns the PoE power limit of a port.
func limitName(port webadmin.PoEPort) string {
	switch port.LimitType {
	case poeLimitTypeNone:
		return "none"
	case poeLimitTypeClass:
		return "class"
	case poeLimitTypeUser:
		return port.Limit + poeLimitWattsSuffix
	default:
		return orDash(port.LimitType)
	}
}

// nameOr returns the name of the value, or the value if it has none.
func nameOr(names map[string]string, value string) string {
	if name, ok := names[value]; ok {
		return name
	}

	return orDash(value)
}

// joinInts joins numbers with ", ".
func joinInts(numbers []int) string {
	parts := make([]string, len(numbers))
	for index, number := range numbers {
		parts[index] = strconv.Itoa(number)
	}

	return strings.Join(parts, ", ")
}
