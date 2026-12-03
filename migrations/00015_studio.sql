-- +goose Up
-- Skills 07-08 (QT-08 §4 A-F): the CEO's own digital products go through Gates S1-S5 before and after sale.
CREATE TABLE studio_items (
    id           UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    slug         TEXT        NOT NULL CHECK (slug ~ '^[a-z0-9]+(-[a-z0-9]+)*$' AND length(slug) BETWEEN 3 AND 60),
    name         TEXT        NOT NULL,
    type         TEXT        NOT NULL CHECK (type IN ('plugin', 'skill', 'template', 'course')),
    status       TEXT        NOT NULL DEFAULT 'packaging' CHECK (status IN ('packaging', 's2', 's3', 'listed', 'launched', 'closed')),
    price_vnd    INTEGER     NOT NULL CHECK (price_vnd >= 0),
    semver       TEXT        NOT NULL DEFAULT '1.0.0',
    source_path  TEXT        NOT NULL,
    card         JSONB       NOT NULL DEFAULT '{}'::jsonb, -- the Gate S1 card (buyer, problem, software...)
    product_id   UUID REFERENCES products(id),
    created_at   TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at   TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE UNIQUE INDEX uniq_studio_items_slug ON studio_items (slug);

CREATE TABLE studio_reports (
    id             UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    item_id        UUID REFERENCES studio_items(id), -- null for S1 (before a product exists) and S5 (weekly)
    gate           SMALLINT    NOT NULL CHECK (gate BETWEEN 1 AND 5),
    attempt        INTEGER     NOT NULL DEFAULT 1,
    status         TEXT        NOT NULL CHECK (status IN ('waiting', 'presented', 'failed', 'decided')),
    agent_job_id   UUID REFERENCES agent_jobs(id),
    payload        JSONB,
    error          TEXT,
    note           TEXT,                              -- the CEO's change request this attempt answers
    decision       TEXT CHECK (decision IN ('select_option', 'approve', 'request_changes', 'cancel')),
    option_index   INTEGER,
    decision_note  TEXT,
    decided_by     UUID REFERENCES users(id),
    decided_ip     TEXT,
    decided_at     TIMESTAMPTZ,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX idx_studio_reports_status ON studio_reports (status, created_at);
CREATE INDEX idx_studio_reports_item_id ON studio_reports (item_id, gate, attempt);

ALTER TABLE agent_jobs DROP CONSTRAINT agent_jobs_kind_check;
ALTER TABLE agent_jobs ADD CONSTRAINT agent_jobs_kind_check CHECK (kind IN ('test_upload', 'write_file', 'project_init', 'analyze_reference',
    'index_library', 'gather_assets', 'build_project', 'qc_master', 'scan_assets', 'package_product'));

-- +goose Down
DELETE FROM agent_jobs WHERE kind IN ('scan_assets', 'package_product');
ALTER TABLE agent_jobs DROP CONSTRAINT agent_jobs_kind_check;
ALTER TABLE agent_jobs ADD CONSTRAINT agent_jobs_kind_check CHECK (kind IN ('test_upload', 'write_file', 'project_init', 'analyze_reference',
    'index_library', 'gather_assets', 'build_project', 'qc_master'));
DROP TABLE studio_reports;
DROP TABLE studio_items;
