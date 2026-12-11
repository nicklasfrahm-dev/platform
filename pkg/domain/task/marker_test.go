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
			name:   "targets",
			marker: task.Marker{Type: task.ChartUpgrade, Targets: []task.TaskTarget{{Service: dexChart, Key: postgres}}},
			want:   task.TaskSpec{Type: task.ChartUpgrade, Targets: []task.TaskTarget{{Service: dexChart, Key: postgres}}},
		},
		{
			name:   "earlier upgrade",
			marker: task.Marker{Type: task.ChartUpgrade, Target: dexChart},
			want:   task.TaskSpec{Type: task.ChartUpgrade, Targets: []task.TaskTarget{{Service: dexChart}}},
		},
		{
			name:   "earlier release",
			marker: task.Marker{Type: task.ChartRelease, Target: dexChart},
			want:   task.TaskSpec{Type: task.ChartRelease, Application: dexChart},
		},
	}

	for _, testCase := range tests {
		if got := testCase.marker.Spec(); !reflect.DeepEqual(got, testCase.want) {
			t.Errorf("%s: got %+v, want %+v", testCase.name, got, testCase.want)
		}
	}
}
