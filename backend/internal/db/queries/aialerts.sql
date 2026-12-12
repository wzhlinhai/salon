-- AI 关键指标告警（工单 #638）：下面都是只读的聚合查询，按门店算；告警状态是唯一会写的表。

-- name: ListAlertStates :many
SELECT * FROM ai_alert_states WHERE store_id = sqlc.arg(store_id) ORDER BY metric;

-- name: InsertAlertState :exec
INSERT INTO ai_alert_states (tenant_id, store_id, metric, active, episode, changed_at)
VALUES (sqlc.arg(tenant_id), sqlc.arg(store_id), sqlc.arg(metric), true, 1, sqlc.arg(changed_at));

-- name: SetAlertState :exec
UPDATE ai_alert_states SET active = sqlc.arg(active), episode = sqlc.arg(episode), changed_at = sqlc.arg(changed_at)
WHERE id = sqlc.arg(id) AND store_id = sqlc.arg(store_id);

-- name: AlertToolCalls :many
-- 时间段内每个工具被调用的次数和其中失败的次数：门店运行、员工运行的会话（按最近更新时间算）和员工对话的调用过程（按存的时间算），
-- 失败看工具结果消息的 failed 标记（只给运行记录看的那个）。会话里的旧调用随会话被更新带进来，所以是「这段时间动过的运行」的口径。
-- 同一次调用按 (所属, call_id) 只算一次：调用过程一行存的是整段对话历史加本轮（历史每轮重复带上），
-- 所以对话的调用按对话算、且只取没在这条对话更早的调用过程里出现过的，即本轮新增的调用。
WITH sess AS (
  SELECT s.id, s.messages FROM ai_sessions s
  WHERE s.store_id = sqlc.arg(store_id) AND s.subject_kind IS DISTINCT FROM 'ai_conversation' AND s.subject_kind IS DISTINCT FROM 'ai_alert_check'
    AND s.updated_at >= sqlc.arg(since)::timestamptz AND s.updated_at < sqlc.arg(until)::timestamptz
),
trc AS (
  SELECT t.id, t.store_id, t.conversation_id, t.created_at, t.messages FROM ai_chat_traces t
  WHERE t.store_id = sqlc.arg(store_id) AND t.created_at >= sqlc.arg(since)::timestamptz AND t.created_at < sqlc.arg(until)::timestamptz
),
calls_raw AS (
  SELECT s.id AS owner_id, c ->> 'id' AS call_id, c ->> 'name' AS tool
  FROM sess s CROSS JOIN LATERAL jsonb_path_query(s.messages, '$[*] ? (@.role == "assistant").tool_calls[*]') AS c
  UNION ALL
  SELECT t.conversation_id, c ->> 'id', c ->> 'name'
  FROM trc t CROSS JOIN LATERAL jsonb_path_query(t.messages, '$[*] ? (@.role == "assistant").tool_calls[*]') AS c
  WHERE NOT EXISTS (
    SELECT 1 FROM ai_chat_traces e
    WHERE e.store_id = t.store_id AND e.conversation_id = t.conversation_id AND (e.created_at, e.id) < (t.created_at, t.id)
      AND e.messages @> jsonb_build_array(jsonb_build_object('tool_calls', jsonb_build_array(jsonb_build_object('id', c ->> 'id')))))
),
calls AS (
  SELECT DISTINCT owner_id, call_id, tool FROM calls_raw WHERE tool IS NOT NULL
),
failed AS (
  SELECT DISTINCT s.id AS owner_id, f #>> '{}' AS call_id
  FROM sess s CROSS JOIN LATERAL jsonb_path_query(s.messages, '$[*] ? (@.role == "tool" && @.failed == true).tool_call_id') AS f
  UNION
  SELECT t.conversation_id, f #>> '{}'
  FROM trc t CROSS JOIN LATERAL jsonb_path_query(t.messages, '$[*] ? (@.role == "tool" && @.failed == true).tool_call_id') AS f
)
SELECT calls.tool::text AS tool, count(*)::bigint AS calls, count(failed.call_id)::bigint AS failures
FROM calls LEFT JOIN failed ON failed.owner_id = calls.owner_id AND failed.call_id = calls.call_id
GROUP BY calls.tool
ORDER BY calls.tool;

-- name: AlertFailedEvents :one
-- 创建在 since 之后、现在是 failed 的收件箱事件个数；告警检查自己的事件（periodic_key = 'ai_alert_check'）不算，免得检查失败又被它自己报。
SELECT count(*)::bigint FROM ai_inbox_events
WHERE store_id = sqlc.arg(store_id) AND status = 'failed' AND created_at >= sqlc.arg(since)::timestamptz
  AND NOT (kind = 'periodic_due' AND payload ->> 'periodic_key' = 'ai_alert_check');

-- name: AlertRetryingEvents :one
-- 已经尝试过至少 min_attempts 次、还在排队等重试的事件个数。
SELECT count(*)::bigint FROM ai_inbox_events
WHERE store_id = sqlc.arg(store_id) AND status = 'pending' AND attempts >= sqlc.arg(min_attempts)::int;

-- name: AlertDraftCounts :one
-- 时间段内起草的草稿数和被人拒绝的草稿数；AI 自己撤回的（reject_by_ai）两个都不算。
SELECT count(*) FILTER (WHERE NOT reject_by_ai)::bigint AS drafted,
       count(*) FILTER (WHERE status = 'rejected' AND NOT reject_by_ai)::bigint AS rejected
FROM ai_drafts
WHERE store_id = sqlc.arg(store_id) AND created_at >= sqlc.arg(since)::timestamptz AND created_at < sqlc.arg(until)::timestamptz;

-- name: AlertChatLatency :one
-- 员工对话成功回答的总耗时中位数：[recent_from, until) 是近期，[base_from, recent_from) 是对照；各自的回答数一起返回。
SELECT count(*) FILTER (WHERE started_at >= sqlc.arg(recent_from)::timestamptz)::bigint AS recent_turns,
       COALESCE(percentile_cont(0.5) WITHIN GROUP (ORDER BY total_ms) FILTER (WHERE started_at >= sqlc.arg(recent_from)::timestamptz), 0)::float8 AS recent_median_ms,
       count(*) FILTER (WHERE started_at < sqlc.arg(recent_from)::timestamptz)::bigint AS base_turns,
       COALESCE(percentile_cont(0.5) WITHIN GROUP (ORDER BY total_ms) FILTER (WHERE started_at < sqlc.arg(recent_from)::timestamptz), 0)::float8 AS base_median_ms
FROM ai_chat_turns
WHERE store_id = sqlc.arg(store_id) AND ok AND started_at >= sqlc.arg(base_from)::timestamptz AND started_at < sqlc.arg(until)::timestamptz;

-- name: AlertMemoryNightlyBehind :one
-- 夜间整理连续 min_skips 晚以上没整理完的收件箱数（工单 #646、#635）：只数门店收件箱和仍在职、仍属本店的员工收件箱，
-- 离职或调走的员工收件箱夜间定时器已撤掉、晚数不会再清零，不能一直算告警。
SELECT count(*)::bigint FROM ai_inboxes i
LEFT JOIN staff s ON s.tenant_id = i.tenant_id AND s.id = i.staff_id
WHERE i.store_id = sqlc.arg(store_id) AND i.memory_nightly_skips >= sqlc.arg(min_skips)::int
  AND (i.staff_id IS NULL OR (s.active AND s.store_id = i.store_id));
