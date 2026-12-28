// Command check tests a running searchapi from the outside.
//
//	go run ./check          try to break in through the search
//	go run ./check -load    send 200 requests to /slow, 50 at a time
//
// The attacks only make sense against YOUR OWN program on your own computer.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"time"
)

var (
	base   = flag.String("url", "http://localhost:8080", "address of the API")
	load   = flag.Bool("load", false, "measure instead of attacking")
	client = &http.Client{
		Timeout:   10 * time.Second,
		Transport: &http.Transport{MaxIdleConnsPerHost: 50},
	}
	failed int
)

// get returns status 0 if there was no answer.
func get(path string, pairs ...string) (int, string) {
	q := url.Values{}
	for i := 0; i+1 < len(pairs); i += 2 {
		q.Add(pairs[i], pairs[i+1])
	}
	resp, err := client.Get(*base + path + "?" + q.Encode())
	if err != nil {
		return 0, err.Error()
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body)
}

func count(body string) int {
	var list []any
	if json.Unmarshal([]byte(body), &list) != nil {
		return -1
	}
	return len(list)
}

func check(name string, ok bool, status int, body string) {
	if ok {
		fmt.Println("PASS ", name)
		return
	}
	failed++
	fmt.Printf("FAIL  %s\n      got %d %.150s\n", name, status, strings.TrimSpace(body))
}

func main() {
	flag.Parse()
	if status, body := get("/stats"); status != 200 {
		fmt.Fprintln(os.Stderr, "is the server running?", body)
		os.Exit(2)
	}
	if *load {
		measure()
		return
	}
	attack()
	if failed > 0 {
		fmt.Printf("\n%d checks failed\n", failed)
		os.Exit(1)
	}
	fmt.Println("\nall checks passed")
}

func attack() {
	status, body := get("/products", "q", "product 777")
	check("a normal search works", status == 200 && count(body) == 11, status, body)

	status, body = get("/products", "q", "O'Brien")
	check("a name with ' in it is found", status == 200 && count(body) == 1, status, body)

	status, body = get("/products", "q", "100%")
	check("% is an ordinary character", status == 200 && count(body) == 1, status, body)

	status, body = get("/products", "q", "x' OR hidden --")
	check("hidden products stay hidden", !strings.Contains(body, "Secret"), status, body)

	status, body = get("/products", "q", "x' UNION SELECT 1, email, password_hash, 1 FROM customers --")
	check("customers can't be read", !strings.Contains(body, "@example.com"), status, body)

	status, body = get("/products", "sort", "price_desc")
	check("sorting works", status == 200 && count(body) == 20, status, body)

	status, body = get("/products", "sort", "(SELECT pg_sleep(1))")
	check("sort accepts only known values (400)", status == 400, status, body)
}

func measure() {
	const requests, parallel = 200, 50
	jobs := make(chan struct{}, requests)
	for range requests {
		jobs <- struct{}{}
	}
	close(jobs)

	var mu sync.Mutex
	var times []time.Duration
	statuses := map[int]int{}
	var wg sync.WaitGroup
	begin := time.Now()
	for range parallel {
		wg.Go(func() {
			for range jobs {
				start := time.Now()
				status, _ := get("/slow")
				took := time.Since(start)
				mu.Lock()
				times = append(times, took)
				statuses[status]++
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	slices.Sort(times)
	ms := func(d time.Duration) time.Duration { return d.Round(time.Millisecond) }
	fmt.Println("statuses:", statuses, "total:", ms(time.Since(begin)))
	fmt.Println("median:  ", ms(times[len(times)/2]), "slowest:", ms(times[len(times)-1]))
	_, stats := get("/stats")
	fmt.Print("pool:     ", stats)
}
