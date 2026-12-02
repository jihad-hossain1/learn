package main

import (
	"fmt"
	"strings"
)

func formatString() {
	price := 100.45

	msg := fmt.Sprintf("Product price: %.2f BDT", price)

	fmt.Println(msg)
}

func useOfString() {
	name := "  Go programming language   "

	fmt.Println(strings.TrimSpace(name))
	fmt.Println(strings.ToUpper(name))
	fmt.Println(strings.ToLower(name))
	fmt.Println(strings.Contains(name, "go"))
	fmt.Println(strings.HasPrefix(name, " Go"))
	fmt.Println(strings.ReplaceAll(name, "Go", "Golang"))
}

func main() {
	// formatString()
}
