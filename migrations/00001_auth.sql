-- +goose Up
CREATE EXTENSION IF NOT EXISTS pgcrypto;

-- Admin users. Only one owner (the CEO) exists; created by `cmd/admin create-owner` (architecture §7).
CREATE TABLE users (
    id              UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    email           TEXT        NOT NULL,
    password_hash   TEXT        NOT NULL,
    role            TEXT        NOT NULL DEFAULT 'owner' CHECK (role IN ('owner')),
    token_version   INTEGER     NOT NULL DEFAULT 0,
    failed_logins   INTEGER     NOT NULL DEFAULT 0,
    locked_until    TIMESTAMPTZ,
    totp_secret_enc TEXT,
    totp_enabled    BOOLEAN     NOT NULL DEFAULT false,
    last_login_at   TIMESTAMPTZ,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE UNIQUE INDEX uniq_users_email ON users (lower(email));
CREATE UNIQUE INDEX uniq_users_owner ON users (role) WHERE role = 'owner';

-- Opaque refresh tokens, stored as sha256; single-use with rotation inside a family.
CREATE TABLE refresh_tokens (
    id          UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id     UUID        NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    token_hash  TEXT        NOT NULL,
    family_id   UUID        NOT NULL,
    jti         UUID        NOT NULL,
    mfa         BOOLEAN     NOT NULL DEFAULT false,
    auth_time   TIMESTAMPTZ NOT NULL,
    user_agent  TEXT,
    ip          INET,
    expires_at  TIMESTAMPTZ NOT NULL,
    used        BOOLEAN     NOT NULL DEFAULT false,
    used_at     TIMESTAMPTZ,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE UNIQUE INDEX uniq_refresh_tokens_token_hash ON refresh_tokens (token_hash);
CREATE INDEX idx_refresh_tokens_user_id ON refresh_tokens (user_id);
CREATE INDEX idx_refresh_tokens_family_id ON refresh_tokens (family_id);

-- One-time TOTP recovery codes, stored as sha256.
CREATE TABLE recovery_codes (
    id          UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id     UUID        NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    code_hash   TEXT        NOT NULL,
    used_at     TIMESTAMPTZ,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX idx_recovery_codes_user_id ON recovery_codes (user_id);

-- Append-only security events (auth-flow §11.4). No raw tokens or passwords.
CREATE TABLE auth_audit (
    id          BIGSERIAL PRIMARY KEY,
    event       TEXT        NOT NULL,
    user_id     UUID,
    ip          INET,
    user_agent  TEXT,
    detail      JSONB       NOT NULL DEFAULT '{}'::jsonb,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX idx_auth_audit_user_id_created_at ON auth_audit (user_id, created_at);

-- +goose StatementBegin
CREATE FUNCTION auth_audit_append_only() RETURNS trigger AS $$
BEGIN
    RAISE EXCEPTION 'auth_audit is append-only';
END;
$$ LANGUAGE plpgsql;
-- +goose StatementEnd
CREATE TRIGGER trg_auth_audit_append_only BEFORE UPDATE OR DELETE ON auth_audit
    FOR EACH ROW EXECUTE FUNCTION auth_audit_append_only();

-- +goose Down
DROP TABLE auth_audit;
DROP FUNCTION auth_audit_append_only();
DROP TABLE recovery_codes;
DROP TABLE refresh_tokens;
DROP TABLE users;
