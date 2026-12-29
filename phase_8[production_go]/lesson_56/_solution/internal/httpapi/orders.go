package httpapi

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"example.com/shop/internal/auth"
	"example.com/shop/internal/logging"
	"example.com/shop/internal/shop"
)

// Page is one page of a longer list.
type Page[T any] struct {
	Items []T `json:"items"`
	Page  int `json:"page"`
	Limit int `json:"limit"`
	Total int `json:"total"`
}

func (s *Server) handlePlaceOrder(w http.ResponseWriter, r *http.Request) error {
	u, _ := currentUser(r.Context())
	req, err := readJSON[OrderRequest](w, r)
	if err != nil {
		return err
	}
	if err := shop.CheckLines(req.Items); err != nil {
		return err
	}
	key := r.Header.Get("Idempotency-Key")
	if len(key) > 100 {
		return newError(http.StatusBadRequest, "invalid_key", "Idempotency-Key must be at most 100 characters")
	}

	o, created, err := s.orders.PlaceOrder(r.Context(), u.ID, key, req.Items, s.now().UTC())
	if err != nil {
		return err
	}
	logging.Add(r.Context(), slog.String("order", o.ID), slog.Bool("created", created))
	if !created { // a repeated request: same answer, but nothing new happened
		return writeJSON(w, http.StatusOK, o)
	}
	s.bg.Go(r.Context(), "order confirmation", 10*time.Second, func(ctx context.Context) error {
		return pause(ctx, time.Second) // pretend to send an email
	})
	w.Header().Set("Location", "/orders/"+url.PathEscape(o.ID))
	return writeJSON(w, http.StatusCreated, o)
}

// ownOrder loads the order from the URL, and hides other people's orders.
func (s *Server) ownOrder(r *http.Request) (shop.Order, error) {
	o, err := s.orders.Order(r.Context(), r.PathValue("id"))
	if err != nil {
		return shop.Order{}, err
	}
	u, ok := currentUser(r.Context())
	if !ok || (o.UserID != u.ID && u.Role != auth.RoleAdmin) {
		return shop.Order{}, shop.ErrOrderNotFound // not 403: don't confirm that it exists
	}
	return o, nil
}

func (s *Server) handleGetOrder(w http.ResponseWriter, r *http.Request) error {
	o, err := s.ownOrder(r)
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, o)
}

// GET /orders?page=1&limit=20: customers see their own, administrators all.
func (s *Server) handleListOrders(w http.ResponseWriter, r *http.Request) error {
	bad := shop.Problems{}
	page := intParam(r, bad, "page", 1, 1, 1_000_000)
	limit := intParam(r, bad, "limit", 20, 1, 100)
	if err := bad.Err(); err != nil {
		return err
	}
	u, _ := currentUser(r.Context())
	owner := u.ID
	if u.Role == auth.RoleAdmin {
		owner = ""
	}
	orders, total, err := s.orders.Orders(r.Context(), owner, (page-1)*limit, limit)
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, Page[shop.Order]{orders, page, limit, total})
}

func (s *Server) handleCancelOrder(w http.ResponseWriter, r *http.Request) error {
	o, err := s.ownOrder(r) // may this user see it at all?
	if err != nil {
		return err
	}
	// The status is checked again inside, under the lock.
	if o, err = s.orders.CancelOrder(r.Context(), o.ID); err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, o)
}

func (s *Server) handleShipOrder(w http.ResponseWriter, r *http.Request) error {
	o, err := s.orders.ShipOrder(r.Context(), r.PathValue("id"))
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, o)
}

// intParam reads a whole number from the query string, or uses def.
func intParam(r *http.Request, bad shop.Problems, name string, def, low, high int) int {
	text := r.URL.Query().Get(name)
	if text == "" {
		return def
	}
	n, err := strconv.Atoi(text)
	bad.Check(err == nil && n >= low && n <= high, name, fmt.Sprintf("must be a number from %d to %d", low, high))
	return n
}

// lineFields turns line numbers into field names such as items[2].quantity.
func lineFields(lines map[int]string, field string) map[string]string {
	fields := map[string]string{}
	for i, message := range lines {
		fields[fmt.Sprintf("items[%d].%s", i, field)] = message
	}
	return fields
}
