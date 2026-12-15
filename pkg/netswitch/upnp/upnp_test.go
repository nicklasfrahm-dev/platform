package upnp_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/nicklasfrahm-dev/platform/pkg/netswitch/upnp"
)

// rootDescGS308EPP is the description served by a GS308EPP with firmware V2.0.0.5.
const rootDescGS308EPP = `<?xml version="1.0"?><root xmlns="urn:schemas-upnp-org:device-1-0" configId="7544">` +
	`<specVersion><major>1</major><minor>1</minor></specVersion><device>` +
	`<deviceType>urn:schemas-upnp-org:device:InternetGatewayDevice:1</deviceType>` +
	`<friendlyName>gs308epp-0001-AC71A8</friendlyName><manufacturer>NETGEAR</manufacturer>` +
	`<modelDescription>NETGEAR Switch</modelDescription><modelName>GS308EPP</modelName>` +
	`<modelNumber>GS308EPP</modelNumber><firmwareVersion>V2.0.0.5</firmwareVersion>` +
	`<macAddress>C8:9E:43:AC:71:A8</macAddress><subMask>255.255.255.0</subMask></device></root>`

func TestDescribe(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(rootDescGS308EPP))
	}))
	defer server.Close()

	device, err := upnp.Describe(t.Context(), server.URL+"/rootDesc.xml")
	if err != nil {
		t.Fatal(err)
	}

	if device.Name != "gs308epp-0001" || device.Model != "GS308EPP" ||
		device.MAC.String() != "c8:9e:43:ac:71:a8" || device.Firmware != "V2.0.0.5" {
		t.Fatalf("got %+v, want the GS308EPP", device)
	}
}

func TestDescribeNotFound(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.NotFoundHandler())
	defer server.Close()

	_, err := upnp.Describe(t.Context(), server.URL+"/rootDesc.xml")
	if err == nil {
		t.Fatal("got no error, want one")
	}
}

func TestSwitchLocation(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		packet string
		want   string
	}{
		{
			name: "netgear switch",
			packet: "HTTP/1.1 200 OK\r\nSERVER: Linux UPnP/1.0 netgear_switch/1.0\r\n" +
				"LOCATION: http://10.0.0.2:5000/rootDesc.xml\r\n\r\n",
			want: "http://10.0.0.2:5000/rootDesc.xml",
		},
		{
			name:   "other device",
			packet: "HTTP/1.1 200 OK\r\nSERVER: Linux UPnP/1.0 router/1.0\r\nLOCATION: http://10.0.0.1/desc.xml\r\n\r\n",
		},
		{name: "garbage", packet: "garbage"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			if got := upnp.SwitchLocation([]byte(test.packet)); got != test.want {
				t.Fatalf("got %q, want %q", got, test.want)
			}
		})
	}
}
