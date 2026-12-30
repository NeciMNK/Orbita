-- name: ListUsers :many
SELECT * FROM users ORDER BY created_at DESC LIMIT $1 OFFSET $2;

-- name: GetUserByID :one
SELECT * FROM users WHERE id = $1;

-- name: GetUserBySubToken :one
SELECT * FROM users WHERE sub_token = $1;

-- name: CreateUser :one
INSERT INTO users (
    username, sub_token, status, expire_at, traffic_limit_bytes,
    is_free_plan, is_trusted, is_friend, is_non_paying, grace_days
) VALUES (
    $1, $2, $3, $4, $5, $6, $7, $8, $9, $10
) RETURNING *;

-- name: ExtendUserExpiry :one
UPDATE users
SET expire_at = CASE
        WHEN expire_at IS NULL THEN NULL
        WHEN expire_at > now() THEN expire_at + make_interval(days => sqlc.arg(days)::int)
        WHEN sqlc.arg(days)::int > 0 THEN now() + make_interval(days => sqlc.arg(days)::int)
        ELSE expire_at
    END,
    status = CASE
        WHEN status = 'expired' AND sqlc.arg(days)::int > 0 THEN 'active'
        ELSE status
    END,
    updated_at = now()
WHERE id = sqlc.arg(id)
RETURNING *;
