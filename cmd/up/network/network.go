// Package network provides `up network`, which manages the network devices of
// the platform, such as its Netgear switches with `up network switch`.
package network

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/nicklasfrahm-dev/platform/cmd/up/internal/cli"
	"github.com/nicklasfrahm-dev/platform/cmd/up/internal/client"
	"github.com/nicklasfrahm-dev/platform/pkg/netswitch"
	"github.com/nicklasfrahm-dev/platform/pkg/netswitch/nsdp"
	"github.com/nicklasfrahm-dev/platform/pkg/netswitch/upnp"
)

// interfacesCommand is the command that lists the network interfaces.
const interfacesCommand = "up network switch interfaces"

// Headers of the columns of names and network interfaces of tables.
const (
	nameColumn      = "NAME"
	interfaceColumn = "INTERFACE"
)

// Hints of the errors of the commands.
const (
	keysHint        = "List the configuration keys with `up network switch keys`."
	timeoutHint     = "Increase --timeout if the switches are slow to respond."
	targetHint      = "Pass the IP or MAC address of a switch, which `up network switch scan` lists, or \"all\"."
	noInterfaceHint = "Pass the interface of the network of the switches with --interface, which `" +
		interfacesCommand + "` lists."
	noPasswordHint = "Pass the password of the web interface of the switch with --password, or store it with " +
		"`up network switch add`."
	authHint         = "Some switches only answer reads of keys such as their VLANs and ports with --password."
	authAllHint      = "Pass the IP or MAC address of a single switch to authenticate reads."
	invalidValueHint = "Pass values such as name=switch-0."
)

var (
	errNoInterface  = errors.New("no network interface given")
	errNoPassword   = errors.New("no password given")
	errInvalidValue = errors.New("value must be given as KEY=VALUE")
	errNoInterfaces = errors.New("no network interfaces with an IPv4 address are up")
)

// RootCommand returns the commands that manage the network devices.
func RootCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "network",
		Short: "Manage the network devices of the platform",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return cmd.Help()
		},
	}

	cmd.AddCommand(newSwitchCommand())

	return cmd
}

// newSwitchCommand returns the commands that discover and configure the
// Netgear switches.
func newSwitchCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "switch",
		Short: "Discover and configure Netgear switches",
		Long: "Discover Netgear switches via NSDP and UPnP and read and write their configuration via NSDP, the " +
			"Netgear Switch Discovery Protocol, on the network of a local interface. Every operation is sent " +
			"--retries more times and the responses are merged, as switches often miss the first request while " +
			"they resolve the MAC address of the client.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return cmd.Help()
		},
	}

	configPath := client.AddConfigFlag(cmd.PersistentFlags())

	cmd.AddCommand(newScanCommand(), newGetCommand(configPath), newSetCommand(configPath), newKeysCommand(),
		newInterfacesCommand(), newPoECommand(configPath), newAddSwitchCommand(configPath),
		newListSwitchesCommand(configPath), newRemoveSwitchCommand(configPath), newLogoutSwitchCommand(configPath))

	return cmd
}

// switchOptions are the flags of the commands that talk to the switches.
type switchOptions struct {
	iface    string
	timeout  time.Duration
	retries  uint
	password string
	// configPath is the path of the client configuration, which stores the
	// switches.
	configPath *string
}

// resolve returns the address of a DEVICE argument. If it names a stored
// switch, its interface and password are used unless their flags are given.
func (o *switchOptions) resolve(arg string) (string, error) {
	resolved, err := resolveDevice(*o.configPath, arg)
	if err != nil {
		return "", err
	}

	o.iface = cmp.Or(o.iface, resolved.iface)
	o.password = cmp.Or(o.password, resolved.password)

	return resolved.address, nil
}

// addFlags adds the flags of the options to the command.
func (o *switchOptions) addFlags(cmd *cobra.Command) {
	cmd.Flags().StringVarP(&o.iface, "interface", "i", "", "network interface of the network of the switches")
	cmd.Flags().DurationVarP(&o.timeout, "timeout", "t", nsdp.DefaultTimeout, "time every attempt waits for responses")
	cmd.Flags().UintVarP(&o.retries, "retries", "r", nsdp.DefaultRetries, "number of retries of every operation")
}

// addPasswordFlag adds the flag of the password to the command.
func (o *switchOptions) addPasswordFlag(cmd *cobra.Command, usage string) {
	cmd.Flags().StringVarP(&o.password, "password", "p", "", usage)
}

// nsdpOptions returns the options of the NSDP clients.
func (o *switchOptions) nsdpOptions() []nsdp.Option {
	return []nsdp.Option{nsdp.WithTimeout(o.timeout), nsdp.WithRetries(o.retries), nsdp.WithPassword(o.password)}
}

// client returns the NSDP client of the options.
func (o *switchOptions) client() (*nsdp.Client, error) {
	if o.iface == "" {
		return nil, cli.NewError(errNoInterface).WithHint(noInterfaceHint)
	}

	return nsdp.NewClient(o.iface, o.nsdpOptions()...), nil
}

// locate uses the network interface through which the target switch responds
// to an unauthenticated read, unless an interface is given.
func (o *switchOptions) locate(ctx context.Context, target nsdp.Target) error {
	if o.iface != "" {
		return nil
	}

	ifaces, err := netswitch.Interfaces()
	if err != nil {
		return err //nolint:wrapcheck // The error describes the interfaces.
	}

	if len(ifaces) == 0 {
		return errNoInterfaces
	}

	o.iface, err = nsdp.Locate(ctx, ifaces, target, o.nsdpOptions()...)

	return err //nolint:wrapcheck // getError and deviceError add the hints.
}

// get reads the keys of the target switches. Without an interface, every
// switch is read through every interface, while a single switch is located
// first, so that authenticated reads are only sent through one interface.
func (o *switchOptions) get(ctx context.Context, target nsdp.Target, keys []string) ([]nsdp.Device, error) {
	if target.All() && o.password != "" {
		return nil, nsdp.ErrAuthAllDevices
	}

	if o.iface == "" && target.All() {
		ifaces, err := netswitch.Interfaces()
		if err != nil {
			return nil, err //nolint:wrapcheck // The error describes the interfaces.
		}

		return nsdp.GetAll(ctx, ifaces, target, keys, o.nsdpOptions()...) //nolint:wrapcheck // Hints are added.
	}

	err := o.locate(ctx, target)
	if err != nil {
		return nil, err
	}

	client, err := o.client()
	if err != nil {
		return nil, err
	}

	return client.Get(ctx, target, keys) //nolint:wrapcheck // getError adds the hints.
}

// newScanCommand returns the command that discovers the switches.
func newScanCommand() *cobra.Command {
	opts := &switchOptions{}

	cmd := &cobra.Command{
		Use:   "scan",
		Short: "Discover the switches on the network",
		Long: "Discover the switches on the network of the interface, or of every interface that " +
			"`" + interfacesCommand + "` lists in parallel, via NSDP and via UPnP, as newer firmware of some " +
			"switches, such as the GS308EPP V2, no longer supports NSDP. The DRIVER and INTERFACE columns show the " +
			"protocol and the interface that found a switch, and only switches found via NSDP can be configured.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ifaces := []string{opts.iface}
			if opts.iface == "" {
				all, err := netswitch.Interfaces()
				if err != nil {
					return err //nolint:wrapcheck // The error describes the interfaces.
				}

				if len(all) == 0 {
					return errNoInterfaces
				}

				ifaces = all
			}

			devices, err := netswitch.Scan(cmd.Context(), ifaces,
				nsdp.NewDriver(nsdp.WithTimeout(opts.timeout), nsdp.WithRetries(opts.retries)),
				upnp.NewDriver(upnp.DefaultTimeout),
			)
			if len(devices) == 0 {
				return deviceError(err)
			}

			if err != nil {
				slog.Warn("Failed to scan some interfaces", "error", err)
			}

			return printDevices(cmd.OutOrStdout(), devices)
		},
	}

	opts.addFlags(cmd)

	return cmd
}

// printDevices prints the devices found by a scan as a table.
func printDevices(out io.Writer, devices []netswitch.Device) error {
	rows := make([][]string, len(devices))
	for index, device := range devices {
		dhcp := "-"
		if device.DHCP != nil {
			dhcp = strconv.FormatBool(*device.DHCP)
		}

		rows[index] = []string{device.Driver, device.Interface, orDash(device.Name), orDash(device.Model),
			device.MAC.String(), device.IP.String(), dhcp, orDash(device.Firmware)}
	}

	return printTable(out, []string{"DRIVER", interfaceColumn, nameColumn, "MODEL", "MAC", "IP", "DHCP", "FIRMWARE"},
		rows)
}

// newGetCommand returns the command that reads configuration keys.
func newGetCommand(configPath *string) *cobra.Command {
	opts := &switchOptions{configPath: configPath}

	cmd := &cobra.Command{
		Use:   "get DEVICE KEY...",
		Short: "Read configuration keys of switches",
		Long: "Read the configuration keys of the switch with the IP or MAC address DEVICE, or of every switch if " +
			"DEVICE is \"all\". DEVICE may also name a switch stored with `up network switch add`, whose interface " +
			"and password are used. Without an interface, a switch is first located with an unauthenticated read " +
			"through every interface, while \"all\" is read through every interface. `up network switch keys` lists " +
			"the keys. With a password, the reads of a single " +
			"switch are authenticated, which some switches require for keys such as their VLANs and ports. A " +
			"switch locks itself for 30 minutes after the third invalid password in a row.",
		Args: cobra.MinimumNArgs(2), //nolint:mnd // A device and a key.
		RunE: func(cmd *cobra.Command, args []string) error {
			address, err := opts.resolve(args[0])
			if err != nil {
				return err
			}

			target, err := parseTarget(address)
			if err != nil {
				return err
			}

			recordTypes := make([]*nsdp.RecordType, len(args)-1)
			header := make([]string, len(recordTypes))

			for index, key := range args[1:] {
				recordTypes[index], err = nsdp.LookupRecordType(key)
				if err != nil {
					return cli.NewError(err).WithHint(keysHint)
				}

				header[index] = strings.ToUpper(recordTypes[index].Name)
			}

			devices, err := opts.get(cmd.Context(), target, args[1:])
			if err != nil {
				return getError(err, opts.password != "")
			}

			rows := make([][]string, len(devices))
			for i, device := range devices {
				for _, recordType := range recordTypes {
					rows[i] = append(rows[i], recordType.Value(&device))
				}
			}

			return printTable(cmd.OutOrStdout(), header, rows)
		},
	}

	opts.addFlags(cmd)
	opts.addPasswordFlag(cmd, "password of the web interface of the switch, to authenticate the reads")

	return cmd
}

// newSetCommand returns the command that writes configuration keys.
func newSetCommand(configPath *string) *cobra.Command {
	opts := &switchOptions{configPath: configPath}

	cmd := &cobra.Command{
		Use:   "set DEVICE KEY=VALUE...",
		Short: "Write configuration keys of a switch",
		Long: "Write the configuration keys of the switch with the IP or MAC address DEVICE, authenticated with " +
			"the password of its web interface. DEVICE may also name a switch stored with `up network switch add`, " +
			"whose interface and password are used. Without an interface, the switch is first located with an " +
			"unauthenticated read through every interface, and written through the one it responds on. The " +
			"WRITABLE column of `up network switch keys` shows the keys " +
			"that can be written. A switch locks itself for 30 minutes after the third invalid password in a row.",
		Args: cobra.MinimumNArgs(2), //nolint:mnd // A device and a value.
	}

	opts.addFlags(cmd)
	opts.addPasswordFlag(cmd, "password of the web interface of the switch")

	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		address, err := opts.resolve(args[0])
		if err != nil {
			return err
		}

		if opts.password == "" {
			return cli.NewError(errNoPassword).WithHint(noPasswordHint)
		}

		target, err := parseTarget(address)
		if err != nil {
			return err
		}

		values, err := parseValues(args[1:])
		if err != nil {
			return err
		}

		err = opts.set(cmd.Context(), target, values)
		if err != nil {
			return deviceError(err)
		}

		keys := slices.Sorted(maps.Keys(values))

		_, err = fmt.Fprintln(cmd.OutOrStdout(),
			cli.NewStyler(cmd.OutOrStdout()).Success(fmt.Sprintf("Wrote %s to %s.", strings.Join(keys, ", "), args[0])))

		return err //nolint:wrapcheck // Writing to the output only fails with it.
	}

	return cmd
}

// newKeysCommand returns the command that lists the configuration keys.
func newKeysCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "keys",
		Short: "List the configuration keys of the switches",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			recordTypes := nsdp.RecordTypes()

			rows := make([][]string, len(recordTypes))
			for index, recordType := range recordTypes {
				writable := "no"
				if recordType.Writable() {
					writable = "yes"
				}

				rows[index] = []string{fmt.Sprintf("0x%04X", uint16(recordType.ID)), recordType.Name, recordType.Example,
					writable}
			}

			return printTable(cmd.OutOrStdout(), []string{"ID", nameColumn, "EXAMPLE", "WRITABLE"}, rows)
		},
	}
}

// newInterfacesCommand returns the command that lists the network interfaces
// the other commands can use.
func newInterfacesCommand() *cobra.Command {
	return &cobra.Command{
		Use:     "interfaces",
		Aliases: []string{"if"},
		Short:   "List the network interfaces to reach the switches through",
		Long: "List the network interfaces that are up and have a MAC and an IPv4 address, which the other " +
			"commands need to reach the switches.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			names, err := netswitch.Interfaces()
			if err != nil {
				return err //nolint:wrapcheck // The error describes the interfaces.
			}

			rows := make([][]string, 0, len(names))

			for _, name := range names {
				iface, err := net.InterfaceByName(name)
				if err != nil {
					continue
				}

				ip, err := netswitch.InterfaceIPv4(iface)
				if err != nil {
					continue
				}

				rows = append(rows, []string{iface.Name, iface.HardwareAddr.String(), ip.String()})
			}

			if len(rows) == 0 {
				return errNoInterfaces
			}

			return printTable(cmd.OutOrStdout(), []string{interfaceColumn, "MAC", "IP"}, rows)
		},
	}
}

// parseTarget returns the target of the DEVICE argument.
func parseTarget(device string) (nsdp.Target, error) {
	target, err := nsdp.ParseTarget(device)
	if err != nil {
		return nsdp.Target{}, cli.NewError(err).WithHint(targetHint)
	}

	return target, nil
}

// set writes the values to the target switch. Without an interface, it is
// located first, so that the write is only sent through one interface, and
// invalid writes fail before that.
func (o *switchOptions) set(ctx context.Context, target nsdp.Target, values map[string]string) error {
	err := validateWrite(target, values)
	if err != nil {
		return err
	}

	err = o.locate(ctx, target)
	if err != nil {
		return err
	}

	client, err := o.client()
	if err != nil {
		return err
	}

	_, err = client.Set(ctx, target, values)

	return err //nolint:wrapcheck // deviceError adds the hints.
}

// validateWrite checks that the values can be written to the target.
func validateWrite(target nsdp.Target, values map[string]string) error {
	if target.All() {
		return nsdp.ErrWriteAllDevices
	}

	for key, text := range values {
		recordType, err := nsdp.LookupRecordType(key)
		if err != nil {
			return err //nolint:wrapcheck // deviceError adds the hints.
		}

		_, err = recordType.Encode(text)
		if err != nil {
			return err //nolint:wrapcheck // deviceError adds the hints.
		}
	}

	return nil
}

// parseValues returns the values of KEY=VALUE arguments by their key in
// lowercase.
func parseValues(args []string) (map[string]string, error) {
	values := make(map[string]string, len(args))

	for _, arg := range args {
		key, value, ok := strings.Cut(arg, "=")
		if !ok || key == "" {
			return nil, cli.NewError(fmt.Errorf("%w: %q", errInvalidValue, arg)).WithHint(invalidValueHint)
		}

		values[strings.ToLower(key)] = value
	}

	return values, nil
}

// getError adds hints to the errors of reads, which are authenticated if a
// password is given.
func getError(err error, authenticated bool) error {
	switch {
	case errors.Is(err, nsdp.ErrAuthAllDevices):
		return cli.NewError(err).WithHint(authAllHint)
	case errors.Is(err, nsdp.ErrOperationFailed) && !authenticated:
		return cli.NewError(err).WithHint(authHint)
	default:
		return deviceError(err)
	}
}

// deviceError adds hints to the errors of the operations with the switches.
func deviceError(err error) error {
	switch {
	case errors.Is(err, netswitch.ErrNoDevicesFound), errors.Is(err, nsdp.ErrWriteNotAcknowledged):
		return cli.NewError(err).WithHint(timeoutHint)
	case errors.Is(err, nsdp.ErrUnknownKey), errors.Is(err, nsdp.ErrNotWritable):
		return cli.NewError(err).WithHint(keysHint)
	case errors.Is(err, nsdp.ErrInvalidValue):
		return cli.NewError(err).WithHint(invalidValueHint)
	default:
		return cli.NewError(err)
	}
}

// printTable prints the rows below the header as aligned columns. Escape
// sequences would break the alignment of the columns, so only the aligned
// header is styled.
func printTable(out io.Writer, header []string, rows [][]string) error {
	var buf bytes.Buffer

	table := tabwriter.NewWriter(&buf, 0, 0, 2, ' ', 0) //nolint:mnd // Column padding.
	_, _ = fmt.Fprintln(table, strings.Join(header, "\t"))

	for _, row := range rows {
		_, _ = fmt.Fprintln(table, strings.Join(row, "\t"))
	}

	_ = table.Flush()

	head, body, _ := strings.Cut(buf.String(), "\n")

	_, err := fmt.Fprintf(out, "%s\n%s", cli.NewStyler(out).Muted(head), body)

	return err //nolint:wrapcheck // Writing to the output only fails with it.
}

// orDash returns "-" for an empty value.
func orDash(value string) string {
	if value == "" {
		return "-"
	}

	return value
}
