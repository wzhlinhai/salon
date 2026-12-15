-- +goose Up
-- 在线抽样评测的裁判模型调用也记进 ai_model_calls，受每日 AI 花费上限约束并出现在用量页。
ALTER TABLE ai_model_calls DROP CONSTRAINT ai_model_calls_run_kind_check;
ALTER TABLE ai_model_calls ADD CONSTRAINT ai_model_calls_run_kind_check CHECK (run_kind IN ('chat','store','staff','digest','classifier','compaction','memory','delegate','online_eval'));

-- +goose Down
DELETE FROM ai_model_calls WHERE run_kind = 'online_eval';
ALTER TABLE ai_model_calls DROP CONSTRAINT ai_model_calls_run_kind_check;
ALTER TABLE ai_model_calls ADD CONSTRAINT ai_model_calls_run_kind_check CHECK (run_kind IN ('chat','store','staff','digest','classifier','compaction','memory','delegate'));
