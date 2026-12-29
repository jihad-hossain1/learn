package shop

import (
	"strings"
	"testing"
)

func TestProductValidate(t *testing.T) {
	tests := []struct {
		name   string
		change func(*Product) // starts from a valid product
		want   []string       // fields with a problem
	}{
		{"valid", func(p *Product) {}, nil},
		{"no id", func(p *Product) { p.ID = "" }, []string{"id"}},
		{"small letters in id", func(p *Product) { p.ID = "lap-1" }, []string{"id"}},
		{"two dashes", func(p *Product) { p.ID = "LAP--1" }, []string{"id"}},
		{"longest id", func(p *Product) { p.ID = strings.Repeat("A", 20) }, nil},
		{"id too long", func(p *Product) { p.ID = strings.Repeat("A", 21) }, []string{"id"}},
		{"longest name, in Bangla", func(p *Product) { p.Name = strings.Repeat("ক", 100) }, nil},
		{"name too long", func(p *Product) { p.Name = strings.Repeat("ক", 101) }, []string{"name"}},
		{"unknown category", func(p *Product) { p.Category = "cars" }, []string{"category"}},
		{"free", func(p *Product) { p.Price = 0 }, []string{"price"}},
		{"sold out is fine", func(p *Product) { p.Stock = 0 }, nil},
		{"negative stock", func(p *Product) { p.Stock = -1 }, []string{"stock"}},
		{"everything wrong", func(p *Product) { *p = Product{Stock: -1} },
			[]string{"id", "name", "category", "price", "stock"}},

		// What the database can't store must be refused here.
		{"price too large for the column", func(p *Product) { p.Price = 3_000_000_000 }, []string{"price"}},
		{"stock too large for the column", func(p *Product) { p.Stock = 3_000_000_000 }, []string{"stock"}},
		{"zero character in name", func(p *Product) { p.Name = "a\x00b" }, []string{"name"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := Product{ID: "LAP-1", Name: "Laptop", Category: "computers", Price: 74500, Stock: 10}
			tt.change(&p)
			checkFields(t, p.Validate(), tt.want...)
		})
	}
}
