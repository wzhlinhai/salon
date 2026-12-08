-- +goose Up
ALTER TABLE ai_memory_files DROP CONSTRAINT ai_memory_files_path_check;
ALTER TABLE ai_memory_files ADD CONSTRAINT ai_memory_files_path_check CHECK (
    path IN ('instructions.md', 'core.md', 'index.md', 'reported.md')
 OR path ~ '^(notes|progress|topics)/[a-z0-9][a-z0-9_-]{0,63}\.md$'
);

-- +goose Down
DELETE FROM ai_memory_versions WHERE path = 'core.md';
DELETE FROM ai_memory_files WHERE path = 'core.md';
ALTER TABLE ai_memory_files DROP CONSTRAINT ai_memory_files_path_check;
ALTER TABLE ai_memory_files ADD CONSTRAINT ai_memory_files_path_check CHECK (
    path IN ('instructions.md', 'index.md', 'reported.md')
 OR path ~ '^(notes|progress|topics)/[a-z0-9][a-z0-9_-]{0,63}\.md$'
);
