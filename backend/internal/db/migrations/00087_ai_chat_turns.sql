-- +goose Up
-- 员工对话每次提问的延迟（工单 #246）：一行是一次对话运行（一次 Ask）。
-- conversation_id 只是标识，不设外键：员工删除对话后，延迟数据照样保留。
-- 只存标识、时间和数字，不存对话内容、顾客姓名或手机号。
-- started_at 是运行的业务时刻（和 ai_model_calls.called_at 同源），报表按它归营业日；
-- first_reply_ms 是从运行开始到第一段回复文字交出的毫秒数（模型不流式时等于 total_ms），没有回复（失败）时为空；
-- total_ms 是整次运行的真实耗时；model_calls 是这次运行里记下的模型调用次数（含压缩、delegate 等）。
CREATE TABLE ai_chat_turns (
 tenant_id uuid NOT NULL,
 store_id uuid NOT NULL,
 id uuid PRIMARY KEY DEFAULT uuidv7(),
 conversation_id uuid NOT NULL,
 started_at timestamptz NOT NULL,
 first_reply_ms integer CHECK (first_reply_ms >= 0),
 total_ms integer NOT NULL CHECK (total_ms >= 0),
 model_calls integer NOT NULL CHECK (model_calls >= 0),
 ok boolean NOT NULL,
 UNIQUE (tenant_id, id),
 FOREIGN KEY (tenant_id, store_id) REFERENCES stores (tenant_id, id)
);
CREATE INDEX ai_chat_turns_store_started ON ai_chat_turns (store_id, started_at);
ALTER TABLE ai_chat_turns ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON ai_chat_turns
 USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)
 WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid);
GRANT SELECT, INSERT ON ai_chat_turns TO salon_app;

-- +goose Down
DROP TABLE ai_chat_turns;
