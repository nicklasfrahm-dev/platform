package task_test

import (
	"reflect"
	"testing"

	"github.com/nicklasfrahm-dev/platform/pkg/domain/task"
)

// postgres is a dependency of the dex chart.
const postgres = "postgres"

func TestMarkerSpec(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		marker task.Marker
		want   task.TaskSpec
	}{
		{
			name: "targets",
			marker: task.Marker{
				Type: task.ChartUpgrade, Application: dexChart, Targets: []task.TaskTarget{{Service: postgres}},
			},
			want: task.TaskSpec{Type: task.ChartUpgrade, Application: dexChart, Targets: []task.TaskTarget{{Service: postgres}}},
		},
		{
			name:   "earlier upgrade",
			marker: task.Marker{Type: task.ChartUpgrade, Target: dexChart},
			want:   task.TaskSpec{Type: task.ChartUpgrade, Application: dexChart},
		},
		{
			name:   "pinned release",
			marker: task.Marker{Type: task.ChartRelease, Application: dexChart, Version: "1.2.0"},
			want:   task.TaskSpec{Type: task.ChartRelease, Application: dexChart, Version: "1.2.0"},
		},
		{
			name:   "earlier release",
			marker: task.Marker{Type: task.ChartRelease, Target: dexChart},
			want:   task.TaskSpec{Type: task.ChartRelease, Application: dexChart},
		},
		{
			name:   "earlier talos release",
			marker: task.Marker{Type: "PatchUpgrade", Application: organization},
			want:   task.TaskSpec{Type: task.TalosRelease, Application: organization},
		},
	}

	for _, testCase := range tests {
		if got := testCase.marker.Spec(); !reflect.DeepEqual(got, testCase.want) {
			t.Errorf("%s: got %+v, want %+v", testCase.name, got, testCase.want)
		}
	}
}
