package main

import "fmt"

// Lesson 34 — HTTP Fundamentals & http.Client
// Type the examples from README.md here, one function per section,
// and call them from main() like in the earlier lessons.
// api.go is ready to use: it starts a small product API to practise on.

func main() {
	api := startAPI()
	defer api.Close()

	fmt.Println("Lesson 34: http.Client, practice API at", api.URL)
}
