package components_test

import (
	"strings"
	"testing"

	"github.com/nicklasfrahm-dev/platform/pkg/ui/components"
)

func TestDropdown(t *testing.T) {
	t.Parallel()

	const days = "Days"

	options := []components.DropdownOption{{Value: "Hours", Label: "hours"}, {Value: days, Label: "days"}}

	tests := []struct {
		name     string
		value    string
		disabled bool
		want     []string
	}{
		{
			name:  "selected",
			value: days,
			want: []string{
				`<input type="hidden" name="unit" value="Days" data-dropdown-value>`,
				`<span data-dropdown-label>days</span>`,
				`id="unit-option-Days" role="option" aria-selected="true"`,
				`id="unit-option-Hours" role="option" aria-selected="false"`,
			},
		},
		{
			name:  "unknown value selects the first option",
			value: "Weeks",
			want:  []string{`value="Hours"`, `<span data-dropdown-label>hours</span>`},
		},
		{
			name:     "disabled submits nothing",
			value:    "Days",
			disabled: true,
			want:     []string{`value="Days" disabled data-dropdown-value`, `aria-controls="unit-options" disabled`},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			var html strings.Builder

			err := components.Dropdown("unit", "Unit", options, test.value, test.disabled).Render(t.Context(), &html)
			if err != nil {
				t.Fatal(err)
			}

			for _, want := range test.want {
				if !strings.Contains(html.String(), want) {
					t.Fatalf("dropdown does not contain %q:\n%s", want, html.String())
				}
			}
		})
	}
}
