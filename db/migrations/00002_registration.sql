-- +goose Up
CREATE TABLE users (
    id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    telegram_user_id BIGINT NOT NULL UNIQUE CHECK (telegram_user_id > 0),
    active_company_id BIGINT,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE companies (
    id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    name TEXT NOT NULL CHECK (char_length(btrim(name)) BETWEEN 1 AND 200),
    city TEXT NOT NULL CHECK (char_length(btrim(city)) BETWEEN 1 AND 120),
    address TEXT NOT NULL CHECK (char_length(btrim(address)) BETWEEN 1 AND 500),
    contact_details TEXT NOT NULL CHECK (char_length(btrim(contact_details)) BETWEEN 1 AND 500),
    is_buyer BOOLEAN NOT NULL,
    is_supplier BOOLEAN NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    CHECK (is_buyer OR is_supplier)
);

CREATE TABLE company_members (
    user_id BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    company_id BIGINT NOT NULL REFERENCES companies(id) ON DELETE CASCADE,
    role TEXT NOT NULL CHECK (role IN ('owner', 'member')),
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (user_id, company_id)
);
CREATE INDEX company_members_company_id_idx ON company_members(company_id);

-- The active company must be one of this user's memberships.
ALTER TABLE users ADD CONSTRAINT users_active_membership_fk
    FOREIGN KEY (id, active_company_id) REFERENCES company_members(user_id, company_id)
    DEFERRABLE INITIALLY DEFERRED;

-- A session precedes user creation, so its identity has no users FK.
CREATE TABLE registration_sessions (
    telegram_user_id BIGINT PRIMARY KEY CHECK (telegram_user_id > 0),
    token TEXT NOT NULL UNIQUE,
    version BIGINT NOT NULL DEFAULT 1 CHECK (version > 0),
    step TEXT NOT NULL CHECK (step IN (
        'activity', 'name', 'city', 'address', 'contact', 'confirm', 'completed', 'cancelled'
    )),
    is_buyer BOOLEAN NOT NULL DEFAULT false,
    is_supplier BOOLEAN NOT NULL DEFAULT false,
    company_name TEXT NOT NULL DEFAULT '' CHECK (char_length(company_name) <= 200),
    city TEXT NOT NULL DEFAULT '' CHECK (char_length(city) <= 120),
    address TEXT NOT NULL DEFAULT '' CHECK (char_length(address) <= 500),
    contact_details TEXT NOT NULL DEFAULT '' CHECK (char_length(contact_details) <= 500),
    expires_at TIMESTAMPTZ NOT NULL,
    completed_company_id BIGINT REFERENCES companies(id) ON DELETE SET NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- Transport bookkeeping, committed with the business operation. No raw updates.
CREATE TABLE telegram_updates (
    update_id BIGINT PRIMARY KEY CHECK (update_id >= 0),
    telegram_user_id BIGINT NOT NULL CHECK (telegram_user_id > 0),
    chat_id BIGINT NOT NULL CHECK (chat_id > 0),
    response JSONB NOT NULL DEFAULT '{}',
    delivered_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX telegram_updates_pending_idx ON telegram_updates(created_at, update_id)
    WHERE delivered_at IS NULL;

-- +goose Down
DROP TABLE telegram_updates;
DROP TABLE registration_sessions;
ALTER TABLE users DROP CONSTRAINT users_active_membership_fk;
DROP TABLE company_members;
DROP TABLE companies;
DROP TABLE users;
