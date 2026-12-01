-- +goose Up
-- Electron agent on the CEO's editing PC (architecture §1, §8). A device pairs with a one-time code the CEO creates
-- on the web; its token is opaque, stored as sha256, revocable, and can only take its jobs and send results/uploads.
CREATE TABLE agent_pairings (
    id          UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    code_hash   TEXT        NOT NULL,
    created_by  UUID        NOT NULL REFERENCES users(id),
    expires_at  TIMESTAMPTZ NOT NULL,
    used_at     TIMESTAMPTZ,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE UNIQUE INDEX uniq_agent_pairings_code_hash ON agent_pairings (code_hash);

CREATE TABLE agent_devices (
    id            UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    name          TEXT        NOT NULL CHECK (length(name) BETWEEN 1 AND 80),
    token_hash    TEXT        NOT NULL,
    platform      TEXT        NOT NULL DEFAULT '',
    agent_version TEXT        NOT NULL DEFAULT '',
    paired_by     UUID        NOT NULL REFERENCES users(id),
    last_seen_at  TIMESTAMPTZ,
    last_ip       TEXT,
    revoked_at    TIMESTAMPTZ,
    revoked_by    UUID        REFERENCES users(id),
    created_at    TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE UNIQUE INDEX uniq_agent_devices_token_hash ON agent_devices (token_hash);

-- Jobs for the agent. device_id NULL = any active device may take it. A taken job holds a lease; if the agent dies
-- the lease runs out and the job goes back to the queue (D10-04).
CREATE TABLE agent_jobs (
    id           UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    device_id    UUID        REFERENCES agent_devices(id),
    project_id   UUID        REFERENCES projects(id),
    kind         TEXT        NOT NULL CHECK (kind IN ('test_upload', 'write_file', 'project_init')),
    status       TEXT        NOT NULL DEFAULT 'queued' CHECK (status IN ('queued', 'running', 'done', 'failed', 'blocked')),
    input        JSONB       NOT NULL DEFAULT '{}'::jsonb,
    result       JSONB,
    error        TEXT,
    taken_by     UUID        REFERENCES agent_devices(id),
    attempts     SMALLINT    NOT NULL DEFAULT 0,
    lease_until  TIMESTAMPTZ,
    created_by   UUID        REFERENCES users(id),
    created_at   TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    started_at   TIMESTAMPTZ,
    finished_at  TIMESTAMPTZ
);
CREATE INDEX idx_agent_jobs_status_created_at ON agent_jobs (created_at) WHERE status = 'queued';

-- Files the agent uploaded for a job: multipart into the artifacts bucket under the job's prefix, sha256 re-checked.
CREATE TABLE agent_uploads (
    id          UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    job_id      UUID        NOT NULL REFERENCES agent_jobs(id),
    s3_key      TEXT        NOT NULL,
    s3_upload_id TEXT       NOT NULL,
    size_bytes  BIGINT      NOT NULL CHECK (size_bytes > 0),
    sha256      TEXT        NOT NULL CHECK (sha256 ~ '^[0-9a-f]{64}$'),
    part_size   BIGINT      NOT NULL,
    status      TEXT        NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'done', 'failed')),
    error       TEXT,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    finished_at TIMESTAMPTZ
);
CREATE UNIQUE INDEX uniq_agent_uploads_s3_key ON agent_uploads (s3_key);

-- Security audit of the agent side (E6: write blocked outside the project folder or into footage), pairing, revoke.
CREATE TABLE agent_audit (
    id          BIGSERIAL PRIMARY KEY,
    device_id   UUID        REFERENCES agent_devices(id),
    job_id      UUID        REFERENCES agent_jobs(id),
    user_id     UUID        REFERENCES users(id),
    kind        TEXT        NOT NULL,
    message     TEXT        NOT NULL,
    detail      JSONB       NOT NULL DEFAULT '{}'::jsonb,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX idx_agent_audit_created_at ON agent_audit (created_at DESC);
CREATE TRIGGER trg_agent_audit_append_only BEFORE UPDATE OR DELETE ON agent_audit FOR EACH ROW EXECUTE FUNCTION append_only();

-- +goose Down
DROP TABLE agent_audit;
DROP TABLE agent_uploads;
DROP TABLE agent_jobs;
DROP TABLE agent_devices;
DROP TABLE agent_pairings;
