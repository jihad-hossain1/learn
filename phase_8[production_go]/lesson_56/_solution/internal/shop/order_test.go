package shop

import (
	"fmt"
	"testing"
)

func TestCheckLines(t *testing.T) {
	// many returns n different, valid lines.
	many := func(n int) []OrderLine {
		var lines []OrderLine
		for i := range n {
			lines = append(lines, OrderLine{fmt.Sprintf("P-%d", i), 1})
		}
		return lines
	}
	tests := []struct {
		name  string
		items []OrderLine
		want  []string
	}{
		{"one item", []OrderLine{{"LAP-1", 1}}, nil},
		{"no items", nil, []string{"items"}},
		{"20 items", many(20), nil},
		{"21 items", many(21), []string{"items"}},
		{"largest quantity", []OrderLine{{"LAP-1", 100}}, nil},
		{"quantity too large", []OrderLine{{"LAP-1", 101}}, []string{"items[0].quantity"}},
		{"quantity zero", []OrderLine{{"LAP-1", 0}}, []string{"items[0].quantity"}},
		{"second line is wrong", []OrderLine{{"LAP-1", 1}, {"", 1}}, []string{"items[1].productId"}},
		{"same product twice", []OrderLine{{"LAP-1", 1}, {"MOU-1", 1}, {"LAP-1", 2}}, []string{"items[2].productId"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			checkFields(t, CheckLines(tt.items), tt.want...)
		})
	}
}

func BenchmarkCheckLines(b *testing.B) {
	for _, n := range []int{1, 20, 3000} {
		var lines []OrderLine
		for i := range n {
			lines = append(lines, OrderLine{fmt.Sprintf("P-%d", i), 1})
		}
		b.Run(fmt.Sprintf("lines=%d", n), func(b *testing.B) {
			for b.Loop() {
				_ = CheckLines(lines)
			}
		})
	}
}
