package main

import (
	"errors"
	"maps"
	"slices"
	"testing"
)

// checkFields fails unless err complains about exactly these fields.
// No fields means: err must be nil.
func checkFields(t *testing.T, err error, want ...string) {
	t.Helper()
	if len(want) == 0 {
		if err != nil {
			t.Errorf("unexpected error: %v", err)
		}
		return
	}
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		t.Fatalf("got error %v, want an *APIError about %q", err, want)
	}
	got := slices.Sorted(maps.Keys(apiErr.Fields))
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("got problems with %q, want %q", got, want)
	}
}
