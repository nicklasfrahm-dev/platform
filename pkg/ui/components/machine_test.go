package components_test

import (
	"strings"
	"testing"

	"github.com/nicklasfrahm-dev/platform/pkg/domain/machine"
	"github.com/nicklasfrahm-dev/platform/pkg/meta"
	"github.com/nicklasfrahm-dev/platform/pkg/ui/components"
)

func TestMachineDetailAssetLabel(t *testing.T) {
	t.Parallel()

	var html strings.Builder

	err := components.MachineDetail(machine.Machine{
		Metadata: meta.ObjectMeta{Name: "nuc-0001"},
	}).Render(t.Context(), &html)
	if err != nil {
		t.Fatal(err)
	}

	for _, want := range []string{
		`src="/app/machines/nuc-0001/label.png"`,
		`data-print-label="/app/machines/nuc-0001/label.png"`,
		`data-label-preview="/app/machines/nuc-0001/label.png"`,
		`data-label-zoom`,
	} {
		if !strings.Contains(html.String(), want) {
			t.Errorf("got no %s in %s", want, html.String())
		}
	}
}
