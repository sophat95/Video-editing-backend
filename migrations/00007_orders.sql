-- +goose Up
-- Orders and bank payments (QT-08 §4 D, §6, §7). Statuses: pending (Chờ thanh toán), paid (Đã thanh toán),
-- expired (Hết hạn), review (Cần xử lý), refunded (Đã hoàn tiền).
CREATE SEQUENCE order_code_seq START 1000;

CREATE TABLE orders (
    id             UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    code           TEXT        NOT NULL DEFAULT ('CAO' || nextval('order_code_seq')),
    customer_id    UUID        NOT NULL REFERENCES customers(id),
    product_id     UUID        NOT NULL REFERENCES products(id),
    amount_vnd     BIGINT      NOT NULL CHECK (amount_vnd > 0),
    received_vnd   BIGINT      NOT NULL DEFAULT 0,
    refund_due_vnd BIGINT      NOT NULL DEFAULT 0,
    status         TEXT        NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'paid', 'expired', 'review', 'refunded')),
    expires_at     TIMESTAMPTZ NOT NULL,
    paid_at        TIMESTAMPTZ,
    note           TEXT        NOT NULL DEFAULT '',
    created_at     TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at     TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE UNIQUE INDEX uniq_orders_code ON orders (code);
CREATE INDEX idx_orders_customer_id_created_at ON orders (customer_id, created_at DESC);
CREATE INDEX idx_orders_status_expires_at ON orders (expires_at) WHERE status = 'pending';

-- One row per incoming bank transfer. sepay_id is unique: a repeated notification is processed once (BR-05).
-- status: matched (opened an order), underpaid (order went to Cần xử lý), unmatched (Chờ đối soát tay, E3),
-- refund_due (second payment for an order, E7), ignored (outgoing transfer), resolved (CEO handled it by hand).
CREATE TABLE bank_transactions (
    id               BIGSERIAL PRIMARY KEY,
    sepay_id         BIGINT      NOT NULL,
    source           TEXT        NOT NULL CHECK (source IN ('webhook', 'reconcile')),
    gateway          TEXT        NOT NULL DEFAULT '',
    account_number   TEXT        NOT NULL DEFAULT '',
    amount_vnd       BIGINT      NOT NULL,
    content          TEXT        NOT NULL DEFAULT '',
    transaction_at   TIMESTAMPTZ,
    order_id         UUID        REFERENCES orders(id),
    status           TEXT        NOT NULL CHECK (status IN ('matched', 'underpaid', 'unmatched', 'refund_due', 'ignored', 'resolved')),
    resolved_note    TEXT,
    resolved_at      TIMESTAMPTZ,
    raw              JSONB       NOT NULL DEFAULT '{}'::jsonb,
    created_at       TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE UNIQUE INDEX uniq_bank_transactions_sepay_id ON bank_transactions (sepay_id);
CREATE INDEX idx_bank_transactions_status_created_at ON bank_transactions (status, created_at DESC);

-- What a buyer owns. major_version = the major they bought (free updates in the same major, GD-06); null for a course.
CREATE TABLE entitlements (
    id            UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    customer_id   UUID        NOT NULL REFERENCES customers(id),
    product_id    UUID        NOT NULL REFERENCES products(id),
    order_id      UUID        NOT NULL REFERENCES orders(id),
    major_version INT,
    granted_at    TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    revoked_at    TIMESTAMPTZ
);
CREATE UNIQUE INDEX uniq_entitlements_customer_id_product_id ON entitlements (customer_id, product_id);

-- Security log of every webhook call, valid or not (E11, D8-04). Append-only.
CREATE TABLE webhook_log (
    id           BIGSERIAL PRIMARY KEY,
    source       TEXT        NOT NULL DEFAULT 'sepay',
    ip           TEXT,
    signature_ok BOOLEAN     NOT NULL,
    outcome      TEXT        NOT NULL,
    sepay_id     BIGINT,
    body_sha256  TEXT        NOT NULL,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE TRIGGER trg_webhook_log_append_only BEFORE UPDATE OR DELETE ON webhook_log FOR EACH ROW EXECUTE FUNCTION append_only();

-- +goose Down
DROP TABLE webhook_log;
DROP TABLE entitlements;
DROP TABLE bank_transactions;
DROP TABLE orders;
DROP SEQUENCE order_code_seq;
