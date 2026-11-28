-- +goose Up
CREATE EXTENSION IF NOT EXISTS pg_trgm WITH SCHEMA public;

CREATE TABLE products (
    id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    creator_company_id BIGINT NOT NULL REFERENCES companies(id) ON DELETE RESTRICT,
    name TEXT NOT NULL CHECK (char_length(btrim(name)) BETWEEN 1 AND 200),
    description TEXT NOT NULL DEFAULT '' CHECK (char_length(description) <= 1000),
    category TEXT NOT NULL CHECK (char_length(btrim(category)) BETWEEN 1 AND 120),
    brand TEXT NOT NULL DEFAULT '' CHECK (char_length(brand) <= 120),
    base_unit TEXT NOT NULL CHECK (base_unit IN ('kg', 'l', 'pcs')),
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (id, base_unit)
);
CREATE INDEX products_creator_idx ON products(creator_company_id, id);
CREATE INDEX products_category_idx ON products(lower(category), id);
CREATE INDEX products_name_trgm_idx ON products USING gin(name public.gin_trgm_ops);
CREATE INDEX products_fts_idx ON products USING gin(
    to_tsvector('russian', name || ' ' || description || ' ' || category || ' ' || brand)
);

CREATE TABLE supplier_offers (
    id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    product_id BIGINT NOT NULL,
    quantity_unit TEXT NOT NULL,
    supplier_company_id BIGINT NOT NULL REFERENCES companies(id) ON DELETE RESTRICT,
    supplier_sku TEXT NOT NULL CHECK (char_length(btrim(supplier_sku)) BETWEEN 1 AND 80),
    price_kopecks BIGINT NOT NULL CHECK (price_kopecks > 0),
    stock_quantity NUMERIC NOT NULL CHECK (
        scale(stock_quantity) <= 3 AND stock_quantity BETWEEN 0 AND 999999999999999.999
    ),
    minimum_quantity NUMERIC NOT NULL CHECK (
        scale(minimum_quantity) <= 3 AND minimum_quantity > 0 AND minimum_quantity <= 999999999999999.999
    ),
    order_multiple NUMERIC NOT NULL CHECK (
        scale(order_multiple) <= 3 AND order_multiple > 0 AND order_multiple <= 999999999999999.999
    ),
    package_size NUMERIC CHECK (
        scale(package_size) <= 3 AND package_size > 0 AND package_size <= 999999999999999.999
    ),
    is_active BOOLEAN NOT NULL DEFAULT true,
    version BIGINT NOT NULL DEFAULT 1 CHECK (version > 0),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    FOREIGN KEY (product_id, quantity_unit) REFERENCES products(id, base_unit) ON DELETE RESTRICT,
    UNIQUE (supplier_company_id, supplier_sku),
    CHECK (CASE WHEN order_multiple > 0 THEN mod(minimum_quantity, order_multiple) = 0 ELSE false END),
    CHECK (package_size IS NULL OR CASE WHEN package_size > 0 THEN (
        mod(stock_quantity, package_size) = 0 AND mod(minimum_quantity, package_size) = 0
        AND mod(order_multiple, package_size) = 0
    ) ELSE false END),
    CHECK (quantity_unit <> 'pcs' OR (
        stock_quantity = trunc(stock_quantity) AND minimum_quantity = trunc(minimum_quantity)
        AND order_multiple = trunc(order_multiple)
        AND (package_size IS NULL OR package_size = trunc(package_size))
    ))
);
CREATE INDEX supplier_offers_owner_idx ON supplier_offers(supplier_company_id, id);
CREATE INDEX supplier_offers_public_price_idx ON supplier_offers(product_id, price_kopecks, id) WHERE is_active;
CREATE INDEX supplier_offers_available_idx ON supplier_offers(product_id, price_kopecks, id)
    WHERE is_active AND stock_quantity >= minimum_quantity;

CREATE TABLE supplier_settings (
    company_id BIGINT PRIMARY KEY REFERENCES companies(id) ON DELETE RESTRICT,
    minimum_order_kopecks BIGINT NOT NULL CHECK (minimum_order_kopecks >= 0),
    delivery_cost_kopecks BIGINT NOT NULL CHECK (delivery_cost_kopecks >= 0),
    free_delivery_threshold_kopecks BIGINT CHECK (free_delivery_threshold_kopecks >= 0),
    delivery_cities TEXT[] NOT NULL DEFAULT '{}' CHECK (
        cardinality(delivery_cities) <= 10 AND array_position(delivery_cities, NULL) IS NULL
    ),
    pickup BOOLEAN NOT NULL,
    delivery_estimate TEXT NOT NULL CHECK (char_length(btrim(delivery_estimate)) BETWEEN 1 AND 200),
    version BIGINT NOT NULL DEFAULT 1 CHECK (version > 0),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX supplier_settings_delivery_idx ON supplier_settings USING gin(delivery_cities);
CREATE INDEX companies_supplier_city_idx ON companies(lower(city), id) WHERE is_supplier;
CREATE INDEX companies_supplier_name_trgm_idx ON companies USING gin(name public.gin_trgm_ops) WHERE is_supplier;
CREATE INDEX companies_supplier_fts_idx ON companies USING gin(to_tsvector('russian', name)) WHERE is_supplier;

CREATE TABLE catalog_confirmations (
    token TEXT PRIMARY KEY,
    user_id BIGINT NOT NULL REFERENCES users(id) ON DELETE RESTRICT,
    company_id BIGINT NOT NULL REFERENCES companies(id) ON DELETE RESTRICT,
    action TEXT NOT NULL CHECK (action IN ('create_product', 'create_offer', 'edit_offer', 'set_settings')),
    target_id BIGINT,
    expected_version BIGINT NOT NULL CHECK (expected_version >= 0),
    payload JSONB NOT NULL,
    status TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'confirmed', 'cancelled')),
    result_id BIGINT,
    expires_at TIMESTAMPTZ NOT NULL DEFAULT now() + interval '10 minutes',
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    confirmed_at TIMESTAMPTZ
);
CREATE INDEX catalog_confirmations_actor_idx ON catalog_confirmations(user_id, created_at) WHERE status = 'pending';

-- +goose Down
DROP TABLE catalog_confirmations;
DROP INDEX companies_supplier_fts_idx;
DROP INDEX companies_supplier_name_trgm_idx;
DROP INDEX companies_supplier_city_idx;
DROP TABLE supplier_settings;
DROP TABLE supplier_offers;
DROP TABLE products;
-- pg_trgm may be shared with other modules; keep the extension on rollback.
