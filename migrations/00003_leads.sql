-- +goose Up
-- Skill 01 (QT-02): a scan fetches leads, filters and scores them, then presents Gate 1. Gate 1 belongs to a
-- scan, not to a project: the project only exists once the CEO selects a lead (D4-06).
CREATE TABLE scan_runs (
    id               UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    trigger          TEXT        NOT NULL CHECK (trigger IN ('schedule', 'manual')),
    status           TEXT        NOT NULL DEFAULT 'queued' CHECK (status IN ('queued', 'running', 'presented', 'failed')),
    report           JSONB,
    error            TEXT,
    decision         TEXT        CHECK (decision IN ('select_option', 'cancel')),
    option_index     SMALLINT,
    selected_lead_id UUID,
    project_id       UUID        REFERENCES projects(id),
    decided_by       UUID        REFERENCES users(id),
    decided_ip       INET,
    decided_at       TIMESTAMPTZ,
    created_at       TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    started_at       TIMESTAMPTZ,
    finished_at      TIMESTAMPTZ
);
CREATE INDEX idx_scan_runs_created_at ON scan_runs (created_at DESC);
-- At most one scan queued or running: the schedule and "Quét ngay" never run two scans at once.
CREATE UNIQUE INDEX uniq_scan_runs_active ON scan_runs ((true)) WHERE status IN ('queued', 'running');

-- Every lead ever fetched or pasted. (source, external_id) replaces leads_seen.json (BR-06, E4).
-- status: inbox = Upwork job pasted, waiting for the next scan; new; rejected; presented; selected.
CREATE TABLE leads (
    id                UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    scan_run_id       UUID          REFERENCES scan_runs(id),
    source            TEXT          NOT NULL CHECK (source IN ('reddit', 'freelancer', 'upwork')),
    external_id       TEXT          NOT NULL,
    fingerprint       TEXT          NOT NULL,
    url               TEXT          NOT NULL,
    title             TEXT          NOT NULL,
    description       TEXT          NOT NULL DEFAULT '',
    client            TEXT,
    budget            NUMERIC(12, 2),
    budget_type       TEXT          CHECK (budget_type IN ('video', 'hour', 'fixed')),
    client_spend_usd  NUMERIC(12, 2),
    client_rating     NUMERIC(3, 2),
    deadline          DATE,
    posted_at         TIMESTAMPTZ,
    niche             TEXT          CHECK (niche IN ('UI Motion', 'VFX / Blender 3D', 'Real Estate', 'Talking Head')),
    score             SMALLINT      CHECK (score BETWEEN 0 AND 100),
    credibility       TEXT,
    suspicious        TEXT,
    status            TEXT          NOT NULL DEFAULT 'new' CHECK (status IN ('inbox', 'new', 'rejected', 'presented', 'selected')),
    reject_reason     TEXT          CHECK (reject_reason IN ('for_hire', 'duplicate', 'below_threshold', 'wrong_niche', 'not_top')),
    rank              SMALLINT,
    project_id        UUID          REFERENCES projects(id),
    raw               JSONB         NOT NULL DEFAULT '{}'::jsonb,
    created_at        TIMESTAMPTZ   NOT NULL DEFAULT NOW()
);
CREATE UNIQUE INDEX uniq_leads_source_external_id ON leads (source, external_id);
CREATE INDEX idx_leads_fingerprint ON leads (fingerprint);
CREATE INDEX idx_leads_scan_run_id_rank ON leads (scan_run_id, rank);
CREATE INDEX idx_leads_status ON leads (status) WHERE status = 'inbox';

ALTER TABLE scan_runs ADD CONSTRAINT fk_scan_runs_leads FOREIGN KEY (selected_lead_id) REFERENCES leads(id);

-- +goose Down
ALTER TABLE scan_runs DROP CONSTRAINT fk_scan_runs_leads;
DROP TABLE leads;
DROP TABLE scan_runs;
