package nsdp

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"time"
)

var (
	// ErrInvalidEndOfMessage is returned if the end of a message has a length.
	ErrInvalidEndOfMessage = errors.New("invalid end of message")
	// ErrRecordTooLong is returned if a record does not fit its length field.
	ErrRecordTooLong = errors.New("record too long")
)

// OpCode is the operation of a message.
type OpCode uint8

// Operations of the messages.
const (
	ReadRequest OpCode = iota + 1
	ReadResponse
	WriteRequest
	WriteResponse
)

// protocolVersion is the version of the protocol in every message.
const protocolVersion = 1

// endOfMessage is the record that ends every message.
const endOfMessage = uint32(recordEndOfMessage) << 16

// Header is the binary header of a message.
type Header struct {
	Version   uint8
	Operation OpCode
	Result    uint16
	// FailedRecord is the record a switch blames for a non-zero result.
	FailedRecord RecordTypeID
	_            [2]uint8
	ClientMAC    [6]uint8
	// ServerMAC is the MAC of the switch, or zero to address every switch.
	ServerMAC [6]uint8
	_         [2]uint8
	Sequence  uint16
	Signature [4]uint8
	_         [4]uint8
}

// Message is the UDP payload of the protocol.
type Message struct {
	Header  Header
	Records []Record
}

// NewMessage returns a message of the operation to every switch.
func NewMessage(operation OpCode) *Message {
	return &Message{
		Header: Header{
			Version:   protocolVersion,
			Operation: operation,
			Signature: [4]uint8{'N', 'S', 'D', 'P'},
			// Switches ignore requests whose sequence number is not newer
			// than the last one. The milliseconds since the epoch keep it
			// increasing across invocations without storing it.
			Sequence: uint16(time.Now().UnixMilli() % math.MaxUint16),
		},
	}
}

// MarshalBinary encodes the message.
func (m *Message) MarshalBinary() ([]byte, error) {
	var buf bytes.Buffer

	_ = binary.Write(&buf, binary.BigEndian, m.Header) // Writing to a buffer does not fail.

	for _, record := range m.Records {
		if len(record.Value) > math.MaxUint16 {
			return nil, fmt.Errorf("%w: %d bytes", ErrRecordTooLong, len(record.Value))
		}

		_ = binary.Write(&buf, binary.BigEndian, record.ID)
		_ = binary.Write(&buf, binary.BigEndian, uint16(len(record.Value))) //nolint:gosec // Checked above.
		buf.Write(record.Value)
	}

	_ = binary.Write(&buf, binary.BigEndian, endOfMessage)

	return buf.Bytes(), nil
}

// UnmarshalBinary decodes the header of a message, followed by its records.
// If the records are invalid, the header is still decoded.
func (m *Message) UnmarshalBinary(data []byte) error {
	reader := bytes.NewReader(data)

	err := binary.Read(reader, binary.BigEndian, &m.Header)
	if err != nil {
		return fmt.Errorf("read header: %w", err)
	}

	m.Records = nil

	for reader.Len() > 0 {
		var head struct {
			ID  RecordTypeID
			Len uint16
		}

		err = binary.Read(reader, binary.BigEndian, &head)
		if err != nil {
			return fmt.Errorf("read record: %w", err)
		}

		if head.ID == recordEndOfMessage {
			if head.Len != 0 {
				return ErrInvalidEndOfMessage
			}

			return nil
		}

		value := make([]byte, head.Len)

		_, err = io.ReadFull(reader, value)
		if err != nil {
			return fmt.Errorf("read value of record 0x%04X: %w", uint16(head.ID), err)
		}

		m.Records = append(m.Records, Record{ID: head.ID, Value: value})
	}

	return nil
}

// macBytes returns the first 6 bytes of a MAC address.
func macBytes(mac net.HardwareAddr) [6]uint8 {
	var out [6]uint8

	copy(out[:], mac)

	return out
}
