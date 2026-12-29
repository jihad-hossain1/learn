package main

import (
	"errors"
	"maps"
	"slices"
	"strings"
	"sync"
)

var (
	ErrNotFound = errors.New("no such product")
	ErrExists   = errors.New("product already exists")
)

type MemoryStore struct {
	mu       sync.RWMutex
	products map[string]Product
	orders   map[string]Order
	orderIDs []string               // in the order they were placed
	keys     map[string]placedOrder // idempotency keys
}

func NewMemoryStore() *MemoryStore {
	return &MemoryStore{
		products: map[string]Product{},
		orders:   map[string]Order{},
		keys:     map[string]placedOrder{},
	}
}

func (s *MemoryStore) List(category string) ([]Product, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	found := []Product{}
	for p := range maps.Values(s.products) {
		if category == "" || p.Category == category {
			found = append(found, p)
		}
	}
	slices.SortFunc(found, func(a, b Product) int { return strings.Compare(a.ID, b.ID) })
	return found, nil
}

func (s *MemoryStore) Get(id string) (Product, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	p, ok := s.products[id]
	if !ok {
		return Product{}, ErrNotFound
	}
	return p, nil
}

func (s *MemoryStore) Create(p Product) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.products[p.ID]; ok {
		return ErrExists
	}
	s.products[p.ID] = p
	return nil
}

// Update reads, changes and saves under ONE lock, so two updates at the same
// time can't overwrite each other. If change returns an error, nothing is saved.
func (s *MemoryStore) Update(id string, change func(*Product) error) (Product, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.products[id]
	if !ok {
		return Product{}, ErrNotFound
	}
	if err := change(&p); err != nil { // p is a copy
		return Product{}, err
	}
	s.products[id] = p
	return p, nil
}

func (s *MemoryStore) Delete(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.products[id]; !ok {
		return ErrNotFound
	}
	delete(s.products, id)
	return nil
}
