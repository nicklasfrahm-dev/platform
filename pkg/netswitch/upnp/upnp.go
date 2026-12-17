// Package upnp discovers Netgear switches via UPnP, as the firmware of some
// switches, such as the GS308EPP V2, no longer supports NSDP. The switches it
// finds can not be configured.
package upnp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/nicklasfrahm-dev/platform/pkg/netswitch"
)

const (
	// MulticastAddr is the multicast group devices listen on for searches.
	MulticastAddr = "239.255.255.250:1900"
	// NetgearSwitchServer is the token Netgear switches put into the SERVER
	// header of their search responses.
	NetgearSwitchServer = "netgear_switch"
	// DefaultTimeout is how long a scan waits for responses. Devices delay
	// their response randomly by up to one second.
	DefaultTimeout = 1500 * time.Millisecond
)

// describeTimeout is how long fetching a device description may take.
const describeTimeout = 10 * time.Second

// maxPacketSize is the size of the largest search response.
const maxPacketSize = 2048

// search asks every root device to respond within a second.
const search = "M-SEARCH * HTTP/1.1\r\n" +
	"HOST: " + MulticastAddr + "\r\n" +
	"MAN: \"ssdp:discover\"\r\n" +
	"MX: 1\r\n" +
	"ST: upnp:rootdevice\r\n\r\n"

// ErrDescription is returned if a device description can not be fetched.
var ErrDescription = errors.New("fetch device description")

// rootDescription is the subset of the UPnP device description we use.
type rootDescription struct {
	Device struct {
		FriendlyName    string `xml:"friendlyName"`
		ModelName       string `xml:"modelName"`
		FirmwareVersion string `xml:"firmwareVersion"`
		MACAddress      string `xml:"macAddress"`
	} `xml:"device"`
}

// Driver discovers switches via UPnP for netswitch.Scan.
type Driver struct {
	timeout time.Duration
}

// NewDriver returns a driver that waits for responses for the timeout,
// which should be longer than a second.
func NewDriver(timeout time.Duration) *Driver {
	return &Driver{timeout: timeout}
}

// Name returns the name of the driver.
func (d *Driver) Name() string {
	return "upnp"
}

// Scan returns the Netgear switches that respond via UPnP on the network
// interface.
func (d *Driver) Scan(ctx context.Context, ifaceName string) ([]netswitch.Device, error) {
	iface, err := netswitch.Interface(ifaceName)
	if err != nil {
		return nil, fmt.Errorf("get interface: %w", err)
	}

	ctx, cancel := context.WithTimeout(ctx, d.timeout)
	defer cancel()

	return Discover(ctx, iface)
}

// Discover sends an SSDP search from the IPv4 address of the interface and
// returns the Netgear switches that respond before the context is done.
func Discover(ctx context.Context, iface *net.Interface) ([]netswitch.Device, error) {
	locations, err := searchSwitches(ctx, iface)
	if err != nil {
		return nil, err
	}

	devices := make([]netswitch.Device, 0, len(locations))

	// The search ends with the deadline of the context, so the descriptions
	// are fetched without it, each with a timeout of its own.
	for location, addr := range locations {
		device, err := describe(context.WithoutCancel(ctx), location)
		if err != nil {
			return nil, err
		}

		device.IP = addr
		devices = append(devices, *device)
	}

	return devices, nil
}

// searchSwitches returns the IP addresses of the switches that respond to a
// search, keyed by the URL of their description, as devices may respond
// more than once.
func searchSwitches(ctx context.Context, iface *net.Interface) (map[string]net.IP, error) {
	local, err := netswitch.InterfaceIPv4(iface)
	if err != nil {
		return nil, fmt.Errorf("get address: %w", err)
	}

	// Binding to the address of the interface makes the kernel send the
	// multicast search out of that interface instead of the default route.
	var config net.ListenConfig

	conn, err := config.ListenPacket(ctx, "udp4", net.JoinHostPort(local.String(), "0"))
	if err != nil {
		return nil, fmt.Errorf("listen on %s: %w", local, err)
	}

	defer func() { _ = conn.Close() }()

	stop := context.AfterFunc(ctx, func() { _ = conn.SetReadDeadline(time.Now()) })
	defer stop()

	group, err := net.ResolveUDPAddr("udp4", MulticastAddr)
	if err != nil {
		return nil, fmt.Errorf("resolve multicast group: %w", err)
	}

	_, err = conn.WriteTo([]byte(search), group)
	if err != nil {
		return nil, fmt.Errorf("send search: %w", err)
	}

	return receiveLocations(ctx, conn)
}

// receiveLocations returns the IP addresses of the switches whose search
// responses arrive on the connection until the context is done, keyed by the
// URL of their description.
func receiveLocations(ctx context.Context, conn net.PacketConn) (map[string]net.IP, error) {
	locations := make(map[string]net.IP)
	buf := make([]byte, maxPacketSize)

	for {
		size, addr, err := conn.ReadFrom(buf)
		if err != nil {
			return locations, netswitch.ReadError(ctx, err) //nolint:wrapcheck // It wraps the error itself.
		}

		location := switchLocation(buf[:size])

		udpAddr, ok := addr.(*net.UDPAddr)
		if ok && location != "" {
			locations[location] = udpAddr.IP
		}
	}
}

// switchLocation returns the URL of the description of a search response
// from a Netgear switch, or "" for responses of other devices.
func switchLocation(packet []byte) string {
	res, err := http.ReadResponse(bufio.NewReader(bytes.NewReader(packet)), nil)
	if err != nil {
		return ""
	}

	_ = res.Body.Close()

	if !strings.Contains(strings.ToLower(res.Header.Get("Server")), NetgearSwitchServer) {
		return ""
	}

	return res.Header.Get("Location")
}

// describe fetches and decodes the UPnP device description of a device.
func describe(ctx context.Context, location string) (*netswitch.Device, error) {
	ctx, cancel := context.WithTimeout(ctx, describeTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, location, nil)
	if err != nil {
		return nil, fmt.Errorf("%w from %s: %w", ErrDescription, location, err)
	}

	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w from %s: %w", ErrDescription, location, err)
	}

	defer func() { _ = res.Body.Close() }()

	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%w from %s: %s", ErrDescription, location, res.Status)
	}

	var desc rootDescription

	err = xml.NewDecoder(res.Body).Decode(&desc)
	if err != nil {
		return nil, fmt.Errorf("%w from %s: %w", ErrDescription, location, err)
	}

	mac, err := net.ParseMAC(desc.Device.MACAddress)
	if err != nil {
		return nil, fmt.Errorf("%w from %s: %w", ErrDescription, location, err)
	}

	// The friendly name is the configured switch name with the last three
	// bytes of the MAC appended, such as "gs308epp-0001-AC71A8".
	suffix := fmt.Sprintf("-%02X%02X%02X", mac[3], mac[4], mac[5])

	return &netswitch.Device{
		Name:     strings.TrimSuffix(desc.Device.FriendlyName, suffix),
		Model:    desc.Device.ModelName,
		MAC:      mac,
		Firmware: desc.Device.FirmwareVersion,
	}, nil
}
