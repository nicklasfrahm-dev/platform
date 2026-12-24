package task_test

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"testing"

	"github.com/nicklasfrahm-dev/platform/pkg/domain/cluster"
	"github.com/nicklasfrahm-dev/platform/pkg/domain/task"
)

const (
	clusterName = "prd-cph02"
	odroidImage = "ghcr.io/nicklasfrahm-dev/images/talos-installer/odroid-c4"
	odroidTag   = "1.14.7"
)

var errRegistry = errors.New("registry unavailable")

// fakeClusters plans upgrades of a cluster as given.
type fakeClusters struct {
	upgrade cluster.Upgrade
	err     error
}

func (f fakeClusters) PlanKubernetesUpgrade(context.Context, string) (cluster.Upgrade, error) {
	return f.upgrade, f.err
}

func (f fakeClusters) PlanTalosUpgrade(context.Context, string) (cluster.Upgrade, error) {
	return f.upgrade, f.err
}

// fakeImages lists the tags of images by repository and records the images
// it was asked for.
type fakeImages struct {
	tags      map[string][]string
	requested *[]string
}

func (f fakeImages) Versions(_ context.Context, repository *url.URL, name string) ([]string, error) {
	image := repository.Host + repository.Path + "/" + name
	*f.requested = append(*f.requested, image)

	tags, ok := f.tags[image]
	if !ok {
		return nil, fmt.Errorf("%w: %s", errRegistry, image)
	}

	return tags, nil
}

func talosUpgrade() cluster.Upgrade {
	return cluster.Upgrade{
		Cluster:  clusterName,
		From:     "v1.14.7",
		To:       "v1.14.9",
		Revision: baseCommit,
		Files:    map[string][]byte{"clusters/prd-cph02/meta.yaml": []byte("talosVersion: v1.14.9\n")},
		Images: []cluster.ImageUpgrade{
			{File: "a.yaml", Repository: "factory.talos.dev/installer/abc", From: "v1.14.7", To: "v1.14.9"},
			{File: "b.yaml", Repository: odroidImage, From: odroidTag, To: "1.14.9"},
		},
	}
}

func TestKubernetesUpgradeDriver(t *testing.T) {
	t.Parallel()

	driver := task.NewKubernetesUpgradeDriver(fakeClusters{upgrade: cluster.Upgrade{
		Cluster: clusterName, From: "v1.36.3", To: "v1.37.5", Revision: baseCommit,
		Files: map[string][]byte{"clusters/prd-cph02/meta.yaml": []byte("kubernetesVersion: v1.37.5\n")},
	}})

	change, err := driver.Plan(t.Context(), task.TaskSpec{Type: task.KubernetesUpgrade, Application: clusterName})
	if err != nil {
		t.Fatal(err)
	}

	if change.Title != "feat(config): upgrade Kubernetes of prd-cph02 to v1.37.5" || change.Base != baseCommit ||
		len(change.Files) != 1 || !strings.Contains(change.Description, "from v1.36.3 to v1.37.5") {
		t.Fatalf("got change %+v", change)
	}
}

func TestTalosUpgradeDriver(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		tags map[string][]string
		err  error
	}{
		{name: "published", tags: map[string][]string{odroidImage: {odroidTag, "1.14.9-sd", "1.14.9"}}},
		{name: "not published", tags: map[string][]string{odroidImage: {odroidTag}}, err: task.ErrInvalid},
		{name: "registry unavailable", tags: map[string][]string{}, err: errRegistry},
	}

	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			var requested []string

			driver := task.NewTalosUpgradeDriver(fakeClusters{upgrade: talosUpgrade()},
				fakeImages{tags: testCase.tags, requested: &requested})

			change, err := driver.Plan(t.Context(), task.TaskSpec{Type: task.TalosUpgrade, Application: clusterName})
			if !errors.Is(err, testCase.err) {
				t.Fatalf("got error %v, want %v", err, testCase.err)
			}

			// The image factory builds every release, so only the
			// self-built installer is checked.
			if len(requested) != 1 || requested[0] != odroidImage {
				t.Fatalf("got tags of %v requested, want only %s", requested, odroidImage)
			}

			if testCase.err == nil && (change.Title != "feat(config): upgrade Talos of prd-cph02 to v1.14.9" ||
				!strings.Contains(change.Description, "`"+odroidImage+"`")) {
				t.Fatalf("got change %+v", change)
			}
		})
	}
}

func TestClusterUpgradeInvalid(t *testing.T) {
	t.Parallel()

	for _, cause := range []error{cluster.ErrUpToDate, cluster.ErrNotFound, cluster.ErrInvalidMeta} {
		drivers := []task.Driver{
			task.NewKubernetesUpgradeDriver(fakeClusters{err: cause}),
			task.NewTalosUpgradeDriver(fakeClusters{err: cause}, fakeImages{}),
		}

		for _, driver := range drivers {
			_, err := driver.Plan(t.Context(), task.TaskSpec{Application: clusterName})
			if !errors.Is(err, task.ErrInvalid) || !errors.Is(err, cause) {
				t.Errorf("got %v, want %v wrapping %v", err, task.ErrInvalid, cause)
			}
		}
	}
}

func TestRollsOutKubernetes(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		taskType task.TaskType
		upgrades []task.TaskUpgrade
		want     bool
	}{
		{name: "kubernetes", upgrades: []task.TaskUpgrade{task.TaskUpgradeKubernetes}, want: true},
		{name: "talos", upgrades: []task.TaskUpgrade{task.TaskUpgradeTalos}},
		{name: "both", upgrades: []task.TaskUpgrade{task.TaskUpgradeTalos, task.TaskUpgradeKubernetes}},
		{name: "config change"},
		{
			name:     "other type",
			taskType: task.KubernetesUpgrade,
			upgrades: []task.TaskUpgrade{task.TaskUpgradeKubernetes},
		},
	}

	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			taskType := testCase.taskType
			if taskType == "" {
				taskType = task.TalosRollout
			}

			rollout := task.Task{
				Spec:   task.TaskSpec{Type: taskType, Application: clusterName},
				Status: task.TaskStatus{Upgrades: testCase.upgrades},
			}

			if got := task.RollsOutKubernetes(rollout); got != testCase.want {
				t.Errorf("RollsOutKubernetes() = %v, want %v", got, testCase.want)
			}
		})
	}
}
