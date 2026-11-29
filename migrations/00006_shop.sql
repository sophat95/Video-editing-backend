-- +goose Up
-- Buyers on the shop website (QT-08 step 21): email + one-time code, no password. A row exists only after the
-- email was verified once; codes are kept as HMAC, never in clear.
CREATE TABLE customers (
    id                UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    email             TEXT        NOT NULL CHECK (email = lower(email) AND length(email) <= 254),
    name              TEXT        NOT NULL DEFAULT '',
    email_verified_at TIMESTAMPTZ NOT NULL,
    last_login_at     TIMESTAMPTZ,
    created_at        TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE UNIQUE INDEX uniq_customers_email ON customers (email);

CREATE TABLE customer_otps (
    id          UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    email       TEXT        NOT NULL,
    code_hash   TEXT        NOT NULL,
    attempts    SMALLINT    NOT NULL DEFAULT 0,
    expires_at  TIMESTAMPTZ NOT NULL,
    used_at     TIMESTAMPTZ,
    ip          TEXT,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX idx_customer_otps_email_created_at ON customer_otps (email, created_at DESC);

-- Transactional email outbox (QT-08 BR-12): only a template code + checked fields, never free text.
-- The worker sends, then wipes payload (an OTP must not stay readable in the database).
CREATE TABLE mail_outbox (
    id              BIGSERIAL PRIMARY KEY,
    to_email        TEXT        NOT NULL,
    template        TEXT        NOT NULL,
    payload         JSONB       NOT NULL DEFAULT '{}'::jsonb,
    status          TEXT        NOT NULL DEFAULT 'queued' CHECK (status IN ('queued', 'sent', 'failed')),
    attempts        SMALLINT    NOT NULL DEFAULT 0,
    last_error      TEXT,
    next_attempt_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    created_at      TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    sent_at         TIMESTAMPTZ
);
CREATE INDEX idx_mail_outbox_status_next_attempt_at ON mail_outbox (next_attempt_at) WHERE status = 'queued';

-- M12.2: a portfolio item is public only when the CEO ticks it (the client of that project agreed, QT-07 Q-01).
ALTER TABLE portfolio_links ADD COLUMN is_public BOOLEAN NOT NULL DEFAULT FALSE;

-- +goose Down
ALTER TABLE portfolio_links DROP COLUMN is_public;
DROP TABLE mail_outbox;
DROP TABLE customer_otps;
DROP TABLE customers;
