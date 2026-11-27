-- +goose Up
-- Projects replace project_state.json; status follows QT-01 §7 (10 states).
CREATE TABLE projects (
    id             UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    code           TEXT        NOT NULL,
    client         TEXT        NOT NULL,
    niche          TEXT        NOT NULL CHECK (niche IN ('UI Motion', 'VFX / Blender 3D', 'Real Estate', 'Talking Head')),
    job            TEXT        NOT NULL,
    budget_usd     NUMERIC(10, 2),
    status         TEXT        NOT NULL DEFAULT 'g1'
                   CHECK (status IN ('g1', 'g2', 'client', 'g3', 'g4', 'building', 'g5', 'g6', 'done', 'closed')),
    package        TEXT,
    direction      TEXT,
    client_specs   JSONB       NOT NULL DEFAULT '{}'::jsonb,
    footage_path   TEXT,
    reference_path TEXT,
    closed_reason  TEXT,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at     TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE UNIQUE INDEX uniq_projects_code ON projects (code);
CREATE INDEX idx_projects_status_updated_at ON projects (status, updated_at DESC);

-- One row per report submitted at a Gate. request_changes produces attempt + 1.
CREATE TABLE gate_reports (
    id          UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    project_id  UUID        NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    gate        SMALLINT    NOT NULL CHECK (gate BETWEEN 1 AND 6),
    attempt     SMALLINT    NOT NULL CHECK (attempt >= 1),
    payload     JSONB       NOT NULL,
    decided_at  TIMESTAMPTZ,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE UNIQUE INDEX uniq_gate_reports_project_id_gate_attempt ON gate_reports (project_id, gate, attempt);

-- CEO decisions: append-only (D3-04). action is an enum, never free text (BR-03, E3).
CREATE TABLE gate_decisions (
    id           UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    report_id    UUID        NOT NULL REFERENCES gate_reports(id),
    project_id   UUID        NOT NULL REFERENCES projects(id),
    gate         SMALLINT    NOT NULL,
    action       TEXT        NOT NULL CHECK (action IN ('approve', 'select_option', 'request_changes', 'cancel')),
    option_index SMALLINT,
    note         TEXT,
    user_id      UUID        NOT NULL REFERENCES users(id),
    ip           INET,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX idx_gate_decisions_project_id_created_at ON gate_decisions (project_id, created_at);
CREATE UNIQUE INDEX uniq_gate_decisions_report_id ON gate_decisions (report_id);

-- Project log (replaces project_log.md): append-only.
CREATE TABLE project_events (
    id          BIGSERIAL PRIMARY KEY,
    project_id  UUID        NOT NULL REFERENCES projects(id),
    kind        TEXT        NOT NULL,
    actor       TEXT        NOT NULL CHECK (actor IN ('ceo', 'system', 'worker')),
    message     TEXT        NOT NULL,
    detail      JSONB       NOT NULL DEFAULT '{}'::jsonb,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX idx_project_events_project_id_id ON project_events (project_id, id);

-- Outbox: a decision and the job it opens are written in one transaction (architecture §22-23).
CREATE TABLE jobs (
    id           UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    project_id   UUID        NOT NULL REFERENCES projects(id),
    kind         TEXT        NOT NULL CHECK (kind IN ('skill_01', 'skill_02', 'skill_03', 'skill_04', 'skill_05', 'skill_06')),
    attempt      SMALLINT    NOT NULL DEFAULT 1,
    status       TEXT        NOT NULL DEFAULT 'queued' CHECK (status IN ('queued', 'running', 'done', 'failed', 'rejected')),
    payload      JSONB       NOT NULL DEFAULT '{}'::jsonb,
    error        TEXT,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    started_at   TIMESTAMPTZ,
    finished_at  TIMESTAMPTZ
);
CREATE INDEX idx_jobs_status_created_at ON jobs (status, created_at) WHERE status = 'queued';
CREATE INDEX idx_jobs_project_id ON jobs (project_id);

-- AI cost per call (QT-01 Q-01).
CREATE TABLE ai_usage (
    id          BIGSERIAL PRIMARY KEY,
    project_id  UUID          NOT NULL REFERENCES projects(id),
    job_id      UUID          REFERENCES jobs(id),
    provider    TEXT          NOT NULL,
    model       TEXT          NOT NULL,
    step        TEXT          NOT NULL,
    tokens_in   INTEGER       NOT NULL DEFAULT 0,
    tokens_out  INTEGER       NOT NULL DEFAULT 0,
    cost_usd    NUMERIC(10, 4) NOT NULL DEFAULT 0,
    created_at  TIMESTAMPTZ   NOT NULL DEFAULT NOW()
);
CREATE INDEX idx_ai_usage_project_id ON ai_usage (project_id);

-- +goose StatementBegin
CREATE FUNCTION append_only() RETURNS trigger AS $$
BEGIN
    RAISE EXCEPTION '% is append-only', TG_TABLE_NAME;
END;
$$ LANGUAGE plpgsql;
-- +goose StatementEnd
CREATE TRIGGER trg_gate_decisions_append_only BEFORE UPDATE OR DELETE ON gate_decisions
    FOR EACH ROW EXECUTE FUNCTION append_only();
CREATE TRIGGER trg_project_events_append_only BEFORE UPDATE OR DELETE ON project_events
    FOR EACH ROW EXECUTE FUNCTION append_only();

-- +goose Down
DROP TABLE ai_usage;
DROP TABLE jobs;
DROP TABLE project_events;
DROP TABLE gate_decisions;
DROP TABLE gate_reports;
DROP TABLE projects;
DROP FUNCTION append_only();
