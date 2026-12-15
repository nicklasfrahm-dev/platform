// Package nsdp implements the Netgear Switch Discovery Protocol, which reads
// and writes the configuration of Netgear smart switches via UDP broadcasts.
//
// Reference: https://en.wikipedia.org/wiki/Netgear_Switch_Discovery_Protocol
package nsdp

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"sort"
	"sync"
	"time"

	"github.com/nicklasfrahm-dev/platform/pkg/netswitch"
)

const (
	// ClientPort is the port the client sends from and receives on.
	ClientPort = 63321
	// ServerPort is the port the switches receive on.
	ServerPort = 63322
	// DefaultTimeout is how long an attempt waits for responses.
	DefaultTimeout = 100 * time.Millisecond
	// DefaultRetries is how often an operation is retried. Switches often
	// miss the first request while they resolve the MAC of the client.
	DefaultRetries = 1
	// AllDevices is the target that addresses every switch.
	AllDevices = "all"
)

// maxPacketSize is the size of the largest response.
const maxPacketSize = 1500

// Result codes of the responses of the switches.
const (
	resultInvalidRecordLength     uint16 = 0x0400
	resultInvalidPassword         uint16 = 0x0D00
	resultInvalidPasswordLockdown uint16 = 0x0E00
)

var (
	// ErrInvalidTarget is returned if a target is not "all", an IP or a MAC.
	ErrInvalidTarget = errors.New("device must be a MAC address, an IP address or \"all\"")
	// ErrInvalidResponse is returned if a response can not be decoded.
	ErrInvalidResponse = errors.New("invalid response")
	// ErrInvalidRecordLength is returned if a switch rejects the length of a record.
	ErrInvalidRecordLength = errors.New("invalid record length")
	// ErrInvalidPassword is returned if a switch rejects the password.
	ErrInvalidPassword = errors.New("invalid password")
	// ErrInvalidPasswordLockdown is returned if a switch locks itself for 30
	// minutes after the third invalid password in a row.
	ErrInvalidPasswordLockdown = errors.New("device locked due to too many invalid password attempts")
	// ErrOperationFailed is returned for other non-zero result codes.
	ErrOperationFailed = errors.New("operation failed")
	// ErrWriteAllDevices is returned for writes to every switch.
	ErrWriteAllDevices = errors.New("writing to all devices is not supported")
	// ErrAuthAllDevices is returned for authenticated reads of every switch,
	// as the password is encrypted for a single switch.
	ErrAuthAllDevices = errors.New("authenticated reads of all devices are not supported")
	// ErrNoPassword is returned for writes without a password.
	ErrNoPassword = errors.New("writing requires a password")
	// ErrWriteNotAcknowledged is returned if no switch responds to a write.
	ErrWriteNotAcknowledged = errors.New("device did not acknowledge the write")
)

// Target selects the switches a message is for.
type Target struct {
	// MAC is the MAC address of the switch, or nil for every switch.
	MAC net.HardwareAddr
	// IP is the IP address of the switch, or nil to broadcast.
	IP net.IP
}

// ParseTarget returns the target of a device given as "all", an IP address or
// a MAC address.
func ParseTarget(device string) (Target, error) {
	if device == AllDevices {
		return Target{}, nil
	}

	ip := net.ParseIP(device)
	if ip != nil {
		return Target{IP: ip}, nil
	}

	mac, err := net.ParseMAC(device)
	if err != nil {
		return Target{}, fmt.Errorf("%w: %q", ErrInvalidTarget, device)
	}

	return Target{MAC: mac}, nil
}

// All reports whether the target addresses every switch.
func (t Target) All() bool {
	return t.MAC == nil && t.IP == nil
}

// Client talks to the switches on a network interface.
type Client struct {
	ifaceName string
	timeout   time.Duration
	retries   uint
	password  string
}

// Option configures a Client.
type Option func(*Client)

// WithTimeout sets how long an attempt waits for responses.
func WithTimeout(timeout time.Duration) Option {
	return func(c *Client) { c.timeout = timeout }
}

// WithRetries sets how often an operation is retried.
func WithRetries(retries uint) Option {
	return func(c *Client) { c.retries = retries }
}

// WithPassword sets the password of the web interface of the switches, which
// authenticates writes and, if set, reads.
func WithPassword(password string) Option {
	return func(c *Client) { c.password = password }
}

// NewClient returns a client that talks to the switches on the network
// interface with the name.
func NewClient(ifaceName string, options ...Option) *Client {
	client := &Client{ifaceName: ifaceName, timeout: DefaultTimeout, retries: DefaultRetries}
	for _, option := range options {
		option(client)
	}

	return client
}

// Get reads the configuration keys of the target switches. Every attempt
// is sent, and the responses are merged by MAC, sorted by IP address. With a
// password, the reads are authenticated, which some switches require for keys
// such as their VLANs and ports, and the target must be a single switch.
func (c *Client) Get(ctx context.Context, target Target, keys []string) ([]Device, error) {
	records := make([]Record, len(keys))

	for index, key := range keys {
		recordType, err := LookupRecordType(key)
		if err != nil {
			return nil, err
		}

		records[index] = Record{ID: recordType.ID}
	}

	if c.password == "" {
		return c.read(ctx, target, records, nil)
	}

	if target.All() {
		return nil, ErrAuthAllDevices
	}

	credential, err := c.authenticator(ctx, target)
	if err != nil {
		return nil, err
	}

	return c.read(ctx, target, records, credential)
}

// Set writes the configuration keys of the target switch, authenticated by
// the password, and returns its response.
func (c *Client) Set(ctx context.Context, target Target, values map[string]string) (*Device, error) {
	if target.All() {
		return nil, ErrWriteAllDevices
	}

	if c.password == "" {
		return nil, ErrNoPassword
	}

	records := make([]Record, 0, len(values))

	for key, text := range values {
		recordType, err := LookupRecordType(key)
		if err != nil {
			return nil, err
		}

		record, err := recordType.Encode(text)
		if err != nil {
			return nil, err
		}

		records = append(records, record)
	}

	credential, err := c.authenticator(ctx, target)
	if err != nil {
		return nil, err
	}

	auth, err := credential(ctx)
	if err != nil {
		return nil, err
	}

	request := NewMessage(WriteRequest)

	// The credential must be the first record.
	request.Records = append([]Record{auth}, records...)

	// Writes are sent once, as the reads of the authenticator already made
	// the switch resolve the MAC of the client.
	devices, err := c.request(ctx, target, request)
	if err != nil {
		return nil, err
	}

	if len(devices) == 0 {
		return nil, ErrWriteNotAcknowledged
	}

	return &devices[0], nil
}

// read reads the records of the target switches without authentication, or
// with a new record of credential first in every attempt if it is not nil.
func (c *Client) read(ctx context.Context, target Target, records []Record, credential credential) ([]Device, error) {
	devices := make(map[string]Device)

	for range c.retries + 1 {
		// Every attempt is a new message with a newer sequence number, as
		// switches may ignore a repeated one.
		request := NewMessage(ReadRequest)
		request.Records = records

		if credential != nil {
			auth, err := credential(ctx)
			if err != nil {
				return nil, err
			}

			request.Records = append([]Record{auth}, records...)
		}

		found, err := c.request(ctx, target, request)
		if err != nil {
			return nil, err
		}

		for _, device := range found {
			devices[device.MAC.String()] = device
		}
	}

	if len(devices) == 0 {
		return nil, netswitch.ErrNoDevicesFound
	}

	return sortedDevices(devices), nil
}

// credential returns the record with the encrypted password of a request.
type credential func(ctx context.Context) (Record, error)

// authenticator returns the credential of the target switch, encrypted the
// way it expects the password. For the hash modes, every record is hashed
// with a new nonce, as the switch replaces its nonce on every read.
func (c *Client) authenticator(ctx context.Context, target Target) (credential, error) {
	devices, err := c.read(ctx, target, []Record{{ID: RecordMAC}, {ID: RecordPasswordEncryption}}, nil)
	if err != nil {
		return nil, err
	}

	device := devices[0]
	mode := device.PasswordEncryption

	if mode != EncryptionModeHash32 && mode != EncryptionModeHash64 {
		encrypted, err := EncryptPassword(mode, device.MAC, nil, []byte(c.password))
		if err != nil {
			return nil, err
		}

		return func(context.Context) (Record, error) {
			return Record{ID: recordPassword, Value: encrypted}, nil
		}, nil
	}

	return func(ctx context.Context) (Record, error) {
		withNonce, err := c.read(ctx, target, []Record{{ID: RecordMAC}, {ID: RecordPasswordNonce}}, nil)
		if err != nil {
			return Record{}, err
		}

		nonce := withNonce[0].PasswordNonce
		if len(nonce) < nonceLen {
			return Record{}, fmt.Errorf("%w: nonce of %d bytes", ErrInvalidResponse, len(nonce))
		}

		encrypted, err := EncryptPassword(mode, device.MAC, nonce, []byte(c.password))
		if err != nil {
			return Record{}, err
		}

		return Record{ID: recordPasswordHash, Value: encrypted}, nil
	}, nil
}

// request sends the request to the target switches and returns the devices
// that respond within the timeout.
func (c *Client) request(ctx context.Context, target Target, request *Message) ([]Device, error) {
	iface, err := netswitch.Interface(c.ifaceName)
	if err != nil {
		return nil, fmt.Errorf("get interface: %w", err)
	}

	request.Header.ClientMAC = macBytes(iface.HardwareAddr)
	request.Header.ServerMAC = macBytes(target.MAC)

	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()

	responses, err := Send(ctx, c.ifaceName, target.IP, request)
	if err != nil {
		return nil, err
	}

	devices := make([]Device, len(responses))
	for index, response := range responses {
		err = devices[index].decode(response.Records)
		if err != nil {
			return nil, err
		}
	}

	return devices, nil
}

// Send sends the request through the network interface to the IP, or
// broadcasts it if the IP is nil, and returns the responses that arrive until
// the context is done. The context must have a deadline, after which the
// responses are returned. If it is canceled instead, its error is returned.
func Send(ctx context.Context, ifaceName string, dst net.IP, request *Message) ([]Message, error) {
	payload, err := request.MarshalBinary()
	if err != nil {
		return nil, err
	}

	// Switches respond to the broadcast address, so the socket listens on
	// every address of the client port.
	config := listenConfig(ifaceName)

	conn, err := config.ListenPacket(ctx, "udp4", fmt.Sprintf(":%d", ClientPort))
	if err != nil {
		return nil, fmt.Errorf("listen on port %d: %w", ClientPort, err)
	}

	defer func() { _ = conn.Close() }()

	// Unblock the reads once the context is done.
	stop := context.AfterFunc(ctx, func() { _ = conn.SetReadDeadline(time.Now()) })
	defer stop()

	if dst == nil {
		dst = net.IPv4bcast
	}

	_, err = conn.WriteTo(payload, &net.UDPAddr{IP: dst, Port: ServerPort})
	if err != nil {
		return nil, fmt.Errorf("send request to %s: %w", dst, err)
	}

	return receive(ctx, conn)
}

// receive returns the responses that arrive on the connection until the
// context is done.
func receive(ctx context.Context, conn net.PacketConn) ([]Message, error) {
	responses := make([]Message, 0)
	buf := make([]byte, maxPacketSize)

	for {
		size, _, err := conn.ReadFrom(buf)
		if err != nil {
			return responses, netswitch.ReadError(ctx, err) //nolint:wrapcheck // It wraps the error itself.
		}

		var response Message

		decodeErr := response.UnmarshalBinary(buf[:size])

		// The result code is checked first, as switches may send records
		// that do not decode along with an error.
		err = resultError(response.Header)
		if err != nil {
			return nil, err
		}

		if decodeErr != nil {
			return nil, fmt.Errorf("%w: %w", ErrInvalidResponse, decodeErr)
		}

		responses = append(responses, response)
	}
}

// resultError returns the error of the result code of a response, naming the
// record the switch blames, or nil if the code is zero.
func resultError(header Header) error {
	err := resultCodeError(header.Result)
	if err != nil && header.FailedRecord != 0 {
		return fmt.Errorf("%w for record 0x%04X", err, uint16(header.FailedRecord))
	}

	return err
}

// resultCodeError returns the error of a result code, or nil if it is zero.
func resultCodeError(result uint16) error {
	switch result {
	case 0:
		return nil
	case resultInvalidRecordLength:
		return ErrInvalidRecordLength
	case resultInvalidPassword:
		return ErrInvalidPassword
	case resultInvalidPasswordLockdown:
		return ErrInvalidPasswordLockdown
	default:
		return fmt.Errorf("%w with result code 0x%04X", ErrOperationFailed, result)
	}
}

// sortedDevices returns the devices sorted by their IP address.
func sortedDevices(byMAC map[string]Device) []Device {
	devices := make([]Device, 0, len(byMAC))
	for _, device := range byMAC {
		devices = append(devices, device)
	}

	sort.Slice(devices, func(i, j int) bool {
		return bytes.Compare(devices[i].IP.To16(), devices[j].IP.To16()) < 0
	})

	return devices
}

// Driver discovers switches via NSDP for netswitch.Scan.
type Driver struct {
	options []Option
	// mu serializes the scans of several interfaces where their sockets can
	// not share the client port.
	mu sync.Mutex
}

// NewDriver returns a driver whose clients use the options.
func NewDriver(options ...Option) *Driver {
	return &Driver{options: options}
}

// Name returns the name of the driver.
func (d *Driver) Name() string {
	return "nsdp"
}

// Scan returns the switches that respond via NSDP on the network interface.
func (d *Driver) Scan(ctx context.Context, ifaceName string) ([]netswitch.Device, error) {
	if !pinsInterface {
		d.mu.Lock()
		defer d.mu.Unlock()
	}

	keys := []string{keyName, keyModel, keyMAC, keyIP, keyDHCP, keyFirmware}

	found, err := NewClient(ifaceName, d.options...).Get(ctx, Target{}, keys)
	if errors.Is(err, netswitch.ErrNoDevicesFound) {
		return nil, nil
	}

	if err != nil {
		return nil, err
	}

	devices := make([]netswitch.Device, len(found))
	for index, device := range found {
		dhcp := device.DHCP
		devices[index] = netswitch.Device{
			Name:     device.Name,
			Model:    device.Model,
			MAC:      device.MAC,
			IP:       device.IP,
			DHCP:     &dhcp,
			Firmware: device.Firmware,
		}
	}

	return devices, nil
}
