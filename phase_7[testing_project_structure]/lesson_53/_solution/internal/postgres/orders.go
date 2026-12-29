package postgres

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"time"

	"example.com/shop/internal/postgres/db"
	"example.com/shop/internal/shop"
)

// PlaceOrder keeps the promise of Phase 5: everything happens, or nothing.
// The mutex has become a transaction.
func (s *Store) PlaceOrder(ctx context.Context, userID, key string, lines []shop.OrderLine, now time.Time) (o shop.Order, created bool, err error) {
	err = s.inTx(ctx, func(q *db.Queries) error {
		// Claim the key. A second request with the same key waits here until
		// the first one is finished.
		id := rand.Text()
		n, err := q.ClaimOrder(ctx, db.ClaimOrderParams{ID: id, UserID: userID, IdemKey: orNil(key), CreatedAt: now})
		if err != nil {
			return err
		}
		if n == 0 {
			o, err = repeatedOrder(ctx, q, userID, key, lines)
			return err
		}

		products, err := lockForOrder(ctx, q, lines)
		if err != nil {
			return err
		}

		// Now nothing can go wrong any more.
		total := int64(0)
		for i, line := range lines {
			p := products[line.ProductID]
			if err := q.ChangeStock(ctx, db.ChangeStockParams{ID: p.ID, Change: -line.Quantity}); err != nil {
				return err
			}
			if err := q.AddItem(ctx, db.AddItemParams{
				OrderID: id, Line: i, ProductID: p.ID, Name: p.Name, Price: p.Price, Quantity: line.Quantity,
			}); err != nil {
				return err
			}
			total += int64(p.Price) * int64(line.Quantity)
		}
		if err := q.SetTotal(ctx, db.SetTotalParams{ID: id, Total: total}); err != nil {
			return err
		}
		created = true
		o, err = loadOrder(ctx, q, id)
		return err
	})
	if err != nil {
		return shop.Order{}, false, err
	}
	return o, created, nil
}

// lockForOrder locks the products and checks every line.
func lockForOrder(ctx context.Context, q *db.Queries, lines []shop.OrderLine) (map[string]db.Product, error) {
	ids := make([]string, len(lines))
	for i, line := range lines {
		ids[i] = line.ProductID
	}
	rows, err := q.LockProducts(ctx, ids)
	if err != nil {
		return nil, err
	}
	products := map[string]db.Product{}
	for _, p := range rows {
		products[p.ID] = p
	}
	unknown, short := map[int]string{}, map[int]string{}
	for i, line := range lines {
		p, ok := products[line.ProductID]
		switch {
		case !ok:
			unknown[i] = "no such product"
		case p.Stock < line.Quantity:
			short[i] = fmt.Sprintf("only %d in stock", p.Stock)
		}
	}
	if len(unknown) > 0 {
		return nil, &shop.UnknownProductError{Lines: unknown}
	}
	if len(short) > 0 {
		return nil, &shop.StockError{Lines: short}
	}
	return products, nil
}

// repeatedOrder finds the order that was placed with this key before.
func repeatedOrder(ctx context.Context, q *db.Queries, userID, key string, lines []shop.OrderLine) (shop.Order, error) {
	row, err := q.OrderByKey(ctx, db.OrderByKeyParams{UserID: userID, IdemKey: key})
	if err != nil {
		return shop.Order{}, err
	}
	o, err := loadOrder(ctx, q, row.ID)
	if err != nil {
		return shop.Order{}, err
	}
	same := slices.EqualFunc(o.Items, lines, func(item shop.OrderItem, line shop.OrderLine) bool {
		return item.ProductID == line.ProductID && item.Quantity == line.Quantity
	})
	if !same {
		return shop.Order{}, shop.ErrKeyReused
	}
	return o, nil
}

func loadOrder(ctx context.Context, q *db.Queries, id string) (shop.Order, error) {
	row, err := q.GetOrder(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return shop.Order{}, shop.ErrOrderNotFound
	}
	if err != nil {
		return shop.Order{}, err
	}
	orders, err := withItems(ctx, q, []db.Order{row})
	if err != nil {
		return shop.Order{}, err
	}
	return orders[0], nil
}

// withItems adds the items to all orders with ONE more query.
func withItems(ctx context.Context, q *db.Queries, rows []db.Order) ([]shop.Order, error) {
	ids := make([]string, len(rows))
	for i, row := range rows {
		ids[i] = row.ID
	}
	items, err := q.ItemsOfOrders(ctx, ids)
	if err != nil {
		return nil, err
	}
	byOrder := map[string][]shop.OrderItem{}
	for _, it := range items {
		byOrder[it.OrderID] = append(byOrder[it.OrderID], shop.OrderItem{
			ProductID: it.ProductID, Name: it.Name, Price: it.Price, Quantity: it.Quantity,
		})
	}
	orders := make([]shop.Order, len(rows))
	for i, row := range rows {
		orders[i] = shop.Order{
			ID: row.ID, UserID: row.UserID, Status: shop.OrderStatus(row.Status),
			Items: byOrder[row.ID], Total: int(row.Total), CreatedAt: row.CreatedAt.UTC(),
		}
	}
	return orders, nil
}

func (s *Store) Order(ctx context.Context, id string) (shop.Order, error) {
	o, err := loadOrder(ctx, s.q, id)
	return o, clean(err)
}

// Orders returns one page, newest first. An empty userID means all users.
func (s *Store) Orders(ctx context.Context, userID string, offset, limit int) ([]shop.Order, int, error) {
	rows, err := s.q.ListOrders(ctx, db.ListOrdersParams{UserID: orNil(userID), Skip: offset, MaxRows: limit})
	if err != nil {
		return nil, 0, err
	}
	total, err := s.q.CountOrders(ctx, orNil(userID))
	if err != nil {
		return nil, 0, err
	}
	page, err := withItems(ctx, s.q, rows)
	return page, int(total), err
}

// CancelOrder puts the items back into stock, but only once.
func (s *Store) CancelOrder(ctx context.Context, id string) (o shop.Order, err error) {
	err = s.inTx(ctx, func(q *db.Queries) error {
		if o, err = moveOrder(ctx, q, id, shop.StatusCancelled); err != nil {
			return err
		}
		ids := make([]string, len(o.Items))
		for i, item := range o.Items {
			ids[i] = item.ProductID
		}
		if _, err := q.LockProducts(ctx, ids); err != nil { // the same order of locks as in PlaceOrder
			return err
		}
		for _, item := range o.Items { // a deleted product changes 0 rows, and that's fine
			if err := q.ChangeStock(ctx, db.ChangeStockParams{ID: item.ProductID, Change: item.Quantity}); err != nil {
				return err
			}
		}
		return nil
	})
	return o, err
}

func (s *Store) ShipOrder(ctx context.Context, id string) (o shop.Order, err error) {
	err = s.inTx(ctx, func(q *db.Queries) error {
		o, err = moveOrder(ctx, q, id, shop.StatusShipped)
		return err
	})
	return o, err
}

// moveOrder changes the status of a NEW order.
func moveOrder(ctx context.Context, q *db.Queries, id string, to shop.OrderStatus) (shop.Order, error) {
	n, err := q.MoveOrder(ctx, db.MoveOrderParams{ID: id, Status: string(to)})
	if err != nil {
		return shop.Order{}, err
	}
	o, err := loadOrder(ctx, q, id)
	if err != nil {
		return shop.Order{}, err
	}
	if n == 0 {
		return shop.Order{}, fmt.Errorf("%w: %s", shop.ErrOrderStatus, o.Status)
	}
	return o, nil
}
