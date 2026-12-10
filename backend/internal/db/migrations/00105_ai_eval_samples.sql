-- +goose Up
-- 从线上记录抽样出来的待审评测用例（工单 #637）：每个营业日结束后，从当天有料的员工对话轮次和运行会话里抽几条，
-- 经外发同一条去标识（ai.Deidentify）后存在这里，不自动进评测集；开发流程里的审核子代理读导出的 jsonl，回写原因、期望和状态，
-- 标好的由命令行（aieval samples ingest）追加进评测用例文件。表里只有去标识后的文字（顾客姓名、员工姓名换成代号，手机号打码），没有业务数据的引用。
-- source_kind：chat_turn 是员工对话的一轮调用过程（ai_chat_traces），run 是运行会话（ai_sessions）；source_id 是它们的编号，
-- 同一来源在同一门店只抽一次。signal：tool_error 工具报错、draft_rejected 草稿被拒、staff_words 员工本人说了话（是不是纠正由审核判断）。
-- reason：tool_design 工具设计、prompt 提示词、rule_too_strict 评测规则太死、model_capability 模型能力不够，审核前为空。
-- status：pending 待审、ask_owner 待问店主、ingested 已入库、dropped 不收。owner_check：店主过目时子代理的判断对不对（agree、disagree），用来统计两者不一致的条数。
CREATE TABLE ai_eval_samples (
 tenant_id uuid NOT NULL,
 store_id uuid NOT NULL,
 id uuid PRIMARY KEY DEFAULT uuidv7(),
 source_kind text NOT NULL CHECK (source_kind IN ('chat_turn', 'run')),
 source_id uuid NOT NULL,
 signal text NOT NULL CHECK (signal IN ('tool_error', 'draft_rejected', 'staff_words')),
 sampled_on date NOT NULL,
 question text NOT NULL,
 role text CHECK (role IS NULL OR role IN ('owner', 'manager', 'stylist', 'assistant')),
 actual_calls jsonb NOT NULL DEFAULT '[]',
 actual_answer text NOT NULL DEFAULT '',
 review_question text,
 expected_calls jsonb NOT NULL DEFAULT '[]',
 expected_answer text NOT NULL DEFAULT '',
 answer_contains jsonb NOT NULL DEFAULT '[]',
 reason text CHECK (reason IS NULL OR reason IN ('tool_design', 'prompt', 'rule_too_strict', 'model_capability')),
 status text NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'ask_owner', 'ingested', 'dropped')),
 review_note text NOT NULL DEFAULT '',
 owner_check text CHECK (owner_check IS NULL OR owner_check IN ('agree', 'disagree')),
 ingested_case_id text,
 created_at timestamptz NOT NULL,
 reviewed_at timestamptz,
 UNIQUE (tenant_id, id),
 UNIQUE (store_id, source_kind, source_id),
 FOREIGN KEY (tenant_id, store_id) REFERENCES stores (tenant_id, id)
);
CREATE INDEX ai_eval_samples_status ON ai_eval_samples (store_id, status, sampled_on);
ALTER TABLE ai_eval_samples ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON ai_eval_samples
 USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)
 WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid);
GRANT SELECT, INSERT ON ai_eval_samples TO salon_app;
GRANT UPDATE (role, review_question, expected_calls, expected_answer, answer_contains, reason, status, review_note, owner_check, ingested_case_id, reviewed_at) ON ai_eval_samples TO salon_app;

-- 已抽样过的营业日：抽样每小时随告警检查跑一次，这张表让一个营业日只抽一次（当天没有有料记录也记，不再重复扫）。
CREATE TABLE ai_eval_sample_days (
 tenant_id uuid NOT NULL,
 store_id uuid NOT NULL,
 day date NOT NULL,
 PRIMARY KEY (store_id, day),
 FOREIGN KEY (tenant_id, store_id) REFERENCES stores (tenant_id, id)
);
ALTER TABLE ai_eval_sample_days ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON ai_eval_sample_days
 USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)
 WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid);
GRANT SELECT, INSERT ON ai_eval_sample_days TO salon_app;

-- +goose Down
DROP TABLE ai_eval_sample_days;
DROP TABLE ai_eval_samples;
