-- name: GetProduct :one
SELECT * FROM products WHERE id = $1;

-- name: LockProduct :one
SELECT * FROM products WHERE id = $1 FOR UPDATE;

-- Always in the same order, so that two orders can't block each other.
-- name: LockProducts :many
SELECT * FROM products WHERE id = ANY(@ids::text[]) ORDER BY id FOR UPDATE;

-- name: ListProducts :many
SELECT * FROM products
WHERE (sqlc.narg(category)::text IS NULL OR category = sqlc.narg(category))
  AND (sqlc.narg(max_price)::integer IS NULL OR price <= sqlc.narg(max_price))
  AND strpos(lower(name), lower(@search::text)) > 0
ORDER BY
    CASE WHEN @sort::text = 'price' THEN price END,
    CASE WHEN @sort::text = 'price_desc' THEN price END DESC,
    id
LIMIT @max_rows::integer OFFSET @skip::integer;

-- The same WHERE as ListProducts.
-- name: CountProducts :one
SELECT count(*) FROM products
WHERE (sqlc.narg(category)::text IS NULL OR category = sqlc.narg(category))
  AND (sqlc.narg(max_price)::integer IS NULL OR price <= sqlc.narg(max_price))
  AND strpos(lower(name), lower(@search::text)) > 0;

-- name: CreateProduct :exec
INSERT INTO products (id, name, category, price, stock, created_at)
VALUES ($1, $2, $3, $4, $5, $6);

-- name: SaveProduct :exec
UPDATE products SET name = $2, category = $3, price = $4, stock = $5 WHERE id = $1;

-- name: ChangeStock :exec
UPDATE products SET stock = stock + @change WHERE id = @id;

-- name: DeleteProduct :execrows
DELETE FROM products WHERE id = $1;
