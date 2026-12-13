package machine_test

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"testing/fstest"

	"github.com/nicklasfrahm-dev/platform/pkg/domain/configuration"
	"github.com/nicklasfrahm-dev/platform/pkg/domain/machine"
	"github.com/nicklasfrahm-dev/platform/pkg/meta"
)

// revision is the commit of the test configuration.
const revision = "abc"

type staticSource struct {
	files fstest.MapFS
}

func (s staticSource) Snapshot(context.Context) (*configuration.Snapshot, error) {
	return &configuration.Snapshot{FS: s.files, Revision: configuration.Revision{Commit: revision}}, nil
}

func newService() *machine.Service {
	return machine.NewService(machine.NewRepository(staticSource{files: fstest.MapFS{
		"deploy/machines/alpaca.yaml": {Data: []byte(`apiVersion: cloud.nicklasfrahm.dev/v1
kind: Machine
metadata:
  name: alpaca
spec:
  interfaces:
    - name: "enp1s0"
      mac: "60:be:b4:19:ef:f4"
`)},
		"deploy/machines/ant.yaml": {Data: []byte(`apiVersion: cloud.nicklasfrahm.dev/v1
kind: Machine
metadata:
  name: ant
spec:
  hardware:
    vendor: "FriendlyElec"
    model: "NanoPiR5S"
  interfaces:
    - mac: "32:de:fa:97:71:4f"
`)},
		// A machine without a name in its metadata is named after its file.
		"deploy/machines/bison.yaml": {Data: []byte(`spec:
  interfaces: []
`)},
		"deploy/machines/README.md": {Data: []byte("Not a machine.")},
		"clusters/cph02/meta.yaml": {Data: []byte(`name: cph02
domain: example.com
pools:
  - name: controlplane
    role: controlplane
    nodes:
      - name: alpaca
        host: 10.0.20.1
`)},
	}}))
}

func TestList(t *testing.T) {
	t.Parallel()

	list, err := newService().List(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	if list.APIVersion != meta.APIVersion || list.Kind != machine.KindMachineList ||
		list.Metadata.ResourceVersion != revision {
		t.Fatalf("unexpected list type %s %s at %q", list.APIVersion, list.Kind, list.Metadata.ResourceVersion)
	}

	names := make([]string, 0, len(list.Items))
	for _, item := range list.Items {
		names = append(names, item.Metadata.Name)
	}

	if want := []string{"alpaca", "ant", "bison"}; !reflect.DeepEqual(names, want) {
		t.Fatalf("got machines %v, want %v", names, want)
	}
}

func TestGet(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		want machine.Machine
	}{
		{
			name: "assigned to a cluster",
			want: machine.Machine{
				APIVersion: meta.APIVersion,
				Kind:       machine.KindMachine,
				Metadata:   meta.Object("alpaca", revision),
				Spec: machine.MachineSpec{
					Interfaces: []machine.NetworkInterface{{Name: "enp1s0", MAC: "60:be:b4:19:ef:f4"}},
				},
				Status: machine.MachineStatus{
					File: "deploy/machines/alpaca.yaml",
					Nodes: []machine.NodeReference{{
						Cluster:  "cph02",
						Pool:     "controlplane",
						Role:     "controlplane",
						Host:     "10.0.20.1",
						Hostname: "alpaca.srv.example.com",
					}},
				},
			},
		},
		{
			name: "with hardware but unassigned",
			want: machine.Machine{
				APIVersion: meta.APIVersion,
				Kind:       machine.KindMachine,
				Metadata:   meta.Object("ant", revision),
				Spec: machine.MachineSpec{
					Hardware:   &machine.Hardware{Vendor: "FriendlyElec", Model: "NanoPiR5S"},
					Interfaces: []machine.NetworkInterface{{MAC: "32:de:fa:97:71:4f"}},
				},
				Status: machine.MachineStatus{File: "deploy/machines/ant.yaml", Nodes: []machine.NodeReference{}},
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			got, err := newService().Get(t.Context(), test.want.Metadata.Name)
			if err != nil {
				t.Fatal(err)
			}

			if !reflect.DeepEqual(got, test.want) {
				t.Fatalf("got %+v, want %+v", got, test.want)
			}
		})
	}
}

func TestGetNotFound(t *testing.T) {
	t.Parallel()

	_, err := newService().Get(t.Context(), "zebra")
	if !errors.Is(err, machine.ErrNotFound) {
		t.Fatalf("got error %v, want %v", err, machine.ErrNotFound)
	}
}
