-- +goose Up
-- AI 长期记忆（工单 #446）：每份记忆文件记种类、来源和耐久度。
-- kind：notes/ 下是员工偏好 preference、员工纠正 correction、门店做法 practice；progress/ 下固定是进行中的事 progress；
-- instructions.md、index.md、reported.md 没有种类（空）。
-- source：chat 是运行里模型用 memory_write 写的，manual 是人在后台写的，auto 是自动提取写的。
-- durable：true 永久；false 临时，整理时可以清掉。progress/ 下固定为 false。
-- 模型调用记录多一种 run_kind：记忆（提取、召回、整理）。
ALTER TABLE ai_memory_files ADD COLUMN kind text;
ALTER TABLE ai_memory_files ADD COLUMN source text NOT NULL DEFAULT 'chat';
ALTER TABLE ai_memory_files ADD COLUMN durable boolean NOT NULL DEFAULT true;

UPDATE ai_memory_files SET kind = 'practice' WHERE path LIKE 'notes/%';
UPDATE ai_memory_files SET kind = 'progress', durable = false WHERE path LIKE 'progress/%';
UPDATE ai_memory_files SET source = 'manual' WHERE path = 'instructions.md';

ALTER TABLE ai_memory_files ADD CONSTRAINT ai_memory_files_source_check CHECK (source IN ('chat','manual','auto'));
ALTER TABLE ai_memory_files ADD CONSTRAINT ai_memory_files_kind_check CHECK (
    (path LIKE 'notes/%' AND kind IS NOT NULL AND kind IN ('preference','correction','practice'))
 OR (path LIKE 'progress/%' AND kind IS NOT DISTINCT FROM 'progress' AND NOT durable)
 OR (path NOT LIKE 'notes/%' AND path NOT LIKE 'progress/%' AND kind IS NULL));
GRANT UPDATE (kind, source, durable) ON ai_memory_files TO salon_app;

ALTER TABLE ai_model_calls DROP CONSTRAINT ai_model_calls_run_kind_check;
ALTER TABLE ai_model_calls ADD CONSTRAINT ai_model_calls_run_kind_check CHECK (run_kind IN ('chat','store','staff','digest','classifier','compaction','memory'));

-- +goose Down
DELETE FROM ai_model_calls WHERE run_kind = 'memory';
ALTER TABLE ai_model_calls DROP CONSTRAINT ai_model_calls_run_kind_check;
ALTER TABLE ai_model_calls ADD CONSTRAINT ai_model_calls_run_kind_check CHECK (run_kind IN ('chat','store','staff','digest','classifier','compaction'));

ALTER TABLE ai_memory_files DROP CONSTRAINT ai_memory_files_kind_check;
ALTER TABLE ai_memory_files DROP CONSTRAINT ai_memory_files_source_check;
ALTER TABLE ai_memory_files DROP COLUMN durable;
ALTER TABLE ai_memory_files DROP COLUMN source;
ALTER TABLE ai_memory_files DROP COLUMN kind;
