-- name: ListOwnCatalogProducts :many
SELECT * FROM products WHERE creator_company_id = $1 ORDER BY id LIMIT $2 OFFSET $3;

-- name: ListOwnCatalogOffers :many
SELECT sqlc.embed(o), sqlc.embed(p)
FROM supplier_offers o JOIN products p ON p.id = o.product_id
WHERE o.supplier_company_id = $1 ORDER BY o.id LIMIT $2 OFFSET $3;

-- name: SearchCatalogProducts :many
SELECT p.* FROM products p
WHERE (sqlc.arg(query)::text = ''
    OR to_tsvector('russian', p.name || ' ' || p.description || ' ' || p.category || ' ' || p.brand)
        @@ websearch_to_tsquery('russian', sqlc.arg(query)::text)
    OR p.name ILIKE sqlc.arg(pattern)::text OR p.name OPERATOR(public.%) sqlc.arg(query)::text)
AND (sqlc.arg(category)::text = '' OR lower(p.category) = lower(sqlc.arg(category)::text))
AND EXISTS (
    SELECT 1 FROM supplier_offers o JOIN companies c ON c.id = o.supplier_company_id
    LEFT JOIN supplier_settings s ON s.company_id = c.id
    WHERE o.product_id = p.id AND o.is_active AND c.is_supplier
      AND (sqlc.arg(city)::text = '' OR lower(c.city) = lower(sqlc.arg(city)::text)
        OR s.delivery_cities @> ARRAY[lower(sqlc.arg(city)::text)])
      AND (sqlc.narg(min_price)::bigint IS NULL OR o.price_kopecks >= sqlc.narg(min_price)::bigint)
      AND (sqlc.narg(max_price)::bigint IS NULL OR o.price_kopecks <= sqlc.narg(max_price)::bigint)
      AND (NOT sqlc.arg(in_stock)::boolean OR o.stock_quantity >= o.minimum_quantity)
) ORDER BY p.id LIMIT sqlc.arg(page_limit) OFFSET sqlc.arg(page_offset);

-- name: ListPublicCatalogOffers :many
SELECT o.id, o.product_id, o.supplier_company_id, o.supplier_sku, o.price_kopecks,
    o.minimum_quantity, o.order_multiple, o.package_size, o.updated_at,
    (o.stock_quantity >= o.minimum_quantity)::boolean AS available,
    p.name AS product_name, p.description AS product_description, p.category AS product_category,
    p.brand AS product_brand, p.base_unit, c.name AS supplier_name, c.city AS supplier_city
FROM supplier_offers o JOIN products p ON p.id = o.product_id
JOIN companies c ON c.id = o.supplier_company_id
LEFT JOIN supplier_settings s ON s.company_id = c.id
WHERE o.product_id = sqlc.arg(product_id) AND o.is_active AND c.is_supplier
AND (sqlc.arg(city)::text = '' OR lower(c.city) = lower(sqlc.arg(city)::text)
    OR s.delivery_cities @> ARRAY[lower(sqlc.arg(city)::text)])
AND (sqlc.arg(category)::text = '' OR lower(p.category) = lower(sqlc.arg(category)::text))
AND (sqlc.narg(min_price)::bigint IS NULL OR o.price_kopecks >= sqlc.narg(min_price)::bigint)
AND (sqlc.narg(max_price)::bigint IS NULL OR o.price_kopecks <= sqlc.narg(max_price)::bigint)
AND (NOT sqlc.arg(in_stock)::boolean OR o.stock_quantity >= o.minimum_quantity)
ORDER BY o.price_kopecks, o.id LIMIT sqlc.arg(page_limit) OFFSET sqlc.arg(page_offset);

-- name: SearchCatalogSuppliers :many
SELECT c.id, c.name, c.city, (s.company_id IS NOT NULL)::boolean AS settings_configured FROM companies c
LEFT JOIN supplier_settings s ON s.company_id = c.id
WHERE c.is_supplier AND EXISTS (
    SELECT 1 FROM supplier_offers o JOIN products p ON p.id = o.product_id
    WHERE o.supplier_company_id = c.id AND o.is_active
      AND (sqlc.arg(category)::text = '' OR lower(p.category) = lower(sqlc.arg(category)::text))
      AND (sqlc.narg(min_price)::bigint IS NULL OR o.price_kopecks >= sqlc.narg(min_price)::bigint)
      AND (sqlc.narg(max_price)::bigint IS NULL OR o.price_kopecks <= sqlc.narg(max_price)::bigint)
      AND (NOT sqlc.arg(in_stock)::boolean OR o.stock_quantity >= o.minimum_quantity)
)
AND (sqlc.arg(query)::text = '' OR to_tsvector('russian', c.name) @@ websearch_to_tsquery('russian', sqlc.arg(query)::text)
    OR c.name ILIKE sqlc.arg(pattern)::text OR c.name OPERATOR(public.%) sqlc.arg(query)::text)
AND (sqlc.arg(city)::text = '' OR lower(c.city) = lower(sqlc.arg(city)::text)
    OR s.delivery_cities @> ARRAY[lower(sqlc.arg(city)::text)])
ORDER BY c.id LIMIT sqlc.arg(page_limit) OFFSET sqlc.arg(page_offset);

-- name: GetPublicSupplierCard :one
SELECT c.id, c.name, c.city, c.address, c.contact_details,
    (s.company_id IS NOT NULL)::boolean AS settings_configured,
    COALESCE(s.minimum_order_kopecks, 0)::bigint AS minimum_order_kopecks,
    COALESCE(s.delivery_cost_kopecks, 0)::bigint AS delivery_cost_kopecks,
    s.free_delivery_threshold_kopecks, COALESCE(s.delivery_cities, '{}'::text[])::text[] AS delivery_cities,
    COALESCE(s.pickup, false)::boolean AS pickup, COALESCE(s.delivery_estimate, '')::text AS delivery_estimate
FROM companies c LEFT JOIN supplier_settings s ON s.company_id = c.id
WHERE c.id = $1 AND c.is_supplier
AND EXISTS (SELECT 1 FROM supplier_offers o WHERE o.supplier_company_id = c.id AND o.is_active);
