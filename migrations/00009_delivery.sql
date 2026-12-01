-- +goose Up
-- Delivery (QT-08 steps 25-29, wave 9). purchased_version: the version that was current when the order was paid;
-- with the last download it decides "Có bản mới" (free inside the same major, GD-06).
ALTER TABLE entitlements ADD COLUMN purchased_version TEXT;

-- Every download link handed out (who, which version, until when). Append-only.
CREATE TABLE downloads (
    id           BIGSERIAL PRIMARY KEY,
    customer_id  UUID        NOT NULL REFERENCES customers(id),
    product_id   UUID        NOT NULL REFERENCES products(id),
    version_id   UUID        NOT NULL REFERENCES product_versions(id),
    semver       TEXT        NOT NULL,
    ip           TEXT,
    expires_at   TIMESTAMPTZ NOT NULL,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX idx_downloads_customer_id_product_id_created_at ON downloads (customer_id, product_id, created_at DESC);
CREATE TRIGGER trg_downloads_append_only BEFORE UPDATE OR DELETE ON downloads FOR EACH ROW EXECUTE FUNCTION append_only();

-- Student codes for courses (BR-08): one per paid order, HV-0001 style. The CEO matches the code when a student asks to
-- join the private group and marks them joined (GD-08: joining is done by hand).
CREATE SEQUENCE student_code_seq START 1;
CREATE TABLE student_codes (
    id              UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    code            TEXT        NOT NULL DEFAULT ('HV-' || lpad(nextval('student_code_seq')::text, 4, '0')),
    order_id        UUID        NOT NULL REFERENCES orders(id),
    customer_id     UUID        NOT NULL REFERENCES customers(id),
    product_id      UUID        NOT NULL REFERENCES products(id),
    joined_group_at TIMESTAMPTZ,
    joined_by       UUID        REFERENCES users(id),
    created_at      TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE UNIQUE INDEX uniq_student_codes_code ON student_codes (code);
CREATE UNIQUE INDEX uniq_student_codes_order_id ON student_codes (order_id);

-- +goose Down
DROP TABLE student_codes;
DROP SEQUENCE student_code_seq;
DROP TABLE downloads;
ALTER TABLE entitlements DROP COLUMN purchased_version;
