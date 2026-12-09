-- name: InsertAIChatTrace :exec
-- 员工对话一次运行的模型消息序列（工单 #597），只给排查用。
INSERT INTO ai_chat_traces (tenant_id, store_id, conversation_id, run_id, ok, error, messages, created_at)
VALUES (sqlc.arg(tenant_id), sqlc.arg(store_id), sqlc.arg(conversation_id), sqlc.arg(run_id), sqlc.arg(ok), sqlc.narg(error), sqlc.arg(messages), sqlc.arg(created_at));

-- name: DeleteAIChatTracesBefore :execrows
DELETE FROM ai_chat_traces WHERE store_id = sqlc.arg(store_id) AND created_at < sqlc.arg(before);

-- name: GetAIConversationForTrace :one
-- 调用过程看的那段对话：staff_id 给了就只取这位员工的（员工看自己的），不给就取本店任何员工的（老板）。
SELECT id, staff_id FROM ai_conversations
WHERE store_id = sqlc.arg(store_id) AND id = sqlc.arg(id) AND (sqlc.narg(staff_id)::uuid IS NULL OR staff_id = sqlc.narg(staff_id)::uuid);

-- name: ListAIChatTurnTraces :many
-- 一段对话的各轮：延迟记录（ai_chat_turns，不清）和调用过程（ai_chat_traces，7 天后清）按开始时刻对上，
-- 两边都保留任意一边（延迟记录没存上的轮只有调用过程；调用过程被清的轮只有延迟记录，也就是已过期）。
-- 没有延迟记录的轮 total_ms 和 model_calls 是 -1，first_reply_ms 为空。
-- 轮的编号：调用过程在就是它的编号，被清了是延迟记录的编号。
SELECT COALESCE(t.id, u.id)::uuid AS id,
       COALESCE(t.created_at, u.started_at)::timestamptz AS started_at,
       (t.id IS NULL)::boolean AS expired,
       COALESCE(t.ok, u.ok)::boolean AS ok,
       t.error AS error,
       COALESCE(u.total_ms, -1)::integer AS total_ms,
       u.first_reply_ms AS first_reply_ms,
       COALESCE(u.model_calls, -1)::integer AS model_calls,
       t.messages AS messages
FROM (SELECT * FROM ai_chat_traces WHERE ai_chat_traces.store_id = sqlc.arg(store_id) AND ai_chat_traces.conversation_id = sqlc.arg(conversation_id)) t
FULL JOIN (SELECT * FROM ai_chat_turns WHERE ai_chat_turns.store_id = sqlc.arg(store_id) AND ai_chat_turns.conversation_id = sqlc.arg(conversation_id)) u
  ON u.started_at = t.created_at
ORDER BY 2, 1;

-- name: GetAIChatTrace :one
SELECT * FROM ai_chat_traces WHERE store_id = sqlc.arg(store_id) AND conversation_id = sqlc.arg(conversation_id) AND id = sqlc.arg(id);

-- name: GetAIChatTurn :one
SELECT * FROM ai_chat_turns WHERE store_id = sqlc.arg(store_id) AND conversation_id = sqlc.arg(conversation_id) AND id = sqlc.arg(id);

-- name: GetAIChatTurnAt :one
-- 调用过程对应的延迟记录：两边都用这一轮的业务时刻作开始时刻。
SELECT * FROM ai_chat_turns WHERE store_id = sqlc.arg(store_id) AND conversation_id = sqlc.arg(conversation_id) AND started_at = sqlc.arg(started_at)
ORDER BY id LIMIT 1;
