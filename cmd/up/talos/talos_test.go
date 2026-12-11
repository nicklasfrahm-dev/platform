package talos

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/nicklasfrahm-dev/platform/cmd/up/internal/cli"
	"github.com/nicklasfrahm-dev/platform/pkg/talos"
	"github.com/nicklasfrahm-dev/platform/pkg/talos/talostest"
)

var errNoKubeconfig = errors.New("no kubeconfig")

const talosMeta = `
name: cph99
endpoint: https://cph99.example.com:6443
talosVersion: v1.14.7
pools:
  - name: controlplane
    role: controlplane
    nodes:
      - name: alpaca
        host: 10.0.0.1
  - name: pi5
    role: worker
    nodes:
      - name: elk
        host: 10.0.0.15
`

// readyNode returns a Kubernetes node called name that is ready.
func readyNode(name string) *corev1.Node {
	return &corev1.Node{
		Name: name,
		Status: corev1.NodeStatus{Conditions: []corev1.NodeCondition{
			{Type: corev1.NodeReady, Status: corev1.ConditionTrue},
		}},
	}
}

// newTestTalosSession returns a session for a cluster cph99 with talosMeta in
// a temporary directory of clusters, whose nodes are nodes and ready in
// Kubernetes, which writes to out.
func newTestTalosSession(t *testing.T, out *bytes.Buffer, nodes *talostest.Nodes) *talosSession {
	t.Helper()

	home := filepath.Join(t.TempDir(), "clusters")

	err := os.MkdirAll(filepath.Join(home, "cph99", "patches"), 0o750)
	if err != nil {
		t.Fatal(err)
	}

	err = os.WriteFile(filepath.Join(home, "cph99", "meta.yaml"), []byte(talosMeta), 0o600)
	if err != nil {
		t.Fatal(err)
	}

	err = os.WriteFile(filepath.Join(home, "cph99", "patches", "00-dns.yaml"),
		[]byte("machine:\n  network:\n    nameservers:\n      - 9.9.9.9\n"), 0o600)
	if err != nil {
		t.Fatal(err)
	}

	return &talosSession{
		out:          out,
		style:        cli.NewStyler(out),
		home:         home,
		pollInterval: time.Millisecond,
		dial:         nodes.Dialer,
		kubernetes: func() (*talos.KubernetesNodes, error) {
			return &talos.KubernetesNodes{Client: fake.NewClientset(readyNode("alpaca"), readyNode("elk"))}, nil
		},
	}
}

func TestTalosGenerate(t *testing.T) {
	t.Parallel()

	var out bytes.Buffer

	session := newTestTalosSession(t, &out, &talostest.Nodes{})
	dir := filepath.Join(session.home, "cph99")

	err := session.generate("cph99")
	if err != nil {
		t.Fatal(err)
	}

	want := "Generating Talos configs for \"cph99\" (Talos v1.14.7)\n\n" +
		"Generated secret bundle " + filepath.Join(dir, "secrets.yaml") + "\n" +
		"Generated configs with 1 patch\n" +
		"Installed " + filepath.Join(dir, "talosconfig") + "\n" +
		"Generated " + filepath.Join(dir, "gen", "controlplane.yaml") + "  controlplane, 1 node\n" +
		"Generated " + filepath.Join(dir, "gen", "pi5.yaml") + strings.Repeat(" ", 11) + "worker, 1 node\n" +
		"\nGenerated configs for \"cph99\".\n" +
		"Run `up talos apply cph99 --cluster-home " + session.home + "` to apply them.\n"

	if got := out.String(); got != want {
		t.Fatalf("got output\n%s\nwant\n%s", got, want)
	}

	for _, file := range []string{"talosconfig", "gen/controlplane.yaml", "gen/pi5.yaml"} {
		_, err := os.Stat(filepath.Join(dir, file))
		if err != nil {
			t.Fatalf("want %s to be generated: %v", file, err)
		}
	}
}

// talosApplyTest is a test case of TestTalosApply.
type talosApplyTest struct {
	name     string
	reject   map[string]bool
	missing  string
	reboot   bool
	wantOut  string
	wantErr  string
	wantHint string
}

// talosApplyTests are the test cases of TestTalosApply.
func talosApplyTests() []talosApplyTest {
	return []talosApplyTest{
		{
			name: "applied",
			wantOut: "Applying Talos configs to \"cph99\"\n\n" +
				"controlplane\n" +
				"  alpaca  10.0.0.1   applied\n" +
				"pi5 worker\n" +
				"  elk     10.0.0.15  applied\n" +
				"\nApplied configs to 2 nodes of \"cph99\".\n",
		},
		{
			name:   "rebooted",
			reboot: true,
			wantOut: "Applying Talos configs to \"cph99\" and rebooting its nodes\n\n" +
				"controlplane\n" +
				"  alpaca  10.0.0.1   applied, rebooted and ready after 0s\n" +
				"pi5 worker\n" +
				"  elk     10.0.0.15  applied, rebooted and ready after 0s\n" +
				"\nApplied configs to 2 nodes of \"cph99\".\n",
		},
		{
			name:   "rejected",
			reject: map[string]bool{"10.0.0.1": true},
			wantOut: "Applying Talos configs to \"cph99\"\n\n" +
				"controlplane\n" +
				"  alpaca  10.0.0.1   applying\n" +
				"      Config rejected, also in maintenance mode: config rejected.\n" +
				"pi5 worker\n" +
				"  elk     10.0.0.15  applied\n\n",
			wantErr: "1 of 2 nodes failed",
		},
		{
			name:    "missing config",
			missing: "pi5",
			wantOut: "Applying Talos configs to \"cph99\"\n\n" +
				"controlplane\n" +
				"  alpaca  10.0.0.1   applied\n" +
				"pi5 worker\n" +
				"  elk     10.0.0.15  missing ",
			wantErr:  "1 of 2 nodes failed",
			wantHint: "Generate the missing configs with `up talos gen cph99",
		},
	}
}

func TestTalosApply(t *testing.T) {
	t.Parallel()

	for _, test := range talosApplyTests() {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			var out bytes.Buffer

			session := newTestTalosSession(t, &out, &talostest.Nodes{Reject: test.reject})

			err := session.generate("cph99")
			if err != nil {
				t.Fatal(err)
			}

			if test.missing != "" {
				_ = os.Remove(filepath.Join(session.home, "cph99", "gen", test.missing+".yaml"))
			}

			out.Reset()

			err = session.apply(t.Context(), "cph99", test.reboot)
			assertCLIError(t, err, test.wantErr, test.wantHint)

			if got := out.String(); !strings.HasPrefix(got, test.wantOut) {
				t.Fatalf("got output\n%s\nwant it to start with\n%s", got, test.wantOut)
			}
		})
	}
}

// assertCLIError asserts that err has the message wantErr, or is nil if it is
// empty, and a hint that starts with wantHint.
func assertCLIError(t *testing.T, err error, wantErr, wantHint string) {
	t.Helper()

	got := ""
	if err != nil {
		got = err.Error()
	}

	if got != wantErr {
		t.Fatalf("got error %q, want %q", got, wantErr)
	}

	if !strings.HasPrefix(cli.HintOf(err), wantHint) {
		t.Fatalf("got hint %q, want it to start with %q", cli.HintOf(err), wantHint)
	}
}

func TestTalosErrors(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		cluster  string
		generate bool
		reboot   bool
		wantErr  string
		wantHint string
	}{
		{
			name:     "unknown cluster",
			cluster:  "cph00",
			wantErr:  `unknown cluster "cph00"`,
			wantHint: "Run up in the root of the platform repository",
		},
		{
			name:     "missing kubeconfig",
			cluster:  "cph99",
			generate: true,
			reboot:   true,
			wantErr:  errNoKubeconfig.Error(),
			wantHint: "Add the kubeconfig of the cluster with `up cluster kubeconfig cph99`.",
		},
		{
			name:     "missing talosconfig",
			cluster:  "cph99",
			wantErr:  "talosconfig not found in ",
			wantHint: "Generate it with `up talos gen cph99",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			var out bytes.Buffer

			session := newTestTalosSession(t, &out, &talostest.Nodes{})
			session.kubernetes = func() (*talos.KubernetesNodes, error) { return nil, errNoKubeconfig }

			if test.generate {
				err := session.generate(test.cluster)
				if err != nil {
					t.Fatal(err)
				}
			}

			err := session.apply(t.Context(), test.cluster, test.reboot)
			if err == nil || !strings.HasPrefix(err.Error(), test.wantErr) {
				t.Fatalf("got error %v, want it to start with %q", err, test.wantErr)
			}

			if !strings.HasPrefix(cli.HintOf(err), test.wantHint) {
				t.Fatalf("got hint %q, want it to start with %q", cli.HintOf(err), test.wantHint)
			}
		})
	}
}
