// Command check tests a running shop API from the outside, requirement by
// requirement. It doesn't know how the API is built, so it works with YOUR
// solution too:
//
//	go run ./check -url http://localhost:8080
package main

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"
)

var (
	base   string
	client = &http.Client{Timeout: 10 * time.Second}
	failed int
)

type object = map[string]any

type answer struct {
	status int
	body   object
}

func (a answer) text(key string) string { s, _ := a.body[key].(string); return s }
func (a answer) num(key string) int     { f, _ := a.body[key].(float64); return int(f) }

// call sends one request. headers are pairs: name, value, name, value ...
func call(method, path, token string, body any, headers ...string) answer {
	var r io.Reader
	switch b := body.(type) {
	case nil:
	case string:
		r = strings.NewReader(b)
	default:
		data, err := json.Marshal(b)
		if err != nil {
			fatal(err)
		}
		r = bytes.NewReader(data)
	}
	req, err := http.NewRequest(method, base+path, r)
	if err != nil {
		fatal(err)
	}
	if r != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	resp, err := client.Do(req)
	if err != nil {
		return answer{} // status 0: no answer
	}
	defer resp.Body.Close()
	a := answer{status: resp.StatusCode}
	json.NewDecoder(resp.Body).Decode(&a.body) // stays nil if it isn't a JSON object
	return a
}

func fatal(v any) {
	fmt.Fprintln(os.Stderr, "cannot run the checks:", v)
	os.Exit(2)
}

func check(name string, ok bool, got ...any) {
	if ok {
		fmt.Println("PASS ", name)
		return
	}
	failed++
	fmt.Println("FAIL ", name, "- got:", got)
}

func login(email, password string) string {
	return call("POST", "/login", "", object{"email": email, "password": password}).text("token")
}

func newCustomer() string {
	email, password := strings.ToLower(rand.Text())+"@example.com", "a long password"
	if a := call("POST", "/register", "", object{"email": email, "password": password}); a.status != 201 {
		fatal(fmt.Sprintf("POST /register answered %d %v", a.status, a.body))
	}
	return login(email, password)
}

func newProduct(admin string, price, stock int) string {
	id := "T-" + rand.Text()[:10]
	a := call("POST", "/products", admin, object{"id": id, "name": "Test", "category": "computers", "price": price, "stock": stock})
	if a.status != 201 {
		fatal(fmt.Sprintf("POST /products as administrator answered %d %v", a.status, a.body))
	}
	return id
}

func stock(id string) int { return call("GET", "/products/"+id, "", nil).num("stock") }

// order builds an order request from pairs: product, quantity, ...
func order(pairs ...any) object {
	items := []object{}
	for i := 0; i+1 < len(pairs); i += 2 {
		items = append(items, object{"productId": pairs[i], "quantity": pairs[i+1]})
	}
	return object{"items": items}
}

// parallel runs fn n times at once and counts the status codes.
func parallel(n int, fn func(i int) answer) (map[int]int, []answer) {
	answers := make([]answer, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() { answers[i] = fn(i) })
	}
	wg.Wait()
	counts := map[int]int{}
	for _, a := range answers {
		counts[a.status]++
	}
	return counts, answers
}

func main() {
	flag.StringVar(&base, "url", "http://localhost:8080", "address of the API")
	email := flag.String("admin-email", "admin@example.com", "administrator's email")
	password := flag.String("admin-password", "admin long password", "administrator's password")
	flag.Parse()

	if a := call("GET", "/health", "", nil); a.status != 200 {
		fatal("GET /health didn't answer 200. Is the server running at " + base + "?")
	}
	admin := login(*email, *password)
	if admin == "" {
		fatal("the administrator can't log in")
	}
	rahim, karim := newCustomer(), newCustomer()

	// Products and permissions
	a := call("POST", "/products", "", object{})
	check("anonymous can't create products (401)", a.status == 401, a.status)
	a = call("POST", "/products", rahim, object{})
	check("customers can't create products (403)", a.status == 403, a.status)
	a = call("POST", "/orders", "", order("X", 1))
	check("anonymous can't order (401)", a.status == 401, a.status)

	// Placing orders
	laptop, mouse := newProduct(admin, 70000, 5), newProduct(admin, 500, 10)
	a = call("POST", "/orders", rahim, order(laptop, 2, mouse, 3))
	first := a.text("id")
	check("an order is created (201, status new)", a.status == 201 && a.text("status") == "new", a.status, a.body)
	check("the server calculates the total", a.num("total") == 141500, a.num("total"))
	check("the stock goes down", stock(laptop) == 3 && stock(mouse) == 7, stock(laptop), stock(mouse))

	a = call("POST", "/orders", rahim, `{"items":[{"productId":"`+laptop+`","quantity":1,"price":1}]}`)
	check("a customer can't choose the price (422)", a.status == 422, a.status)
	a = call("POST", "/orders", rahim, order(mouse, 1, laptop, 99))
	check("not enough stock (409)", a.status == 409, a.status, a.body)
	check("a refused order changes nothing", stock(laptop) == 3 && stock(mouse) == 7, stock(laptop), stock(mouse))
	a = call("POST", "/orders", rahim, order(mouse, 1, "NOPE", 1))
	fields, _ := a.body["fields"].(object)
	check("an unknown product is named (422, items[1].productId)", a.status == 422 && fields["items[1].productId"] != nil, a.status, a.body)
	bad := 0
	for _, o := range []object{order(), order(mouse, 0), order(mouse, -5), order(mouse, 1, mouse, 1)} {
		if call("POST", "/orders", rahim, o).status == 422 {
			bad++
		}
	}
	check("empty, zero, negative and duplicate items (422)", bad == 4, bad)

	// Whose order is it?
	a = call("GET", "/orders/"+first, rahim, nil)
	check("I can read my own order", a.status == 200 && a.num("total") == 141500, a.status)
	a = call("GET", "/orders/"+first, karim, nil)
	check("I can't read somebody else's (404)", a.status == 404, a.status)
	a = call("POST", "/orders/"+first+"/cancel", karim, nil)
	check("I can't cancel somebody else's (404)", a.status == 404, a.status)
	a = call("GET", "/orders", karim, nil)
	check("my list has only my orders", a.status == 200 && a.num("total") == 0, a.status, a.body)
	a = call("GET", "/orders/"+first, admin, nil)
	check("administrators can read every order", a.status == 200, a.status)
	a = call("GET", "/orders?limit=9999", rahim, nil)
	check("the page size is limited (422)", a.status == 422, a.status)

	// Prices change, orders don't
	call("PATCH", "/products/"+laptop, admin, object{"price": 99999})
	a = call("GET", "/orders/"+first, rahim, nil)
	check("a new price doesn't change old orders", a.num("total") == 141500, a.num("total"))

	// Cancel and ship
	counts, _ := parallel(10, func(int) answer { return call("POST", "/orders/"+first+"/cancel", rahim, nil) })
	check("10 parallel cancels: exactly one works", counts[200] == 1 && counts[409] == 9, counts)
	check("the stock came back once", stock(laptop) == 5 && stock(mouse) == 10, stock(laptop), stock(mouse))
	second := call("POST", "/orders", rahim, order(mouse, 1)).text("id")
	a = call("POST", "/orders/"+second+"/ship", rahim, nil)
	check("customers can't ship (403)", a.status == 403, a.status)
	a = call("POST", "/orders/"+second+"/ship", admin, nil)
	check("administrators can ship", a.status == 200 && a.text("status") == "shipped", a.status, a.body)
	a = call("POST", "/orders/"+second+"/cancel", rahim, nil)
	check("a shipped order can't be cancelled (409)", a.status == 409, a.status)

	// The hard ones
	last := newProduct(admin, 1000, 10)
	counts, _ = parallel(50, func(int) answer { return call("POST", "/orders", rahim, order(last, 1)) })
	check("50 parallel orders for 10 items: exactly 10 work", counts[201] == 10 && counts[409] == 40, counts)
	check("the stock is exactly 0", stock(last) == 0, stock(last))

	key := rand.Text()
	counts, answers := parallel(10, func(int) answer {
		return call("POST", "/orders", rahim, order(mouse, 2), "Idempotency-Key", key)
	})
	same := true
	for _, a := range answers {
		same = same && a.text("id") != "" && a.text("id") == answers[0].text("id")
	}
	check("10 requests with one Idempotency-Key: one order", counts[201] == 1 && counts[200] == 9 && same, counts)
	check("and the stock went down once", stock(mouse) == 7, stock(mouse))
	a = call("POST", "/orders", rahim, order(mouse, 1), "Idempotency-Key", key)
	check("the same key for a different order (422)", a.status == 422, a.status)
	a = call("POST", "/orders", karim, order(mouse, 1), "Idempotency-Key", key)
	check("another customer may use the same key", a.status == 201, a.status)

	// Error format
	a = call("GET", "/nope", "", nil)
	check("unknown URLs answer in JSON (404)", a.status == 404 && a.text("code") != "", a.status, a.body)
	a = call("POST", "/orders", rahim, `{"items":"`+strings.Repeat("x", 200_000)+`"}`)
	check("huge bodies are refused (413)", a.status == 413, a.status)

	if failed > 0 {
		fmt.Printf("\n%d checks failed\n", failed)
		os.Exit(1)
	}
	fmt.Println("\nall checks passed")
}
