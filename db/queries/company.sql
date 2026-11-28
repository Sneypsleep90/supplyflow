-- name: LockRegistrationActor :exec
SELECT pg_advisory_xact_lock(sqlc.arg(telegram_user_id)::bigint);

-- name: GetUserByTelegramID :one
SELECT * FROM users WHERE telegram_user_id = $1;

-- name: UpsertUser :one
INSERT INTO users (telegram_user_id) VALUES ($1)
ON CONFLICT (telegram_user_id) DO UPDATE SET telegram_user_id = EXCLUDED.telegram_user_id
RETURNING *;

-- name: GetRegistrationSession :one
SELECT * FROM registration_sessions WHERE telegram_user_id = $1 FOR UPDATE;

-- name: BeginRegistration :one
INSERT INTO registration_sessions (telegram_user_id, token, step, expires_at)
VALUES ($1, $2, 'activity', now() + interval '30 minutes')
ON CONFLICT (telegram_user_id) DO UPDATE SET
    token = EXCLUDED.token, version = 1, step = 'activity',
    is_buyer = false, is_supplier = false, company_name = '', city = '', address = '', contact_details = '',
    expires_at = EXCLUDED.expires_at, completed_company_id = NULL, updated_at = now()
RETURNING *;

-- name: SaveRegistration :one
UPDATE registration_sessions SET
    step = sqlc.arg(step), is_buyer = sqlc.arg(is_buyer), is_supplier = sqlc.arg(is_supplier),
    company_name = sqlc.arg(company_name), city = sqlc.arg(city), address = sqlc.arg(address),
    contact_details = sqlc.arg(contact_details), version = version + 1, updated_at = now()
WHERE telegram_user_id = sqlc.arg(telegram_user_id) AND token = sqlc.arg(token)
  AND version = sqlc.arg(expected_version)
RETURNING *;

-- name: CancelRegistration :exec
UPDATE registration_sessions SET step = 'cancelled', version = version + 1,
    company_name = '', city = '', address = '', contact_details = '', updated_at = now()
WHERE telegram_user_id = $1 AND step NOT IN ('completed', 'cancelled');

-- name: CreateCompany :one
INSERT INTO companies (name, city, address, contact_details, is_buyer, is_supplier)
VALUES ($1, $2, $3, $4, $5, $6) RETURNING *;

-- name: CreateOwnerMembership :exec
INSERT INTO company_members (user_id, company_id, role) VALUES ($1, $2, 'owner');

-- name: SetActiveCompany :one
UPDATE users SET active_company_id = sqlc.arg(company_id)::bigint
WHERE telegram_user_id = sqlc.arg(telegram_user_id)
  AND EXISTS (
    SELECT 1 FROM company_members
    WHERE company_members.user_id = users.id AND company_members.company_id = sqlc.arg(company_id)::bigint
  )
RETURNING users.id;

-- name: CompleteRegistration :execrows
UPDATE registration_sessions SET step = 'completed', version = version + 1,
    completed_company_id = sqlc.arg(company_id), updated_at = now()
WHERE telegram_user_id = sqlc.arg(telegram_user_id) AND token = sqlc.arg(token)
  AND version = sqlc.arg(expected_version) AND step = 'confirm' AND expires_at > now();

-- name: GetActiveCompany :one
SELECT c.*, m.role FROM users u
JOIN company_members m ON m.user_id = u.id AND m.company_id = u.active_company_id
JOIN companies c ON c.id = m.company_id
WHERE u.telegram_user_id = $1;

-- name: ListMemberCompanies :many
SELECT c.*, m.role FROM users u
JOIN company_members m ON m.user_id = u.id
JOIN companies c ON c.id = m.company_id
WHERE u.telegram_user_id = $1 ORDER BY c.id
LIMIT $2 OFFSET $3;

-- name: CanAccessCompanies :one
SELECT (count(*) = cardinality(sqlc.arg(company_ids)::bigint[]))::boolean AS allowed
FROM company_members m JOIN users u ON u.id = m.user_id
WHERE u.telegram_user_id = sqlc.arg(telegram_user_id)
  AND m.company_id = ANY(sqlc.arg(company_ids)::bigint[]);
