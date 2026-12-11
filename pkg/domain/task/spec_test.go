package task_test

import (
	"errors"
	"reflect"
	"testing"

	"github.com/nicklasfrahm-dev/platform/pkg/domain/task"
)

func TestParseTargets(t *testing.T) {
	t.Parallel()

	tests := []struct {
		text string
		want []task.TaskTarget
	}{
		{text: "", want: nil},
		{text: target, want: []task.TaskTarget{{Service: target}}},
		{
			text: "cert-manager, envoy-gateway:image.tag",
			want: []task.TaskTarget{{Service: target}, {Service: "envoy-gateway", Key: imageTag}},
		},
	}

	for _, testCase := range tests {
		got, err := task.ParseTargets(testCase.text)
		if err != nil || !reflect.DeepEqual(got, testCase.want) {
			t.Errorf("got %+v, %v for %q, want %+v", got, err, testCase.text, testCase.want)
		}
	}

	for _, text := range []string{"cert-manager,", ":image.tag"} {
		_, err := task.ParseTargets(text)
		if !errors.Is(err, task.ErrInvalid) {
			t.Errorf("got %v for %q, want %v", err, text, task.ErrInvalid)
		}
	}
}

func TestFormatTargets(t *testing.T) {
	t.Parallel()

	text := "cert-manager,envoy-gateway:image.tag"

	targets, err := task.ParseTargets(text)
	if err != nil {
		t.Fatal(err)
	}

	if got := task.FormatTargets(targets); got != text {
		t.Fatalf("got %q, want %q", got, text)
	}
}

func TestOverlaps(t *testing.T) {
	t.Parallel()

	release := func(application string, services ...string) task.TaskSpec {
		spec := upgradeSpec(services...)
		spec.Type, spec.Application = task.ChartRelease, application

		return spec
	}

	tests := []struct {
		name string
		a, b task.TaskSpec
		want bool
	}{
		{name: "shared chart", a: upgradeSpec(dexChart, target), b: upgradeSpec(target), want: true},
		{name: "other charts", a: upgradeSpec(dexChart), b: upgradeSpec(target), want: false},
		{name: "other type", a: upgradeSpec(target), b: release(target, target), want: false},
		{name: "release to all", a: release(target), b: release(target, "edge"), want: true},
		{name: "release to other services", a: release(target, "gateway"), b: release(target, "edge"), want: false},
		{name: "other application", a: release(target), b: release(dexChart), want: false},
	}

	for _, testCase := range tests {
		if got := task.Overlaps(testCase.a, testCase.b); got != testCase.want {
			t.Errorf("%s: got %v, want %v", testCase.name, got, testCase.want)
		}
	}
}
