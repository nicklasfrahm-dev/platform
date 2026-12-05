// Package machine implements the machine domain: the physical machines of the
// platform and the cluster nodes that run on them.
package machine

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/nicklasfrahm-dev/platform/pkg/domain/cluster"
	"github.com/nicklasfrahm-dev/platform/pkg/meta"
)

const (
	// KindMachine is the kind of machine resources.
	KindMachine = "Machine"
	// KindMachineList is the kind of lists of machines.
	KindMachineList = "MachineList"
)

// ErrNotFound is returned if a machine does not exist.
var ErrNotFound = errors.New("machine not found")

// Service provides read access to machines.
type Service struct {
	repo *Repository
}

// NewService creates a service backed by repo.
func NewService(repo *Repository) *Service {
	return &Service{repo: repo}
}

// List returns all machines sorted by name.
func (s *Service) List(ctx context.Context) (MachineList, error) {
	state, err := s.repo.Load(ctx)
	if err != nil {
		return MachineList{}, err
	}

	nodes := nodesByMachine(state.Clusters)

	machines := make([]Machine, 0, len(state.Machines))
	for _, definition := range state.Machines {
		machines = append(machines, newMachine(definition, nodes[definition.Name()], state.Revision.Commit))
	}

	slices.SortFunc(machines, func(a, b Machine) int {
		return cmp.Compare(a.Metadata.Name, b.Metadata.Name)
	})

	return MachineList{
		APIVersion: meta.APIVersion,
		Kind:       KindMachineList,
		Metadata:   meta.List(state.Revision.Commit),
		Items:      machines,
	}, nil
}

// Get returns a single machine.
func (s *Service) Get(ctx context.Context, name string) (Machine, error) {
	state, err := s.repo.Load(ctx)
	if err != nil {
		return Machine{}, err
	}

	for _, definition := range state.Machines {
		if definition.Name() == name {
			return newMachine(definition, nodesByMachine(state.Clusters)[name], state.Revision.Commit), nil
		}
	}

	return Machine{}, fmt.Errorf("%w: %s", ErrNotFound, name)
}

// nodesByMachine maps machine names to the cluster nodes of the same name,
// sorted by cluster as the clusters are.
func nodesByMachine(clusters []cluster.Meta) map[string][]NodeReference {
	nodes := make(map[string][]NodeReference)

	for _, definition := range clusters {
		for _, pool := range definition.Pools {
			for _, node := range pool.Nodes {
				nodes[node.Name] = append(nodes[node.Name], NodeReference{
					Cluster:  definition.Dir,
					Pool:     pool.Name,
					Role:     pool.Role,
					Host:     node.Host,
					Hostname: definition.Hostname(node.Name),
				})
			}
		}
	}

	return nodes
}

func newMachine(definition Definition, nodes []NodeReference, revision string) Machine {
	var hardware *Hardware
	if definition.Spec.Hardware != nil {
		hardware = &Hardware{Vendor: definition.Spec.Hardware.Vendor, Model: definition.Spec.Hardware.Model}
	}

	interfaces := make([]NetworkInterface, 0, len(definition.Spec.Interfaces))
	for _, iface := range definition.Spec.Interfaces {
		interfaces = append(interfaces, NetworkInterface{Name: iface.Name, MAC: iface.MAC})
	}

	if nodes == nil {
		nodes = []NodeReference{}
	}

	return Machine{
		APIVersion: meta.APIVersion,
		Kind:       KindMachine,
		Metadata:   meta.Object(definition.Name(), revision),
		Spec:       MachineSpec{Hardware: hardware, Interfaces: interfaces},
		Status:     MachineStatus{File: definition.File, Nodes: nodes},
	}
}
