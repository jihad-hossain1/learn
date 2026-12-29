-- +goose Up
CREATE TABLE users (
    id            text  PRIMARY KEY,
    email         text  NOT NULL UNIQUE,
    role          text  NOT NULL CHECK (role IN ('user', 'admin')),
    password_hash bytea NOT NULL
);

CREATE TABLE sessions (
    token_hash bytea       PRIMARY KEY,              -- never the token itself
    user_id    text        NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    expires_at timestamptz NOT NULL
);

CREATE TABLE products (
    id         text        PRIMARY KEY,
    name       text        NOT NULL CHECK (name <> ''),
    category   text        NOT NULL,
    price      integer     NOT NULL CHECK (price > 0),
    stock      integer     NOT NULL CHECK (stock >= 0),
    created_at timestamptz NOT NULL
);

CREATE TABLE orders (
    id         text        PRIMARY KEY,              -- random: nobody can guess it
    seq        bigint      GENERATED ALWAYS AS IDENTITY UNIQUE, -- for sorting
    user_id    text        NOT NULL REFERENCES users (id),
    status     text        NOT NULL DEFAULT 'new' CHECK (status IN ('new', 'shipped', 'cancelled')),
    total      bigint      NOT NULL DEFAULT 0,
    idem_key   text,
    created_at timestamptz NOT NULL,
    UNIQUE (user_id, idem_key)
);
CREATE INDEX orders_user_idx ON orders (user_id, seq DESC);

CREATE TABLE order_items (
    order_id   text    NOT NULL REFERENCES orders (id) ON DELETE CASCADE,
    line       integer NOT NULL,                     -- 0, 1, 2 ... as in the request
    product_id text    NOT NULL,                     -- no REFERENCES: products may be deleted
    name       text    NOT NULL,
    price      integer NOT NULL,
    quantity   integer NOT NULL CHECK (quantity > 0),
    PRIMARY KEY (order_id, line)
);

-- +goose Down
DROP TABLE order_items, orders, products, sessions, users;
