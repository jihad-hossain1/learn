package main

import (
	"fmt"
	"strings"
	"testing"
)

func BenchmarkOrderValidate(b *testing.B) {
	for _, n := range []int{1, 20, 3000} {
		var req OrderRequest
		for i := range n {
			req.Items = append(req.Items, OrderLine{fmt.Sprintf("P-%d", i), 1})
		}
		b.Run(fmt.Sprintf("lines=%d", n), func(b *testing.B) {
			for b.Loop() {
				req.validate()
			}
		})
	}
}

// The most expensive order that fits into 64 KiB.
func BenchmarkHugeOrder(b *testing.B) {
	var body strings.Builder
	body.WriteString(`{"items":[{"productId":"X"}`)
	for i := 0; body.Len() < maxBody-50; i++ {
		fmt.Fprintf(&body, `,{"productId":"%x"}`, i)
	}
	body.WriteString(`]}`)
	shop := newShop()
	for b.Loop() {
		if resp := shop.as(b, "rahim", "POST", "/orders", body.String()); resp.StatusCode != 422 {
			b.Fatal(resp.StatusCode)
		}
	}
}
