package nsdp

import (
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"slices"
	"strconv"
	"strings"
)

var (
	// ErrUnknownKey is returned for a configuration key without a record type.
	ErrUnknownKey = errors.New("unknown configuration key")
	// ErrNotWritable is returned for a configuration key that can not be written.
	ErrNotWritable = errors.New("configuration key is not writable")
	// ErrShortRecord is returned if a record is shorter than its type needs.
	ErrShortRecord = errors.New("record too short")
	// ErrInvalidValue is returned if a value can not be encoded for its key.
	ErrInvalidValue = errors.New("invalid value")
)

// RecordTypeID identifies the kind of value a record holds.
type RecordTypeID uint16

// IDs of the record types of the configuration keys.
const (
	RecordModel                RecordTypeID = 0x0001
	RecordName                 RecordTypeID = 0x0003
	RecordMAC                  RecordTypeID = 0x0004
	RecordIP                   RecordTypeID = 0x0006
	RecordNetmask              RecordTypeID = 0x0007
	RecordGateway              RecordTypeID = 0x0008
	RecordDHCP                 RecordTypeID = 0x000B
	RecordFirmware             RecordTypeID = 0x000D
	RecordPasswordEncryption   RecordTypeID = 0x0014
	RecordPasswordNonce        RecordTypeID = 0x0017
	RecordPortSpeeds           RecordTypeID = 0x0C00
	RecordPortMetrics          RecordTypeID = 0x1000
	RecordCableTestResult      RecordTypeID = 0x1C00
	RecordVLANEngine           RecordTypeID = 0x2000
	RecordVLANsPort            RecordTypeID = 0x2400
	RecordVLANs802Q            RecordTypeID = 0x2800
	RecordPVIDs                RecordTypeID = 0x3000
	RecordQoSEngine            RecordTypeID = 0x3400
	RecordQoSPolicies          RecordTypeID = 0x3800
	RecordBandwidthLimitsIn    RecordTypeID = 0x4C00
	RecordBandwidthLimitsOut   RecordTypeID = 0x5000
	RecordBroadcastFilter      RecordTypeID = 0x5400
	RecordBroadcastLimits      RecordTypeID = 0x5800
	RecordPortMirroring        RecordTypeID = 0x5C00
	RecordPortCount            RecordTypeID = 0x6000
	RecordIGMPSnoopingVLAN     RecordTypeID = 0x6800
	RecordMulticastFilter      RecordTypeID = 0x6C00
	RecordIGMPHeaderValidation RecordTypeID = 0x7000
	RecordLoopDetection        RecordTypeID = 0x9000
)

// Configuration keys the client reads itself.
const (
	keyName               = "name"
	keyModel              = "model"
	keyMAC                = "mac"
	keyIP                 = "ip"
	keyDHCP               = "dhcp"
	keyFirmware           = "firmware"
	keyPasswordEncryption = "passwordencryption"
	keyPasswordNonce      = "passwordnonce"
)

// Records that authenticate write requests or end a message, which are not
// configuration keys.
const (
	recordPassword     RecordTypeID = 0x000A
	recordPasswordHash RecordTypeID = 0x001A
	recordEndOfMessage RecordTypeID = 0xFFFF
)

// Lengths of the values of records.
const (
	ipv4Len          = 4
	portSpeedLen     = 2
	portMetricLen    = 49
	vlanIDLen        = 2
	pvidLen          = 3
	qosPolicyLen     = 2
	bandwidthLen     = 5
	igmpSnoopingLen  = 4
	igmpSnoopingOn   = 0x0001
	bandwidthByte    = 4
	metricsSentStart = 9
	metricsCRCStart  = 41
	uint64Len        = 8
	portGroupSize    = 8
)

// Record is a type-length-value entry of a message.
type Record struct {
	ID    RecordTypeID
	Value []byte
}

// Device is the configuration of a switch as read via NSDP. Only the fields
// of the requested keys are set.
type Device struct {
	Model                string
	Name                 string
	MAC                  net.HardwareAddr
	IP                   net.IP
	Netmask              net.IP
	Gateway              net.IP
	DHCP                 bool
	Firmware             string
	PasswordEncryption   EncryptionMode
	PasswordNonce        []byte
	PortSpeeds           []PortSpeed
	PortMetrics          []PortMetric
	CableTestResult      []byte
	VLANEngine           VLANEngine
	VLANsPort            []VLANPort
	VLANs802Q            []VLAN802Q
	PVIDs                []PVID
	QoSEngine            QoSEngine
	QoSPolicies          []QoSPolicy
	BandwidthLimitsIn    []BandwidthPolicy
	BandwidthLimitsOut   []BandwidthPolicy
	BroadcastFilter      bool
	BroadcastLimits      []BandwidthPolicy
	PortMirroring        PortMirroring
	PortCount            uint8
	IGMPSnoopingVLAN     IGMPSnoopingVLAN
	MulticastFilter      bool
	IGMPHeaderValidation bool
	LoopDetection        bool
}

// decode sets the fields of the records of a response. Empty records, which
// switches send for keys they do not support, and records of unknown types
// are skipped.
func (d *Device) decode(records []Record) error {
	for _, record := range records {
		recordType := recordTypeByID(record.ID)
		if recordType == nil || len(record.Value) == 0 {
			continue
		}

		err := recordType.decode(d, record.Value)
		if err != nil {
			return fmt.Errorf("decode %s: %w", recordType.Name, err)
		}
	}

	return nil
}

// RecordType is a configuration key of the switches.
type RecordType struct {
	ID RecordTypeID
	// Name is the key in lowercase, such as "portspeeds".
	Name string
	// Example is an example of the value as Value formats it.
	Example string
	// decode sets the field of the key from the value of a record. Keys with
	// a value per port append to their field.
	decode func(device *Device, value []byte) error
	// field returns the field of the key.
	field func(device *Device) any
	// encode returns the value of a record from text, or is nil if the key
	// is read-only.
	encode func(text string) ([]byte, error)
}

// Writable reports whether the key can be written.
func (t *RecordType) Writable() bool {
	return t.encode != nil
}

// Value returns the value of the key of the device as text, or "-" if the
// device has none.
func (t *RecordType) Value(device *Device) string {
	text := fmt.Sprint(t.field(device))
	if text == "" || text == "<nil>" {
		return "-"
	}

	return text
}

// Encode returns the record that writes the value to the key.
func (t *RecordType) Encode(text string) (Record, error) {
	if t.encode == nil {
		return Record{}, fmt.Errorf("%w: %s", ErrNotWritable, t.Name)
	}

	value, err := t.encode(text)
	if err != nil {
		return Record{}, fmt.Errorf("%w for %s: %w", ErrInvalidValue, t.Name, err)
	}

	return Record{ID: t.ID, Value: value}, nil
}

// RecordTypes returns the configuration keys, ordered by their ID.
func RecordTypes() []*RecordType {
	types := make([]*RecordType, len(recordTypes))
	for i := range recordTypes {
		types[i] = &recordTypes[i]
	}

	return types
}

// LookupRecordType returns the configuration key with the name, in any case.
func LookupRecordType(name string) (*RecordType, error) {
	for i := range recordTypes {
		if recordTypes[i].Name == strings.ToLower(name) {
			return &recordTypes[i], nil
		}
	}

	return nil, fmt.Errorf("%w: %q", ErrUnknownKey, name)
}

// recordTypeByID returns the configuration key with the ID, or nil.
func recordTypeByID(id RecordTypeID) *RecordType {
	for i := range recordTypes {
		if recordTypes[i].ID == id {
			return &recordTypes[i]
		}
	}

	return nil
}

// recordTypes are the configuration keys, ordered by their ID.
//
//nolint:gochecknoglobals // A fixed table of the record types of the protocol.
var recordTypes = []RecordType{
	stringRecord(RecordModel, keyModel, "GS308E", func(d *Device) *string { return &d.Model }, false),
	stringRecord(RecordName, keyName, "switch-0", func(d *Device) *string { return &d.Name }, true),
	{
		ID: RecordMAC, Name: keyMAC, Example: "33:0b:c9:5e:51:3a",
		decode: func(d *Device, value []byte) error {
			d.MAC = net.HardwareAddr(clone(value))

			return nil
		},
		field: func(d *Device) any { return d.MAC },
	},
	ipRecord(RecordIP, keyIP, "192.168.0.253", func(d *Device) *net.IP { return &d.IP }),
	ipRecord(RecordNetmask, "netmask", "255.255.255.0", func(d *Device) *net.IP { return &d.Netmask }),
	ipRecord(RecordGateway, "gateway", "192.168.0.254", func(d *Device) *net.IP { return &d.Gateway }),
	boolRecord(RecordDHCP, keyDHCP, func(d *Device) *bool { return &d.DHCP }, true),
	stringRecord(RecordFirmware, keyFirmware, "1.00.10", func(d *Device) *string { return &d.Firmware }, false),
	{
		ID: RecordPasswordEncryption, Name: keyPasswordEncryption, Example: EncryptionModeHash64.String(),
		decode: func(d *Device, value []byte) error {
			d.PasswordEncryption = strongestEncryptionMode(value[len(value)-1])

			return nil
		},
		field: func(d *Device) any { return d.PasswordEncryption },
	},
	{
		ID: RecordPasswordNonce, Name: keyPasswordNonce, Example: "[1 2 3 4]",
		decode: func(d *Device, value []byte) error {
			d.PasswordNonce = clone(value)

			return nil
		},
		field: func(d *Device) any { return d.PasswordNonce },
	},
	{
		ID: RecordPortSpeeds, Name: "portspeeds", Example: "[1:1G 2:Down]",
		decode: func(d *Device, value []byte) error {
			if len(value) < portSpeedLen {
				return shortRecord(value, portSpeedLen)
			}

			d.PortSpeeds = append(d.PortSpeeds, PortSpeed{ID: value[0], Speed: LinkStatus(value[1])})

			return nil
		},
		field: func(d *Device) any { return d.PortSpeeds },
	},
	{
		ID: RecordPortMetrics, Name: "portmetrics", Example: "[1:64/32/0]",
		decode: func(d *Device, value []byte) error {
			if len(value) < portMetricLen {
				return shortRecord(value, portMetricLen)
			}

			d.PortMetrics = append(d.PortMetrics, PortMetric{
				ID:              value[0],
				BytesReceived:   binary.BigEndian.Uint64(value[1:metricsSentStart]),
				BytesSent:       binary.BigEndian.Uint64(value[metricsSentStart : metricsSentStart+uint64Len]),
				ErrorsPacketCRC: binary.BigEndian.Uint64(value[metricsCRCStart : metricsCRCStart+uint64Len]),
			})

			return nil
		},
		field: func(d *Device) any { return d.PortMetrics },
	},
	{
		ID: RecordCableTestResult, Name: "cabletestresult", Example: "[0 0 0 0 0 119 30 183 118]",
		decode: func(d *Device, value []byte) error {
			d.CableTestResult = clone(value)

			return nil
		},
		field: func(d *Device) any { return d.CableTestResult },
	},
	{
		ID: RecordVLANEngine, Name: "vlanengine", Example: VLANEngineDisabled.String(),
		decode: func(d *Device, value []byte) error {
			d.VLANEngine = VLANEngine(value[0])

			return nil
		},
		field: func(d *Device) any { return d.VLANEngine },
	},
	{
		ID: RecordVLANsPort, Name: "vlansport", Example: "[1:1+2+3+4+5+6+7+8]",
		decode: func(d *Device, value []byte) error {
			if len(value) < vlanIDLen {
				return shortRecord(value, vlanIDLen)
			}

			d.VLANsPort = append(d.VLANsPort, VLANPort{
				ID:    binary.BigEndian.Uint16(value[:vlanIDLen]),
				Ports: decodePortBitmask(value[vlanIDLen:]),
			})

			return nil
		},
		field: func(d *Device) any { return d.VLANsPort },
	},
	{
		// The VLAN is followed by a bitmask of its member ports and one of
		// its tagged ports, so the untagged ports are the members that are
		// not tagged.
		//
		// Reference: https://github.com/rhulme/ProSafeLinux/blob/bdd8f55a67f2b5930377ed3a055bd29a9a6fc019/psl_typ.py
		ID: RecordVLANs802Q, Name: "vlans802q", Example: "[1t1+2u3+4+5+6+7+8]",
		decode: func(device *Device, value []byte) error {
			if len(value) < vlanIDLen {
				return shortRecord(value, vlanIDLen)
			}

			groups := (len(value) - vlanIDLen) / 2 //nolint:mnd // Two bitmasks of the same length.
			tagged := decodePortBitmask(value[vlanIDLen+groups:])
			members := decodePortBitmask(value[vlanIDLen : vlanIDLen+groups])

			device.VLANs802Q = append(device.VLANs802Q, VLAN802Q{
				ID:     binary.BigEndian.Uint16(value[:vlanIDLen]),
				Tagged: tagged,
				Untagged: slices.DeleteFunc(members, func(port uint8) bool {
					return slices.Contains(tagged, port)
				}),
			})

			return nil
		},
		field: func(d *Device) any { return d.VLANs802Q },
	},
	{
		ID: RecordPVIDs, Name: "pvids", Example: "[1:2 2:2 3:1 4:1 5:1 6:1 7:1 8:1]",
		decode: func(d *Device, value []byte) error {
			if len(value) < pvidLen {
				return shortRecord(value, pvidLen)
			}

			d.PVIDs = append(d.PVIDs, PVID{ID: value[0], PVID: binary.BigEndian.Uint16(value[1:pvidLen])})

			return nil
		},
		field: func(d *Device) any { return d.PVIDs },
	},
	{
		ID: RecordQoSEngine, Name: "qosengine", Example: QoSDSCP.String(),
		decode: func(d *Device, value []byte) error {
			d.QoSEngine = QoSEngine(value[0])

			return nil
		},
		field: func(d *Device) any { return d.QoSEngine },
	},
	{
		ID: RecordQoSPolicies, Name: "qospolicies", Example: "[1:Normal 2:High]",
		decode: func(d *Device, value []byte) error {
			if len(value) < qosPolicyLen {
				return shortRecord(value, qosPolicyLen)
			}

			d.QoSPolicies = append(d.QoSPolicies, QoSPolicy{ID: value[0], Priority: QoSPriority(value[1])})

			return nil
		},
		field: func(d *Device) any { return d.QoSPolicies },
	},
	bandwidthRecord(RecordBandwidthLimitsIn, "bandwidthlimitsin",
		func(d *Device) *[]BandwidthPolicy { return &d.BandwidthLimitsIn }),
	bandwidthRecord(RecordBandwidthLimitsOut, "bandwidthlimitsout",
		func(d *Device) *[]BandwidthPolicy { return &d.BandwidthLimitsOut }),
	boolRecord(RecordBroadcastFilter, "broadcastfilter", func(d *Device) *bool { return &d.BroadcastFilter }, false),
	bandwidthRecord(RecordBroadcastLimits, "broadcastlimits",
		func(d *Device) *[]BandwidthPolicy { return &d.BroadcastLimits }),
	{
		// The first byte is the destination port and the rest a bitmask of
		// the source ports, such as [4, 0, 34] for mirroring ports 3 and 7 to
		// port 4.
		ID: RecordPortMirroring, Name: "portmirroring", Example: "1:2+3",
		decode: func(d *Device, value []byte) error {
			d.PortMirroring = PortMirroring{Destination: value[0], Sources: decodePortBitmask(value[1:])}

			return nil
		},
		field: func(d *Device) any { return d.PortMirroring },
	},
	{
		ID: RecordPortCount, Name: "portcount", Example: "5",
		decode: func(d *Device, value []byte) error {
			d.PortCount = value[0]

			return nil
		},
		field: func(d *Device) any { return d.PortCount },
	},
	{
		// The first two bytes enable IGMP snooping, the last two are its VLAN.
		ID: RecordIGMPSnoopingVLAN, Name: "igmpsnoopingvlan", Example: "1",
		decode: func(device *Device, value []byte) error {
			if len(value) < igmpSnoopingLen {
				return shortRecord(value, igmpSnoopingLen)
			}

			device.IGMPSnoopingVLAN = 0
			if binary.BigEndian.Uint16(value[:2]) == igmpSnoopingOn {
				device.IGMPSnoopingVLAN = IGMPSnoopingVLAN(binary.BigEndian.Uint16(value[2:igmpSnoopingLen]))
			}

			return nil
		},
		field: func(d *Device) any { return d.IGMPSnoopingVLAN },
	},
	boolRecord(RecordMulticastFilter, "multicastfilter", func(d *Device) *bool { return &d.MulticastFilter }, false),
	boolRecord(RecordIGMPHeaderValidation, "igmpheadervalidation",
		func(d *Device) *bool { return &d.IGMPHeaderValidation }, false),
	boolRecord(RecordLoopDetection, "loopdetection", func(d *Device) *bool { return &d.LoopDetection }, false),
}

// stringRecord returns a record type of text.
func stringRecord(id RecordTypeID, name, example string, field func(*Device) *string, writable bool) RecordType {
	recordType := RecordType{
		ID: id, Name: name, Example: example,
		decode: func(d *Device, value []byte) error {
			*field(d) = string(value)

			return nil
		},
		field: func(d *Device) any { return *field(d) },
	}

	if writable {
		recordType.encode = func(text string) ([]byte, error) { return []byte(text), nil }
	}

	return recordType
}

// ipRecord returns a writable record type of an IPv4 address.
func ipRecord(id RecordTypeID, name, example string, field func(*Device) *net.IP) RecordType {
	return RecordType{
		ID: id, Name: name, Example: example,
		decode: func(d *Device, value []byte) error {
			*field(d) = net.IP(clone(value))

			return nil
		},
		field: func(d *Device) any { return *field(d) },
		encode: func(text string) ([]byte, error) {
			ip := net.ParseIP(text).To4()
			if ip == nil {
				return nil, fmt.Errorf("%q is not an IPv4 address", text) //nolint:err113 // Wrapped by Encode.
			}

			return ip, nil
		},
	}
}

// boolRecord returns a record type of a flag, which is set if its byte is
// not zero.
func boolRecord(id RecordTypeID, name string, field func(*Device) *bool, writable bool) RecordType {
	recordType := RecordType{
		ID: id, Name: name, Example: "false",
		decode: func(d *Device, value []byte) error {
			*field(d) = value[0] > 0

			return nil
		},
		field: func(d *Device) any { return *field(d) },
	}

	if writable {
		recordType.encode = func(text string) ([]byte, error) {
			enabled, err := strconv.ParseBool(text)
			if err != nil {
				return nil, fmt.Errorf("%q is not a boolean: %w", text, err)
			}

			if enabled {
				return []byte{1}, nil
			}

			return []byte{0}, nil
		}
	}

	return recordType
}

// bandwidthRecord returns a record type of the bandwidth limits of the ports.
func bandwidthRecord(id RecordTypeID, name string, field func(*Device) *[]BandwidthPolicy) RecordType {
	return RecordType{
		ID: id, Name: name, Example: "[1:256Mbps 2:None]",
		decode: func(d *Device, value []byte) error {
			if len(value) < bandwidthLen {
				return shortRecord(value, bandwidthLen)
			}

			*field(d) = append(*field(d), BandwidthPolicy{ID: value[0], Limit: BandwidthLimit(value[bandwidthByte])})

			return nil
		},
		field: func(d *Device) any { return *field(d) },
	}
}

// strongestEncryptionMode returns the strongest of the encryption modes whose
// bits are set in modes.
func strongestEncryptionMode(modes byte) EncryptionMode {
	for _, mode := range []EncryptionMode{EncryptionModeHash64, EncryptionModeHash32, EncryptionModeSimple} {
		if modes&byte(mode) != 0 {
			return mode
		}
	}

	return EncryptionModeNone
}

// decodePortBitmask returns the ports set in a bitmask. Each byte is a group
// of 8 ports, with the first byte holding the highest ports and the most
// significant bit of the last byte being port 1.
func decodePortBitmask(groups []byte) []uint8 {
	ports := make([]uint8, 0)

	for i, group := range groups {
		offset := (len(groups) - i - 1) * portGroupSize

		for bit := portGroupSize - 1; bit >= 0; bit-- {
			if group&(1<<bit) != 0 {
				ports = append(ports, uint8(offset+portGroupSize-bit)) //nolint:gosec // At most 8 bits per byte.
			}
		}
	}

	return ports
}

// shortRecord returns the error of a record shorter than want.
func shortRecord(value []byte, want int) error {
	return fmt.Errorf("%w: %d bytes, want %d", ErrShortRecord, len(value), want)
}

// clone returns a copy of value, so that a device does not share the buffer
// of the message it was decoded from.
func clone(value []byte) []byte {
	return append([]byte(nil), value...)
}
