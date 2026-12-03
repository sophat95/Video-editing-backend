-- +goose Up
-- Skill 05 (QT-06): the editing-PC agent builds 80% of the project (Auto-Editor, After Effects, Blender, thumbnails).
ALTER TABLE agent_jobs DROP CONSTRAINT agent_jobs_kind_check;
ALTER TABLE agent_jobs ADD CONSTRAINT agent_jobs_kind_check CHECK (kind IN ('test_upload', 'write_file', 'project_init', 'analyze_reference',
    'index_library', 'gather_assets', 'build_project'));

-- +goose Down
DELETE FROM agent_jobs WHERE kind = 'build_project';
ALTER TABLE agent_jobs DROP CONSTRAINT agent_jobs_kind_check;
ALTER TABLE agent_jobs ADD CONSTRAINT agent_jobs_kind_check CHECK (kind IN ('test_upload', 'write_file', 'project_init', 'analyze_reference',
    'index_library', 'gather_assets'));
