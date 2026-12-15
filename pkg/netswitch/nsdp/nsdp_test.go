package nsdp_test

import (
	"bytes"
	"errors"
	"net"
	"strconv"
	"testing"
	"time"

	"github.com/nicklasfrahm-dev/platform/pkg/netswitch"
	"github.com/nicklasfrahm-dev/platform/pkg/netswitch/nsdp"
)

const (
	fakeName     = "gs308e-0001"
	missingIface = "does-not-exist"
	password     = "password"
	keyName      = "name"
	keyIP        = "ip"
	keyDHCP      = "dhcp"
)

// testMAC is the MAC of a GS308E, whose nonce is testNonce.
var testMAC = net.HardwareAddr{0x6c, 0xcd, 0xd6, 0xb6, 0x18, 0xe2} //nolint:gochecknoglobals // Test fixture.

var testNonce = []byte{114, 207, 15, 182} //nolint:gochecknoglobals // Test fixture.

func TestMessageMarshalBinary(t *testing.T) {
	t.Parallel()

	msg := nsdp.NewMessage(nsdp.ReadRequest)
	msg.Header.Sequence = 42
	msg.Records = []nsdp.Record{{ID: 0x0003}, {ID: 0x000B, Value: []byte{1}}}

	got, err := msg.MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}

	// The encoding of netadm, which this package was ported from.
	want := []byte{
		0x1, 0x1, 0x0, 0x0, 0x0, 0x0, 0x0, 0x0, 0x0, 0x0, 0x0, 0x0, 0x0, 0x0, 0x0, 0x0,
		0x0, 0x0, 0x0, 0x0, 0x0, 0x0, 0x0, 0x2a, 0x4e, 0x53, 0x44, 0x50, 0x0, 0x0, 0x0, 0x0,
		0x0, 0x3, 0x0, 0x0, 0x0, 0xb, 0x0, 0x1, 0x1, 0xff, 0xff, 0x0, 0x0,
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("got % x, want % x", got, want)
	}

	var decoded nsdp.Message

	err = decoded.UnmarshalBinary(got)
	if err != nil {
		t.Fatal(err)
	}

	if decoded.Header != msg.Header || len(decoded.Records) != 2 || !bytes.Equal(decoded.Records[1].Value, []byte{1}) {
		t.Fatalf("got %+v, want %+v", decoded, msg)
	}
}

func TestMessageUnmarshalBinaryErrors(t *testing.T) {
	t.Parallel()

	header := make([]byte, 32)

	tests := []struct {
		name    string
		data    []byte
		wantErr error
	}{
		{name: "short header", data: header[:10]},
		{name: "end with length", data: append(append([]byte{}, header...), 0xff, 0xff, 0x0, 0x1),
			wantErr: nsdp.ErrInvalidEndOfMessage},
		{name: "short value", data: append(append([]byte{}, header...), 0x0, 0x3, 0x0, 0x5, 'a')},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			var msg nsdp.Message

			err := msg.UnmarshalBinary(test.data)
			if err == nil || (test.wantErr != nil && !errors.Is(err, test.wantErr)) {
				t.Fatalf("got %v, want %v", err, test.wantErr)
			}
		})
	}
}

func TestDecodeDevice(t *testing.T) {
	t.Parallel()

	tests := []struct {
		key     string
		records []nsdp.Record
		want    string
	}{
		{key: keyName, records: []nsdp.Record{{ID: 0x0003, Value: []byte(fakeName)}}, want: fakeName},
		{key: keyIP, records: []nsdp.Record{{ID: 0x0006, Value: []byte{172, 16, 0, 1}}}, want: "172.16.0.1"},
		{key: keyDHCP, records: []nsdp.Record{{ID: 0x000B, Value: []byte{1}}}, want: "true"},
		{key: "passwordencryption", records: []nsdp.Record{{ID: 0x0014, Value: []byte{0, 0, 0, 0x10}}},
			want: "Hash64"},
		{key: "passwordencryption", records: []nsdp.Record{{ID: 0x0014, Value: []byte{0, 0, 0, 0x09}}},
			want: "Hash32"},
		{key: "portspeeds", records: []nsdp.Record{
			{ID: 0x0C00, Value: []byte{1, 5, 1}},
			{ID: 0x0C00, Value: []byte{2, 0, 1}},
		}, want: "[1:1G 2:Down]"},
		{key: "vlansport", records: []nsdp.Record{{ID: 0x2400, Value: []byte{0, 1, 0xff}}},
			want: "[1:1+2+3+4+5+6+7+8]"},
		{key: "vlans802q", records: []nsdp.Record{{ID: 0x2800, Value: []byte{0, 1, 0x3f, 0xc0}}},
			want: "[1t1+2u3+4+5+6+7+8]"},
		// The members include the tagged ports, which are not untagged.
		{key: "vlans802q", records: []nsdp.Record{
			{ID: 0x2800, Value: []byte{0, 1, 0xff, 0x80}},
			{ID: 0x2800, Value: []byte{0, 20, 0x81, 0x81}},
		}, want: "[1t1u2+3+4+5+6+7+8 20t1+8u]"},
		{key: "pvids", records: []nsdp.Record{{ID: 0x3000, Value: []byte{1, 0, 2}}}, want: "[1:2]"},
		{key: "bandwidthlimitsin", records: []nsdp.Record{{ID: 0x4C00, Value: []byte{1, 0, 0, 0, 10}}},
			want: "[1:256Mbps]"},
		{key: "portmirroring", records: []nsdp.Record{{ID: 0x5C00, Value: []byte{4, 0, 34}}}, want: "4:3+7"},
		{key: "portmirroring", records: []nsdp.Record{{ID: 0x5C00, Value: []byte{0, 0, 0}}}, want: "Disabled"},
		{key: "igmpsnoopingvlan", records: []nsdp.Record{{ID: 0x6800, Value: []byte{0, 1, 0, 7}}}, want: "7"},
		{key: "igmpsnoopingvlan", records: []nsdp.Record{{ID: 0x6800, Value: []byte{0, 0, 0, 7}}}, want: "0"},
		// Switches send empty records for keys they do not support.
		{key: "model", records: []nsdp.Record{{ID: 0x0001}}, want: "-"},
		// Unknown records are skipped.
		{key: keyName, records: []nsdp.Record{{ID: 0x4242, Value: []byte{1}}}, want: "-"},
	}

	for _, test := range tests {
		t.Run(test.key+"="+test.want, func(t *testing.T) {
			t.Parallel()

			device, err := nsdp.DecodeDevice(test.records)
			if err != nil {
				t.Fatal(err)
			}

			recordType, err := nsdp.LookupRecordType(test.key)
			if err != nil {
				t.Fatal(err)
			}

			if got := recordType.Value(&device); got != test.want {
				t.Fatalf("got %q, want %q", got, test.want)
			}
		})
	}
}

func TestDecodeDeviceShortRecord(t *testing.T) {
	t.Parallel()

	_, err := nsdp.DecodeDevice([]nsdp.Record{{ID: 0x1000, Value: []byte{1, 2, 3}}})
	if !errors.Is(err, nsdp.ErrShortRecord) {
		t.Fatalf("got %v, want %v", err, nsdp.ErrShortRecord)
	}
}

func TestRecordTypeEncode(t *testing.T) {
	t.Parallel()

	tests := []struct {
		key     string
		text    string
		want    []byte
		wantErr error
	}{
		{key: keyName, text: "switch-0", want: []byte("switch-0")},
		{key: keyIP, text: "10.0.0.2", want: []byte{10, 0, 0, 2}},
		{key: keyIP, text: "::1", wantErr: nsdp.ErrInvalidValue},
		{key: keyDHCP, text: "true", want: []byte{1}},
		{key: keyDHCP, text: "false", want: []byte{0}},
		{key: keyDHCP, text: "maybe", wantErr: nsdp.ErrInvalidValue},
		{key: "portcount", text: "5", wantErr: nsdp.ErrNotWritable},
	}

	for _, test := range tests {
		t.Run(test.key+"="+test.text, func(t *testing.T) {
			t.Parallel()

			recordType, err := nsdp.LookupRecordType(test.key)
			if err != nil {
				t.Fatal(err)
			}

			record, err := recordType.Encode(test.text)
			if !errors.Is(err, test.wantErr) {
				t.Fatalf("got %v, want %v", err, test.wantErr)
			}

			if record.ID != recordType.ID && test.wantErr == nil || !bytes.Equal(record.Value, test.want) {
				t.Fatalf("got %+v, want value % x", record, test.want)
			}
		})
	}
}

func TestLookupRecordType(t *testing.T) {
	t.Parallel()

	recordType, err := nsdp.LookupRecordType("PortSpeeds")
	if err != nil || recordType.ID != 0x0C00 {
		t.Fatalf("got %+v, %v, want portspeeds", recordType, err)
	}

	_, err = nsdp.LookupRecordType("password")
	if !errors.Is(err, nsdp.ErrUnknownKey) {
		t.Fatalf("got %v, want %v", err, nsdp.ErrUnknownKey)
	}
}

func TestEncryptPassword(t *testing.T) {
	t.Parallel()

	tests := []struct {
		mode     nsdp.EncryptionMode
		password string
		want     []byte
		wantErr  error
	}{
		// The encryptions of netadm, which this package was ported from.
		{mode: nsdp.EncryptionModeNone, password: password, want: []byte(password)},
		{mode: nsdp.EncryptionModeSimple, password: password,
			want: []byte{0x3e, 0x15, 0x14, 0x1, 0x24, 0x2, 0x13, 0x16}},
		{mode: nsdp.EncryptionModeHash64, password: password,
			want: []byte{0xf4, 0x66, 0xb, 0x47, 0x96, 0xd, 0x6d, 0x3a}},
		// netadm fails for Hash32, so this is the hash of ProSafeLinux.
		{mode: nsdp.EncryptionModeHash32, password: password, want: []byte{0x93, 0xc, 0x2, 0x43}},
		// Only the first 20 characters are hashed, like the reference of
		// TestEncryptPasswordReference does.
		{mode: nsdp.EncryptionModeHash64, password: password + "123456789012345678",
			want: []byte{0xf4, 0x66, 0x3a, 0x72, 0xa2, 0x3c, 0x6e, 0x3a}},
		{mode: nsdp.EncryptionModeHash64, password: "", wantErr: nsdp.ErrInvalidPasswordLength},
		{mode: 0x42, password: password, wantErr: nsdp.ErrInvalidEncryptionMode},
	}

	for _, test := range tests {
		t.Run(test.mode.String(), func(t *testing.T) {
			t.Parallel()

			got, err := nsdp.EncryptPassword(test.mode, testMAC, testNonce, []byte(test.password))
			if !errors.Is(err, test.wantErr) {
				t.Fatalf("got %v, want %v", err, test.wantErr)
			}

			if !bytes.Equal(got, test.want) {
				t.Fatalf("got %#v, want %#v", got, test.want)
			}
		})
	}
}

func TestParseTarget(t *testing.T) {
	t.Parallel()

	tests := []struct {
		device  string
		want    nsdp.Target
		wantErr error
	}{
		{device: "all", want: nsdp.Target{}},
		{device: "10.0.0.1", want: nsdp.Target{IP: net.ParseIP("10.0.0.1")}},
		{device: "6c:cd:d6:b6:18:e2", want: nsdp.Target{MAC: testMAC}},
		{device: "switch-0", wantErr: nsdp.ErrInvalidTarget},
	}

	for _, test := range tests {
		t.Run(test.device, func(t *testing.T) {
			t.Parallel()

			got, err := nsdp.ParseTarget(test.device)
			if !errors.Is(err, test.wantErr) {
				t.Fatalf("got %v, want %v", err, test.wantErr)
			}

			if !got.IP.Equal(test.want.IP) || got.MAC.String() != test.want.MAC.String() {
				t.Fatalf("got %+v, want %+v", got, test.want)
			}
		})
	}
}

// TestEncryptPasswordReference checks the hash of CVE-2020-35221, as
// transcribed by github.com/mithro/go-netgear-switch-library.
func TestEncryptPasswordReference(t *testing.T) {
	t.Parallel()

	mac := net.HardwareAddr{0x12, 0x34, 0x56, 0x78, 0x9a, 0xbc}

	got, err := nsdp.EncryptPassword(nsdp.EncryptionModeHash64, mac, []byte{0x12, 0x34, 0x56, 0x78}, []byte(password))
	if err != nil {
		t.Fatal(err)
	}

	if want := []byte{0xc4, 0xaf, 0x7c, 0x00, 0xa6, 0xc4, 0x1a, 0x7d}; !bytes.Equal(got, want) {
		t.Fatalf("got % x, want % x", got, want)
	}
}

func TestResultError(t *testing.T) {
	t.Parallel()

	tests := []struct {
		header  nsdp.Header
		wantErr error
		wantMsg string
	}{
		{header: nsdp.Header{}},
		{header: nsdp.Header{Result: 0x0400}, wantErr: nsdp.ErrInvalidRecordLength},
		{header: nsdp.Header{Result: 0x0D00, FailedRecord: 0x001A}, wantErr: nsdp.ErrInvalidPassword,
			wantMsg: "invalid password for record 0x001A"},
		{header: nsdp.Header{Result: 0x0E00}, wantErr: nsdp.ErrInvalidPasswordLockdown},
		{header: nsdp.Header{Result: 0x0F00}, wantErr: nsdp.ErrOperationFailed,
			wantMsg: "operation failed with result code 0x0F00"},
	}

	for _, test := range tests {
		err := nsdp.ResultError(test.header)
		if !errors.Is(err, test.wantErr) || (test.wantErr == nil) != (err == nil) {
			t.Fatalf("result 0x%04X: got %v, want %v", test.header.Result, err, test.wantErr)
		}

		if test.wantMsg != "" && err.Error() != test.wantMsg {
			t.Fatalf("got %q, want %q", err, test.wantMsg)
		}
	}
}

func TestSetRejectsAllDevices(t *testing.T) {
	t.Parallel()

	client := nsdp.NewClient("lo", nsdp.WithPassword(password))

	_, err := client.Set(t.Context(), nsdp.Target{}, map[string]string{keyName: "x"})
	if !errors.Is(err, nsdp.ErrWriteAllDevices) {
		t.Fatalf("got %v, want %v", err, nsdp.ErrWriteAllDevices)
	}
}

func TestSetRequiresPassword(t *testing.T) {
	t.Parallel()

	_, err := nsdp.NewClient("lo").Set(t.Context(), nsdp.Target{IP: net.IPv4(127, 0, 0, 1)},
		map[string]string{keyName: "x"})
	if !errors.Is(err, nsdp.ErrNoPassword) {
		t.Fatalf("got %v, want %v", err, nsdp.ErrNoPassword)
	}
}

func TestGetRejectsAuthenticatedAllDevices(t *testing.T) {
	t.Parallel()

	_, err := nsdp.NewClient("lo", nsdp.WithPassword(password)).Get(t.Context(), nsdp.Target{}, []string{keyName})
	if !errors.Is(err, nsdp.ErrAuthAllDevices) {
		t.Fatalf("got %v, want %v", err, nsdp.ErrAuthAllDevices)
	}
}

//nolint:paralleltest // The fake switch binds the fixed ports of the protocol.
func TestGetAuthenticated(t *testing.T) {
	serveFakeSwitch(t)

	target := nsdp.Target{IP: net.IPv4(127, 0, 0, 1)}
	keys := []string{keyName, "portspeeds"}
	options := []nsdp.Option{nsdp.WithTimeout(200 * time.Millisecond)}

	_, err := nsdp.NewClient("lo", options...).Get(t.Context(), target, keys)
	if !errors.Is(err, nsdp.ErrOperationFailed) {
		t.Fatalf("got %v without password, want %v", err, nsdp.ErrOperationFailed)
	}

	_, err = nsdp.NewClient("lo", append(options, nsdp.WithPassword("wrong"))...).Get(t.Context(), target, keys)
	if !errors.Is(err, nsdp.ErrInvalidPassword) {
		t.Fatalf("got %v with a wrong password, want %v", err, nsdp.ErrInvalidPassword)
	}

	devices, err := nsdp.NewClient("lo", append(options, nsdp.WithPassword(password))...).Get(t.Context(), target, keys)
	if err != nil {
		t.Fatal(err)
	}

	portSpeeds, err := nsdp.LookupRecordType("portspeeds")
	if err != nil {
		t.Fatal(err)
	}

	if len(devices) != 1 || devices[0].Name != fakeName || portSpeeds.Value(&devices[0]) != "[1:1G 2:Down]" {
		t.Fatalf("got %+v, want the name and port speeds of the fake switch", devices)
	}
}

//nolint:paralleltest // The fake switch binds the fixed ports of the protocol.
func TestLocate(t *testing.T) {
	serveFakeSwitch(t)

	target := nsdp.Target{IP: net.IPv4(127, 0, 0, 1)}
	options := []nsdp.Option{nsdp.WithTimeout(200 * time.Millisecond), nsdp.WithRetries(0)}

	iface, err := nsdp.Locate(t.Context(), []string{missingIface, "lo"}, target, options...)
	if err != nil || iface != "lo" {
		t.Fatalf("got %q, %v, want the loopback interface", iface, err)
	}

	devices, err := nsdp.GetAll(t.Context(), []string{missingIface, "lo"}, target, []string{keyName},
		options...)
	if err != nil || len(devices) != 1 || devices[0].Name != fakeName {
		t.Fatalf("got %+v, %v, want the fake switch", devices, err)
	}

	_, err = nsdp.Locate(t.Context(), []string{missingIface}, target, options...)
	if !errors.Is(err, netswitch.ErrNoDevicesFound) {
		t.Fatalf("got %v, want %v", err, netswitch.ErrNoDevicesFound)
	}
}

// serveFakeSwitch serves a switch on localhost that only answers reads of the
// speeds of its ports if they are authenticated with a Hash64 token of
// password, and replaces its nonce on every read of it.
func serveFakeSwitch(t *testing.T) {
	t.Helper()

	var config net.ListenConfig

	conn, err := config.ListenPacket(t.Context(), "udp4", net.JoinHostPort("127.0.0.1", strconv.Itoa(nsdp.ServerPort)))
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = conn.Close() })

	go func() {
		nonce := []byte{1, 2, 3, 4}
		buf := make([]byte, 1500)

		for {
			size, addr, err := conn.ReadFrom(buf)
			if err != nil {
				return
			}

			var request nsdp.Message
			if request.UnmarshalBinary(buf[:size]) != nil {
				continue
			}

			response := answerFakeRequest(request, nonce)

			payload, err := response.MarshalBinary()
			if err != nil {
				return
			}

			_, _ = conn.WriteTo(payload, addr)
		}
	}()
}

// answerFakeRequest returns the response of the fake switch to a read, which
// increments the nonce if it is read.
func answerFakeRequest(request nsdp.Message, nonce []byte) nsdp.Message {
	response := nsdp.Message{Header: request.Header}
	response.Header.Operation = nsdp.ReadResponse
	copy(response.Header.ServerMAC[:], testMAC)

	records, authenticated, ok := authenticateFakeRequest(request.Records, nonce)
	if !ok {
		response.Header.Result = 0x0D00
		response.Header.FailedRecord = 0x001A

		return response
	}

	values := map[nsdp.RecordTypeID][]byte{
		nsdp.RecordMAC:                testMAC,
		nsdp.RecordName:               []byte(fakeName),
		nsdp.RecordPasswordEncryption: {0, 0, 0, 0x10},
	}

	for _, record := range records {
		if record.ID == nsdp.RecordPortSpeeds && !authenticated {
			return nsdp.Message{Header: nsdp.Header{Result: 0x0F00, Sequence: request.Header.Sequence}}
		}

		if record.ID == nsdp.RecordPortSpeeds {
			response.Records = append(response.Records,
				nsdp.Record{ID: record.ID, Value: []byte{1, 5, 1}}, nsdp.Record{ID: record.ID, Value: []byte{2, 0, 1}})

			continue
		}

		if record.ID == nsdp.RecordPasswordNonce {
			nonce[0]++
			values[record.ID] = bytes.Clone(nonce)
		}

		response.Records = append(response.Records, nsdp.Record{ID: record.ID, Value: values[record.ID]})
	}

	return response
}

// authenticateFakeRequest returns the records of a request without its
// credential, whether it had one and whether that is valid for the nonce.
func authenticateFakeRequest(records []nsdp.Record, nonce []byte) ([]nsdp.Record, bool, bool) {
	if len(records) == 0 || records[0].ID != 0x001A {
		return records, false, true
	}

	want, _ := nsdp.EncryptPassword(nsdp.EncryptionModeHash64, testMAC, nonce, []byte(password))

	return records[1:], true, bytes.Equal(records[0].Value, want)
}
