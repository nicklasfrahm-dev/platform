package main

import "testing"

func TestCapitalizeFirst(t *testing.T) {
	t.Parallel()

	cases := map[string]string{
		"":                    "",
		"a":                   "A",
		"already Capitalized": "Already Capitalized",
		"starting server":     "Starting server",
		"über cool":           "Über cool",
	}

	for input, want := range cases {
		if got := capitalizeFirst(input); got != want {
			t.Errorf("capitalizeFirst(%q) = %q, want %q", input, got, want)
		}
	}
}
