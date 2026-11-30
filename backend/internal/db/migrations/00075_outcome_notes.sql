-- +goose Up
-- 门店 AI 决策记下结果（工单 #421）：回访记顾客反应，交办记处理说明。只记，不分析。
-- 反应取值：booked 约了、no_answer 没接、not_needed 不需要、already_booked 已经约过。
-- 老的已回访行 reaction 为空，不回填、不加 NOT NULL；「标已回访必须选反应」由 mark_revisit 把关。
ALTER TABLE ai_revisits ADD COLUMN reaction text;
ALTER TABLE ai_revisits
 ADD CONSTRAINT ai_revisits_reaction_values CHECK (reaction IS NULL OR reaction IN ('booked','no_answer','not_needed','already_booked')),
 ADD CONSTRAINT ai_revisits_reaction_done CHECK (reaction IS NULL OR status = 'done');
GRANT UPDATE (reaction) ON ai_revisits TO salon_app;

-- 交办说明：员工处理交办时留的一句「最后怎么处理的」，只存在本表，不进收件箱事件（ADR-0015）。
ALTER TABLE ai_requests ADD COLUMN note text CHECK (note IS NULL OR char_length(note) BETWEEN 1 AND 200);
GRANT UPDATE (note) ON ai_requests TO salon_app;

-- +goose Down
REVOKE UPDATE (note) ON ai_requests FROM salon_app;
ALTER TABLE ai_requests DROP COLUMN note;
REVOKE UPDATE (reaction) ON ai_revisits FROM salon_app;
ALTER TABLE ai_revisits DROP CONSTRAINT ai_revisits_reaction_done;
ALTER TABLE ai_revisits DROP CONSTRAINT ai_revisits_reaction_values;
ALTER TABLE ai_revisits DROP COLUMN reaction;
