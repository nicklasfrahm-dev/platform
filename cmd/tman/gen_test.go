package main

import (
	"reflect"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestPoolLabelPatch(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		pool string
	}{
		{name: "worker pool", pool: "pi3"},
		{name: "controlplane pool", pool: "controlplane"},
		{name: "pool with dashes and dots", pool: "gpu-a.100"},
	}

	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			patch, err := poolLabelPatch(testCase.pool)
			if err != nil {
				t.Fatalf("poolLabelPatch(%q) returned error: %v", testCase.pool, err)
			}

			var got kubeNodeConfig

			err = yaml.Unmarshal(patch, &got)
			if err != nil {
				t.Fatalf("unmarshal patch: %v\n%s", err, patch)
			}

			want := kubeNodeConfig{
				APIVersion: "v1alpha1",
				Kind:       "KubeNodeConfig",
				Labels:     map[string]string{PoolLabel: testCase.pool},
			}

			if !reflect.DeepEqual(got, want) {
				t.Errorf("poolLabelPatch(%q) = %+v, want %+v", testCase.pool, got, want)
			}
		})
	}
}

func TestBuildPoolPatchArgs(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		patchFiles []string
		want       []string
	}{
		{
			name:       "label patch only",
			patchFiles: []string{"/tmp/pool-label-pi.yaml"},
			want: []string{
				"machineconfig", "patch", "/tmp/worker.yaml",
				patchFlag, "@/tmp/pool-label-pi.yaml",
				"--output", "gen/pi.yaml",
			},
		},
		{
			name:       "pool patch before label patch",
			patchFiles: []string{"patches/20-pool-pi.yaml", "/tmp/pool-label-pi.yaml"},
			want: []string{
				"machineconfig", "patch", "/tmp/worker.yaml",
				patchFlag, "@patches/20-pool-pi.yaml",
				patchFlag, "@/tmp/pool-label-pi.yaml",
				"--output", "gen/pi.yaml",
			},
		},
	}

	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			got := buildPoolPatchArgs("/tmp/worker.yaml", "gen/pi.yaml", testCase.patchFiles)
			if !reflect.DeepEqual(got, testCase.want) {
				t.Errorf("buildPoolPatchArgs() = %q, want %q", got, testCase.want)
			}
		})
	}
}
