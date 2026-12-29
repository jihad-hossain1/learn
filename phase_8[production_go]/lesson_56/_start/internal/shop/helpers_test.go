package shop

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
	var invalid *InvalidError
	if !errors.As(err, &invalid) {
		t.Fatalf("got error %v, want an *InvalidError about %q", err, want)
	}
	got := slices.Sorted(maps.Keys(invalid.Fields))
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("got problems with %q, want %q", got, want)
	}
}
