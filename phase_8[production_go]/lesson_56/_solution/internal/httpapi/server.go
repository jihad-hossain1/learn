// Package httpapi is the shop's REST API.
package httpapi

import (
	"context"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"example.com/shop/internal/auth"
	"example.com/shop/internal/shop"
)

// AuthService is what the handlers need from Auth.
type AuthService interface {
	Register(ctx context.Context, email, password, role string) (auth.User, error)
	Login(ctx context.Context, email, password string) (token string, expires time.Time, err error)
	UserByToken(ctx context.Context, token string) (auth.User, error)
	Logout(ctx context.Context, token string) error
}

// Deps is everything a Server needs from outside. All fields are required.
type Deps struct {
	Products Store
	Orders   OrderStore
	Auth     AuthService
	Ping     func(context.Context) error // is the database there?
	Now      func() time.Time
	Logger   *slog.Logger
}

type Server struct {
	store  Store
	orders OrderStore
	auth   AuthService
	now    func() time.Time
	bg     *Background
	ready  atomic.Bool
	ping   func(context.Context) error
	logger *slog.Logger
}

func New(d Deps) *Server {
	return &Server{
		store: d.Products, orders: d.Orders, auth: d.Auth, ping: d.Ping, now: d.Now,
		logger: d.Logger, bg: &Background{logger: d.Logger},
	}
}

// Run serves requests until ctx ends, then shuts down cleanly.
func (s *Server) Run(ctx context.Context, cfg Config) error {
	return serve(ctx, cfg, newHTTPServer(cfg, s.handler(cfg), s.logger), &s.ready, s.bg, s.logger)
}

// handler is everything that a request goes through.
func (s *Server) handler(cfg Config) http.Handler {
	return chain(s.Routes(),
		withRequestID,
		withTimeout(cfg.RequestTimeout), // outside the logger, or r.Pattern is lost (Lesson 37)
		logRequests(s.logger),
		recoverPanics(s.logger),
		cors(cfg.Origin),
	)
}

func (s *Server) Routes() http.Handler {
	mux := http.NewServeMux()

	// Every route says who may use it.
	mux.Handle("POST /register", public(s.handleRegister))
	mux.Handle("POST /login", public(s.handleLogin))
	mux.Handle("POST /logout", s.loggedIn(s.handleLogout))
	mux.Handle("GET /me", s.loggedIn(s.handleMe))

	mux.Handle("GET /products", public(s.handleList))
	mux.Handle("GET /products/{id}", public(s.handleGet))
	mux.Handle("POST /products", s.admin(s.handleCreate))
	mux.Handle("PUT /products/{id}", s.admin(s.handleReplace))
	mux.Handle("PATCH /products/{id}", s.admin(s.handlePatch))
	mux.Handle("DELETE /products/{id}", s.admin(s.handleDelete))
	mux.Handle("GET /health", public(s.handleHealth))
	mux.Handle("GET /ready", public(s.handleReady))

	mux.Handle("POST /orders", s.loggedIn(s.handlePlaceOrder))
	mux.Handle("GET /orders", s.loggedIn(s.handleListOrders))
	mux.Handle("GET /orders/{id}", s.loggedIn(s.handleGetOrder))
	mux.Handle("POST /orders/{id}/cancel", s.loggedIn(s.handleCancelOrder))
	mux.Handle("POST /orders/{id}/ship", s.admin(s.handleShipOrder))
	return jsonErrors(mux)
}

// public marks a route that needs no login.
func public(h handler) handler { return h }

// GET /products?category=&search=&max_price=&sort=&page=&limit=
func (s *Server) handleList(w http.ResponseWriter, r *http.Request) error {
	query, bad := r.URL.Query(), shop.Problems{}
	page := intParam(r, bad, "page", 1, 1, 1_000_000)
	limit := intParam(r, bad, "limit", 20, 1, 100)
	f := shop.ProductFilter{
		Category: query.Get("category"),
		Search:   query.Get("search"),
		MaxPrice: intParam(r, bad, "max_price", 0, 1, 1_000_000_000),
		Sort:     query.Get("sort"),
		Offset:   (page - 1) * limit,
		Limit:    limit,
	}
	bad.Check(slices.Contains([]string{"", "price", "price_desc"}, f.Sort), "sort", "must be price or price_desc")
	if err := bad.Err(); err != nil {
		return err
	}
	products, total, err := s.store.List(r.Context(), f)
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, Page[shop.Product]{products, page, limit, total})
}

func (s *Server) handleGet(w http.ResponseWriter, r *http.Request) error {
	p, err := s.store.Get(r.Context(), r.PathValue("id"))
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, p)
}

func (s *Server) handleCreate(w http.ResponseWriter, r *http.Request) error {
	req, err := readJSON[ProductRequest](w, r)
	if err != nil {
		return err
	}
	p := shop.Product{
		ID:        req.ID,
		Name:      strings.TrimSpace(req.Name),
		Category:  req.Category,
		Price:     req.Price,
		CreatedAt: s.now().UTC().Truncate(time.Microsecond), // PostgreSQL keeps no more
	}
	if req.Stock != nil { // optional here: a new product may start at 0
		p.Stock = *req.Stock
	}
	if err := p.Validate(); err != nil {
		return err
	}
	if err := s.store.Create(r.Context(), p); err != nil {
		return err
	}
	w.Header().Set("Location", "/products/"+url.PathEscape(p.ID))
	return writeJSON(w, http.StatusCreated, p)
}

// PUT replaces the whole product, so every field must be there.
func (s *Server) handleReplace(w http.ResponseWriter, r *http.Request) error {
	id := r.PathValue("id")
	req, err := readJSON[ProductRequest](w, r)
	if err != nil {
		return err
	}
	bad := shop.Problems{}
	bad.Check(req.ID == "" || req.ID == id, "id", "must be the same as in the URL")
	bad.Check(req.Stock != nil, "stock", "is required")
	if err := bad.Err(); err != nil {
		return err
	}
	p, err := s.store.Update(r.Context(), id, func(p *shop.Product) error {
		p.Name = strings.TrimSpace(req.Name)
		p.Category = req.Category
		p.Price = req.Price
		p.Stock = *req.Stock
		return p.Validate()
	})
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, p)
}

func (s *Server) handlePatch(w http.ResponseWriter, r *http.Request) error {
	req, err := readJSON[PatchRequest](w, r)
	if err != nil {
		return err
	}
	p, err := s.store.Update(r.Context(), r.PathValue("id"), func(p *shop.Product) error {
		if req.Name != nil {
			p.Name = strings.TrimSpace(*req.Name)
		}
		if req.Category != nil {
			p.Category = *req.Category
		}
		if req.Price != nil {
			p.Price = *req.Price
		}
		if req.Stock != nil {
			p.Stock = *req.Stock
		}
		return p.Validate() // the RESULT must be valid
	})
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, p)
}

func (s *Server) handleDelete(w http.ResponseWriter, r *http.Request) error {
	if err := s.store.Delete(r.Context(), r.PathValue("id")); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}
