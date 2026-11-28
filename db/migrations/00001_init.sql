-- +goose Up
-- Establish a versioned migration baseline without application tables.
SELECT 1;

-- +goose Down
SELECT 1;
