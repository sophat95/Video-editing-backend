-- +goose Up
-- Skill 03 (QT-04). Style playbooks typed in by the CEO from his courses (replaces knowledge_base/style_playbook.json).
CREATE TABLE style_playbooks (
    id            UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    course        TEXT          NOT NULL CHECK (length(course) BETWEEN 1 AND 120),
    lesson        TEXT          NOT NULL DEFAULT '',
    niche         TEXT          CHECK (niche IN ('UI Motion', 'VFX / Blender 3D', 'Real Estate', 'Talking Head')),
    bpm           SMALLINT      CHECK (bpm BETWEEN 40 AND 220),
    cuts_per_min  NUMERIC(5, 1) CHECK (cuts_per_min > 0 AND cuts_per_min <= 300),
    flow          TEXT          NOT NULL DEFAULT 'speed_edit' CHECK (flow IN ('speed_edit', 'master_craft')),
    fonts         TEXT          NOT NULL DEFAULT '',
    software      TEXT          NOT NULL DEFAULT '',
    lut           TEXT          NOT NULL DEFAULT '',
    notes         TEXT          NOT NULL DEFAULT '',
    created_at    TIMESTAMPTZ   NOT NULL DEFAULT NOW(),
    updated_at    TIMESTAMPTZ   NOT NULL DEFAULT NOW()
);
CREATE UNIQUE INDEX uniq_style_playbooks_course_lesson ON style_playbooks (course, lesson);

-- A Skill job can now wait for the editing-PC agent (waiting) and then for the AI step run outside the job
-- transaction (ai), before it comes back to the queue to present its Gate.
ALTER TABLE jobs DROP CONSTRAINT jobs_status_check;
ALTER TABLE jobs ADD CONSTRAINT jobs_status_check CHECK (status IN ('queued', 'running', 'waiting', 'ai', 'done', 'failed', 'rejected'));
CREATE INDEX idx_jobs_status_ai ON jobs (created_at) WHERE status = 'ai';

ALTER TABLE agent_jobs DROP CONSTRAINT agent_jobs_kind_check;
ALTER TABLE agent_jobs ADD CONSTRAINT agent_jobs_kind_check CHECK (kind IN ('test_upload', 'write_file', 'project_init', 'analyze_reference'));

-- +goose Down
ALTER TABLE agent_jobs DROP CONSTRAINT agent_jobs_kind_check;
ALTER TABLE agent_jobs ADD CONSTRAINT agent_jobs_kind_check CHECK (kind IN ('test_upload', 'write_file', 'project_init'));
DROP INDEX idx_jobs_status_ai;
ALTER TABLE jobs DROP CONSTRAINT jobs_status_check;
ALTER TABLE jobs ADD CONSTRAINT jobs_status_check CHECK (status IN ('queued', 'running', 'done', 'failed', 'rejected'));
DROP TABLE style_playbooks;
