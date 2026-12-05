-- +goose Up
-- Skill 06 (QT-07): the editing-PC agent finds the Master in 04_exports, runs QC with FFmpeg and cuts the 15 s demo.
ALTER TABLE agent_jobs DROP CONSTRAINT agent_jobs_kind_check;
ALTER TABLE agent_jobs ADD CONSTRAINT agent_jobs_kind_check CHECK (kind IN ('test_upload', 'write_file', 'project_init', 'analyze_reference',
    'index_library', 'gather_assets', 'build_project', 'qc_master'));

-- "Cần làm hôm nay" (QT-07 BR-05, Q-02 default): the follow-up the CEO sends by hand 48 h after delivery.
CREATE TABLE reminders (
    id          UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    project_id  UUID        NOT NULL REFERENCES projects(id),
    kind        TEXT        NOT NULL CHECK (kind IN ('follow_up_48h')),
    text        TEXT        NOT NULL,
    due_at      TIMESTAMPTZ NOT NULL,
    done_at     TIMESTAMPTZ,
    done_by     UUID REFERENCES users(id),
    created_at  TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE UNIQUE INDEX uniq_reminders_project_id_kind ON reminders (project_id, kind);
CREATE INDEX idx_reminders_due_at ON reminders (due_at) WHERE done_at IS NULL;

-- +goose Down
DROP TABLE reminders;
DELETE FROM agent_jobs WHERE kind = 'qc_master';
ALTER TABLE agent_jobs DROP CONSTRAINT agent_jobs_kind_check;
ALTER TABLE agent_jobs ADD CONSTRAINT agent_jobs_kind_check CHECK (kind IN ('test_upload', 'write_file', 'project_init', 'analyze_reference',
    'index_library', 'gather_assets', 'build_project'));
