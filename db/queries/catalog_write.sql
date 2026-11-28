-- name: GetCatalogActor :one
SELECT u.id AS user_id, c.id AS company_id, c.name, c.city, c.is_buyer, c.is_supplier, m.role
FROM users u JOIN company_members m ON m.user_id = u.id AND m.company_id = u.active_company_id
JOIN companies c ON c.id = m.company_id
WHERE u.telegram_user_id = $1 FOR UPDATE OF u FOR SHARE OF m, c;

-- name: CreateCatalogProduct :one
INSERT INTO products (creator_company_id, name, description, category, brand, base_unit)
VALUES ($1, $2, $3, $4, $5, $6) RETURNING *;

-- name: GetCatalogProduct :one
SELECT * FROM products WHERE id = $1;

-- name: GetUsableCatalogProduct :one
SELECT p.* FROM products p WHERE p.id = sqlc.arg(product_id)
AND (p.creator_company_id = sqlc.arg(company_id) OR EXISTS (
    SELECT 1 FROM supplier_offers o JOIN companies c ON c.id = o.supplier_company_id
    WHERE o.product_id = p.id AND o.is_active AND c.is_supplier
));

-- name: CreateCatalogOffer :one
INSERT INTO supplier_offers (
    product_id, quantity_unit, supplier_company_id, supplier_sku, price_kopecks,
    stock_quantity, minimum_quantity, order_multiple, package_size, is_active
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10) RETURNING *;

-- name: GetOwnedCatalogOffer :one
SELECT * FROM supplier_offers WHERE id = $1 AND supplier_company_id = $2 FOR UPDATE;

-- name: UpdateCatalogOffer :one
UPDATE supplier_offers SET supplier_sku = sqlc.arg(supplier_sku), price_kopecks = sqlc.arg(price_kopecks),
    stock_quantity = sqlc.arg(stock_quantity), minimum_quantity = sqlc.arg(minimum_quantity),
    order_multiple = sqlc.arg(order_multiple), package_size = sqlc.narg(package_size),
    is_active = sqlc.arg(is_active), version = version + 1, updated_at = now()
WHERE id = sqlc.arg(id) AND supplier_company_id = sqlc.arg(company_id)
  AND version = sqlc.arg(expected_version) RETURNING *;

-- name: GetSupplierSettings :one
SELECT * FROM supplier_settings WHERE company_id = $1 FOR UPDATE;

-- name: SaveSupplierSettings :one
INSERT INTO supplier_settings (
    company_id, minimum_order_kopecks, delivery_cost_kopecks, free_delivery_threshold_kopecks,
    delivery_cities, pickup, delivery_estimate
) VALUES (
    sqlc.arg(company_id), sqlc.arg(minimum_order_kopecks), sqlc.arg(delivery_cost_kopecks),
    sqlc.narg(free_delivery_threshold_kopecks), sqlc.arg(delivery_cities), sqlc.arg(pickup), sqlc.arg(delivery_estimate)
) ON CONFLICT (company_id) DO UPDATE SET
    minimum_order_kopecks = EXCLUDED.minimum_order_kopecks, delivery_cost_kopecks = EXCLUDED.delivery_cost_kopecks,
    free_delivery_threshold_kopecks = EXCLUDED.free_delivery_threshold_kopecks,
    delivery_cities = EXCLUDED.delivery_cities, pickup = EXCLUDED.pickup,
    delivery_estimate = EXCLUDED.delivery_estimate, version = supplier_settings.version + 1, updated_at = now()
WHERE supplier_settings.version = sqlc.arg(expected_version) RETURNING *;

-- name: CancelCatalogConfirmations :exec
UPDATE catalog_confirmations SET status = 'cancelled'
WHERE user_id = $1 AND status = 'pending';

-- name: CreateCatalogConfirmation :one
INSERT INTO catalog_confirmations (token, user_id, company_id, action, target_id, expected_version, payload)
VALUES ($1, $2, $3, $4, $5, $6, $7) RETURNING *;

-- name: GetCatalogConfirmation :one
SELECT * FROM catalog_confirmations WHERE token = $1 AND user_id = $2 FOR UPDATE;

-- name: FinishCatalogConfirmation :execrows
UPDATE catalog_confirmations SET status = 'confirmed', result_id = $2, confirmed_at = now()
WHERE token = $1 AND status = 'pending' AND expires_at > now();

-- name: CancelOneCatalogConfirmation :exec
UPDATE catalog_confirmations SET status = 'cancelled' WHERE token = $1 AND user_id = $2 AND status = 'pending';
