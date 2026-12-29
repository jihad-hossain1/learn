package main

import (
	"crypto/rand"
	"fmt"
	"slices"
	"time"
)

// placedOrder remembers which request created an order.
type placedOrder struct {
	orderID string
	lines   []OrderLine
}

// PlaceOrder checks the stock, takes it and saves the order under ONE lock:
// either everything happens, or nothing does. key may be empty. If the same
// user sends the same key again, the first order is returned and created is
// false.
func (s *MemoryStore) PlaceOrder(userID, key string, lines []OrderLine, now time.Time) (o Order, created bool, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	fullKey := userID + "/" + key // two users may choose the same key
	if key != "" {
		if placed, ok := s.keys[fullKey]; ok {
			if !slices.Equal(placed.lines, lines) {
				return Order{}, false, ErrKeyReused
			}
			return s.orders[placed.orderID], false, nil
		}
	}

	// First check every line, without changing anything.
	unknown, short := map[int]string{}, map[int]string{}
	o = Order{ID: rand.Text(), UserID: userID, Status: StatusNew, CreatedAt: now}
	for i, line := range lines {
		p, ok := s.products[line.ProductID]
		switch {
		case !ok:
			unknown[i] = "no such product"
		case p.Stock < line.Quantity:
			short[i] = fmt.Sprintf("only %d in stock", p.Stock)
		}
		o.Items = append(o.Items, OrderItem{p.ID, p.Name, p.Price, line.Quantity})
		o.Total += p.Price * line.Quantity
	}
	if len(unknown) > 0 {
		return Order{}, false, &UnknownProductError{unknown}
	}
	if len(short) > 0 {
		return Order{}, false, &StockError{short}
	}

	// Now nothing can go wrong any more.
	for _, line := range lines {
		p := s.products[line.ProductID]
		p.Stock -= line.Quantity
		s.products[p.ID] = p
	}
	s.orders[o.ID] = o
	s.orderIDs = append(s.orderIDs, o.ID)
	if key != "" {
		s.keys[fullKey] = placedOrder{o.ID, slices.Clone(lines)}
	}
	return o, true, nil
}

func (s *MemoryStore) Order(id string) (Order, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	o, ok := s.orders[id]
	if !ok {
		return Order{}, ErrOrderNotFound
	}
	return o, nil
}

// Orders returns one page, newest first, and the total number of orders.
// An empty userID means the orders of all users.
func (s *MemoryStore) Orders(userID string, offset, limit int) ([]Order, int, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	page := []Order{}
	total := 0
	for _, id := range slices.Backward(s.orderIDs) {
		o := s.orders[id]
		if userID != "" && o.UserID != userID {
			continue
		}
		if total >= offset && len(page) < limit {
			page = append(page, o)
		}
		total++
	}
	return page, total, nil
}

// CancelOrder puts the items back into stock. Only a new order can be cancelled.
func (s *MemoryStore) CancelOrder(id string) (Order, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	o, err := s.moveOrder(id, StatusCancelled)
	if err != nil {
		return Order{}, err
	}
	for _, item := range o.Items {
		if p, ok := s.products[item.ProductID]; ok { // it may have been deleted
			p.Stock += item.Quantity
			s.products[p.ID] = p
		}
	}
	return o, nil
}

func (s *MemoryStore) ShipOrder(id string) (Order, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.moveOrder(id, StatusShipped)
}

// moveOrder changes the status of a NEW order. The caller must hold the lock.
func (s *MemoryStore) moveOrder(id string, to OrderStatus) (Order, error) {
	o, ok := s.orders[id]
	if !ok {
		return Order{}, ErrOrderNotFound
	}
	if o.Status != StatusNew {
		return Order{}, fmt.Errorf("%w: %s", ErrOrderStatus, o.Status)
	}
	o.Status = to
	s.orders[id] = o
	return o, nil
}
