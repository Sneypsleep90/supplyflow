-- name: BeginTelegramUpdate :one
INSERT INTO telegram_updates (update_id, telegram_user_id, chat_id) VALUES ($1, $2, $3)
ON CONFLICT (update_id) DO NOTHING RETURNING update_id;

-- name: GetTelegramUpdate :one
SELECT * FROM telegram_updates WHERE update_id = $1;

-- name: SaveTelegramResponse :exec
UPDATE telegram_updates SET response = $2 WHERE update_id = $1;

-- name: MarkTelegramDelivered :exec
UPDATE telegram_updates SET delivered_at = now() WHERE update_id = $1;

-- name: ListPendingTelegramUpdates :many
SELECT * FROM telegram_updates WHERE delivered_at IS NULL
ORDER BY created_at, update_id LIMIT 100;
