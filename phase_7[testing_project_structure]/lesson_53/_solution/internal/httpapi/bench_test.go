package httpapi

import (
	"fmt"
	"strings"
	"testing"
)

// The most expensive order that fits into 64 KiB.
func BenchmarkHugeOrder(b *testing.B) {
	var body strings.Builder
	body.WriteString(`{"items":[{"productId":"X"}`)
	for i := 0; body.Len() < maxBody-50; i++ {
		fmt.Fprintf(&body, `,{"productId":"%x"}`, i)
	}
	body.WriteString(`]}`)
	ts := newShop()
	for b.Loop() {
		if resp := ts.as(b, "rahim", "POST", "/orders", body.String()); resp.StatusCode != 422 {
			b.Fatal(resp.StatusCode)
		}
	}
}
