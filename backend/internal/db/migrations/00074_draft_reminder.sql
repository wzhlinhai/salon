-- +goose Up
-- 待处理（工单 #424）：员工收件箱运行因为一条 AI 提醒起草的草稿，记下这条提醒（话题父条）。
-- 外键同租户同店；ai_outbox 的行只撤回、从不删除（应用角色没有 DELETE 权限），所以照 parent_id、digest_id 的风格用默认的 NO ACTION，不加 ON DELETE。
-- 指向的是话题父条（parent_id 为空）由写入处保证，测试守着，不另加触发器。
ALTER TABLE ai_drafts ADD COLUMN reminder_id uuid;
ALTER TABLE ai_drafts
 ADD CONSTRAINT ai_drafts_reminder_fkey FOREIGN KEY (tenant_id, store_id, reminder_id)
 REFERENCES ai_outbox (tenant_id, store_id, id);
CREATE INDEX ai_drafts_reminder ON ai_drafts (store_id, reminder_id) WHERE reminder_id IS NOT NULL;
-- 运行结束时才补写，所以只开放这一列的更新。
GRANT UPDATE (reminder_id) ON ai_drafts TO salon_app;

-- +goose Down
REVOKE UPDATE (reminder_id) ON ai_drafts FROM salon_app;
DROP INDEX ai_drafts_reminder;
ALTER TABLE ai_drafts DROP CONSTRAINT ai_drafts_reminder_fkey;
ALTER TABLE ai_drafts DROP COLUMN reminder_id;
