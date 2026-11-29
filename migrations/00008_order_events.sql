-- +goose Up
-- Order history (D9-06): every payment outcome and every CEO action on an order or bank transaction, append-only.
-- actor: system (webhook, reconcile, expiry job) or ceo (user_id + ip).
CREATE TABLE order_events (
    id          BIGSERIAL PRIMARY KEY,
    order_id    UUID        REFERENCES orders(id),
    txn_id      BIGINT      REFERENCES bank_transactions(id),
    actor       TEXT        NOT NULL CHECK (actor IN ('system', 'ceo')),
    user_id     UUID        REFERENCES users(id),
    ip          TEXT,
    action      TEXT        NOT NULL,
    note        TEXT        NOT NULL DEFAULT '',
    created_at  TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CHECK (order_id IS NOT NULL OR txn_id IS NOT NULL)
);
CREATE INDEX idx_order_events_order_id_created_at ON order_events (order_id, created_at);
CREATE INDEX idx_order_events_txn_id ON order_events (txn_id);
CREATE TRIGGER trg_order_events_append_only BEFORE UPDATE OR DELETE ON order_events FOR EACH ROW EXECUTE FUNCTION append_only();

-- +goose Down
DROP TABLE order_events;
