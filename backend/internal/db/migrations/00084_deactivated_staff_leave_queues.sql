-- +goose Up
-- 停用员工现在同事务移出轮牌队列成员（工单 #268）；清掉此前已停用员工留下的成员行。
-- 只删 rotation_members：rotation_turns 和 rotation_events 是历史记录，保持不变。
DELETE FROM rotation_members m
USING staff s
WHERE s.tenant_id = m.tenant_id AND s.id = m.staff_id AND NOT s.active;

-- +goose Down
-- 删除的成员行无法还原；停用员工本来就不该留在队列里，回退不需要做什么。
SELECT 1;
