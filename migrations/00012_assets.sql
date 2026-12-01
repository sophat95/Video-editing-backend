-- +goose Up
-- Skill 04 (QT-05): the editing-PC agent indexes the 4TB library into its own SQLite (index_library) and gathers
-- music / SFX / templates / AEscripts into the project's 02_assets (gather_assets). The library never leaves the PC.
ALTER TABLE agent_jobs DROP CONSTRAINT agent_jobs_kind_check;
ALTER TABLE agent_jobs ADD CONSTRAINT agent_jobs_kind_check CHECK (kind IN ('test_upload', 'write_file', 'project_init', 'analyze_reference',
    'index_library', 'gather_assets'));

-- +goose Down
DELETE FROM agent_jobs WHERE kind IN ('index_library', 'gather_assets');
ALTER TABLE agent_jobs DROP CONSTRAINT agent_jobs_kind_check;
ALTER TABLE agent_jobs ADD CONSTRAINT agent_jobs_kind_check CHECK (kind IN ('test_upload', 'write_file', 'project_init', 'analyze_reference'));
