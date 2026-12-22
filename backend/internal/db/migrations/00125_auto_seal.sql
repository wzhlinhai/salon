-- +goose Up
-- 自动封账由系统执行，没有员工操作者；actor_id 为空表示系统自动封账。撤销封账仍必须有人。
ALTER TABLE closing_events ALTER COLUMN actor_id DROP NOT NULL;
ALTER TABLE closing_events ADD CONSTRAINT closing_events_unseal_actor_check
    CHECK (kind <> 'unseal' OR actor_id IS NOT NULL);

-- +goose Down
ALTER TABLE closing_events DROP CONSTRAINT closing_events_unseal_actor_check;
ALTER TABLE closing_events ALTER COLUMN actor_id SET NOT NULL;
