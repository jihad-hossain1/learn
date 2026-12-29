-- name: CreateUser :exec
INSERT INTO users (id, email, role, password_hash) VALUES ($1, $2, $3, $4);

-- name: UserByEmail :one
SELECT * FROM users WHERE email = $1;

-- name: CreateSession :exec
INSERT INTO sessions (token_hash, user_id, expires_at) VALUES ($1, $2, $3);

-- name: UserBySession :one
SELECT u.* FROM users u JOIN sessions s ON s.user_id = u.id
WHERE s.token_hash = $1 AND s.expires_at > @now;

-- name: DeleteSession :exec
DELETE FROM sessions WHERE token_hash = $1;

-- name: DeleteOldSessions :exec
DELETE FROM sessions WHERE expires_at <= @now;
