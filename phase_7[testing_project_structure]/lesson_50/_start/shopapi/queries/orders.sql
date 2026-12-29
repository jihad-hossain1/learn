-- Zero rows: this user has already used this key.
-- name: ClaimOrder :execrows
INSERT INTO orders (id, user_id, idem_key, created_at) VALUES ($1, $2, $3, $4)
ON CONFLICT (user_id, idem_key) DO NOTHING;

-- name: SetTotal :exec
UPDATE orders SET total = $2 WHERE id = $1;

-- name: AddItem :exec
INSERT INTO order_items (order_id, line, product_id, name, price, quantity)
VALUES ($1, $2, $3, $4, $5, $6);

-- name: GetOrder :one
SELECT * FROM orders WHERE id = $1;

-- name: OrderByKey :one
SELECT * FROM orders WHERE user_id = $1 AND idem_key = @idem_key::text;

-- No user_id (NULL) means: all users.
-- name: ListOrders :many
SELECT * FROM orders
WHERE sqlc.narg(user_id)::text IS NULL OR user_id = sqlc.narg(user_id)
ORDER BY seq DESC
LIMIT @max_rows::integer OFFSET @skip::integer;

-- name: CountOrders :one
SELECT count(*) FROM orders
WHERE sqlc.narg(user_id)::text IS NULL OR user_id = sqlc.narg(user_id);

-- name: ItemsOfOrders :many
SELECT * FROM order_items WHERE order_id = ANY(@order_ids::text[]) ORDER BY order_id, line;

-- Only a new order can be moved to another status.
-- name: MoveOrder :execrows
UPDATE orders SET status = @status WHERE id = @id AND status = 'new';
