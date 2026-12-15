package nsdp

import (
	"fmt"
	"strconv"
	"strings"
)

// unknown is the string of a value that has no name.
const unknown = "Unknown"

// LinkStatus is the status and speed of the link of a port.
type LinkStatus uint8

// Link statuses of the ports.
const (
	LinkDown LinkStatus = iota
	LinkSpeed10MbitHalfDuplex
	LinkSpeed10Mbit
	LinkSpeed100MbitHalfDuplex
	LinkSpeed100Mbit
	LinkSpeed1Gbit
	LinkSpeed10Gbit
)

// String returns the name of the link status.
func (l LinkStatus) String() string {
	switch l {
	case LinkDown:
		return "Down"
	case LinkSpeed10MbitHalfDuplex:
		return "10M+HX"
	case LinkSpeed10Mbit:
		return "10M"
	case LinkSpeed100MbitHalfDuplex:
		return "100M+HX"
	case LinkSpeed100Mbit:
		return "100M"
	case LinkSpeed1Gbit:
		return "1G"
	case LinkSpeed10Gbit:
		return "10G"
	default:
		return unknown
	}
}

// VLANEngine is the kind of VLANs the switch uses.
type VLANEngine uint8

// VLAN engines of the switches.
const (
	VLANEngineDisabled VLANEngine = iota
	VLANEnginePortBasic
	VLANEnginePortAdvanced
	VLANEngine802QBasic
	VLANEngine802QAdvanced
)

// String returns the name of the VLAN engine.
func (e VLANEngine) String() string {
	switch e {
	case VLANEngineDisabled:
		return "Disabled"
	case VLANEnginePortBasic:
		return "PortBasic"
	case VLANEnginePortAdvanced:
		return "PortAdvanced"
	case VLANEngine802QBasic:
		return "802.1QBasic"
	case VLANEngine802QAdvanced:
		return "802.1QAdvanced"
	default:
		return unknown
	}
}

// QoSEngine is the kind of quality of service the switch uses.
type QoSEngine uint8

// QoS engines of the switches.
const (
	QoSPort QoSEngine = iota + 1
	QoSDSCP
)

// String returns the name of the QoS engine.
func (q QoSEngine) String() string {
	switch q {
	case QoSPort:
		return "Port"
	case QoSDSCP:
		return "DSCP"
	default:
		return unknown
	}
}

// QoSPriority is the port-based priority of the traffic of a port.
type QoSPriority uint8

// QoS priorities, from the highest to the lowest.
const (
	QoSPriorityHigh QoSPriority = iota + 1
	QoSPriorityMedium
	QoSPriorityNormal
	QoSPriorityLow
)

// String returns the name of the QoS priority.
func (p QoSPriority) String() string {
	switch p {
	case QoSPriorityHigh:
		return "High"
	case QoSPriorityMedium:
		return "Medium"
	case QoSPriorityNormal:
		return "Normal"
	case QoSPriorityLow:
		return "Low"
	default:
		return unknown
	}
}

// BandwidthLimit is a limit of the bandwidth of a port.
type BandwidthLimit uint8

// Bandwidth limits of the ports.
const (
	BandwidthLimitNone BandwidthLimit = iota
	BandwidthLimit512Kbps
	BandwidthLimit1Mbps
	BandwidthLimit2Mbps
	BandwidthLimit4Mbps
	BandwidthLimit8Mbps
	BandwidthLimit16Mbps
	BandwidthLimit32Mbps
	BandwidthLimit64Mbps
	BandwidthLimit128Mbps
	BandwidthLimit256Mbps
	BandwidthLimit512Mbps
)

// String returns the name of the bandwidth limit.
func (b BandwidthLimit) String() string {
	names := [...]string{
		"None", "512Kbps", "1Mbps", "2Mbps", "4Mbps", "8Mbps", "16Mbps", "32Mbps", "64Mbps", "128Mbps", "256Mbps",
		"512Mbps",
	}
	if int(b) < len(names) {
		return names[b]
	}

	return unknown
}

// EncryptionMode is how the switch expects the password of write requests.
type EncryptionMode uint8

// Encryption modes of the password, which are also the bits the switch sets
// in its record of the supported modes.
const (
	EncryptionModeNone   EncryptionMode = 0x00
	EncryptionModeSimple EncryptionMode = 0x01
	EncryptionModeHash32 EncryptionMode = 0x08
	EncryptionModeHash64 EncryptionMode = 0x10
)

// String returns the name of the encryption mode.
func (m EncryptionMode) String() string {
	switch m {
	case EncryptionModeNone:
		return "None"
	case EncryptionModeSimple:
		return "Simple"
	case EncryptionModeHash32:
		return "Hash32"
	case EncryptionModeHash64:
		return "Hash64"
	default:
		return unknown
	}
}

// PortSpeed is the link status of a port.
type PortSpeed struct {
	ID    uint8
	Speed LinkStatus
}

// String returns the port and its link status, such as "1:1G".
func (p PortSpeed) String() string {
	return fmt.Sprintf("%d:%s", p.ID, p.Speed)
}

// PortMetric holds the traffic counters of a port.
type PortMetric struct {
	ID              uint8
	BytesReceived   uint64
	BytesSent       uint64
	ErrorsPacketCRC uint64
}

// String returns the port and its counters, such as "1:64/32/0".
func (p PortMetric) String() string {
	return fmt.Sprintf("%d:%d/%d/%d", p.ID, p.BytesReceived, p.BytesSent, p.ErrorsPacketCRC)
}

// PortMirroring mirrors the traffic of the source ports to the destination.
type PortMirroring struct {
	Destination uint8
	Sources     []uint8
}

// String returns the destination and the sources, such as "1:2+3", or
// "Disabled".
func (p PortMirroring) String() string {
	if p.Destination == 0 {
		return "Disabled"
	}

	return fmt.Sprintf("%d:%s", p.Destination, joinPorts(p.Sources))
}

// VLANPort is a port-based VLAN.
type VLANPort struct {
	ID    uint16
	Ports []uint8
}

// String returns the VLAN and its ports, such as "1:1+2".
func (v VLANPort) String() string {
	return fmt.Sprintf("%d:%s", v.ID, joinPorts(v.Ports))
}

// VLAN802Q is an 802.1Q VLAN.
type VLAN802Q struct {
	ID       uint16
	Tagged   []uint8
	Untagged []uint8
}

// String returns the VLAN with its tagged and untagged ports, such as
// "1t1+2u3+4".
func (v VLAN802Q) String() string {
	return fmt.Sprintf("%dt%su%s", v.ID, joinPorts(v.Tagged), joinPorts(v.Untagged))
}

// PVID is the 802.1Q VLAN of the untagged traffic of a port.
type PVID struct {
	ID   uint8
	PVID uint16
}

// String returns the port and its VLAN, such as "1:2".
func (p PVID) String() string {
	return fmt.Sprintf("%d:%d", p.ID, p.PVID)
}

// QoSPolicy is the priority of the traffic of a port.
type QoSPolicy struct {
	ID       uint8
	Priority QoSPriority
}

// String returns the port and its priority, such as "1:High".
func (q QoSPolicy) String() string {
	return fmt.Sprintf("%d:%s", q.ID, q.Priority)
}

// BandwidthPolicy is the bandwidth limit of a port.
type BandwidthPolicy struct {
	ID    uint8
	Limit BandwidthLimit
}

// String returns the port and its limit, such as "1:256Mbps".
func (b BandwidthPolicy) String() string {
	return fmt.Sprintf("%d:%s", b.ID, b.Limit)
}

// IGMPSnoopingVLAN is the VLAN of IGMP snooping, or zero if it is disabled.
type IGMPSnoopingVLAN uint16

// joinPorts joins ports with "+", such as "1+2+3".
func joinPorts(ports []uint8) string {
	parts := make([]string, len(ports))
	for i, port := range ports {
		parts[i] = strconv.Itoa(int(port))
	}

	return strings.Join(parts, "+")
}
