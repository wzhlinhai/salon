-- name: ListNightlyMemoryCandidates :many
-- 夜间整理要核对的笔记（工单 #600）：窗口内由某一轮运行写出的、非人手写的 notes/ 笔记；written_event_id 为空的（人写、整理写、恢复）不核对。
SELECT path, content, kind, source, durable, updated_at, written_event_id
FROM ai_memory_files
WHERE inbox_id = sqlc.arg(inbox_id) AND path LIKE 'notes/%' AND source <> 'manual' AND written_event_id IS NOT NULL
  AND updated_at >= sqlc.arg(from_at) AND updated_at < sqlc.arg(to_at)
ORDER BY path;

-- name: GetStaffChatTraceByRun :one
-- 员工收件箱的对话里、由 run_id 这一轮写下的调用过程；对话必须属于这位员工，别人的对话读不到。
SELECT t.messages
FROM ai_chat_traces t
JOIN ai_conversations c ON c.tenant_id = t.tenant_id AND c.store_id = t.store_id AND c.id = t.conversation_id
WHERE t.store_id = sqlc.arg(store_id) AND c.staff_id = sqlc.arg(staff_id) AND t.run_id = sqlc.arg(run_id)
ORDER BY t.created_at DESC, t.id DESC
LIMIT 1;

-- name: GetInboxEventSessionMessages :one
-- 本收件箱里某个事件所在运行会话的消息（门店、员工运行的调用过程）；事件必须属于这个收件箱。
SELECT s.messages
FROM ai_inbox_events e
JOIN ai_sessions s ON s.tenant_id = e.tenant_id AND s.store_id = e.store_id AND s.id = e.session_id
WHERE e.store_id = sqlc.arg(store_id) AND e.inbox_id = sqlc.arg(inbox_id) AND e.id = sqlc.arg(event_id)
  AND s.inbox_id = sqlc.arg(inbox_id);

-- name: SetMemoryNightlyProgress :exec
-- 夜间整理处理到的时间只往后推；水位线之后已处理的条目和连续超限的晚数照这次写（工单 #646）。
UPDATE ai_inboxes SET memory_consolidated_until = GREATEST(COALESCE(memory_consolidated_until, sqlc.arg(until)), sqlc.arg(until)),
  memory_consolidated_done = COALESCE(sqlc.arg(done)::text[], '{}'), memory_nightly_skips = sqlc.arg(skips)
WHERE id = sqlc.arg(inbox_id) AND store_id = sqlc.arg(store_id);

-- name: ListNightlyChatTraces :many
-- 夜间提炼要读的当天员工对话记录（工单 #604）：这位员工的对话在窗口内每一轮的调用过程；对话必须属于这位员工，别人的读不到。
SELECT t.id, t.created_at, t.messages
FROM ai_chat_traces t
JOIN ai_conversations c ON c.tenant_id = t.tenant_id AND c.store_id = t.store_id AND c.id = t.conversation_id
WHERE t.store_id = sqlc.arg(store_id) AND c.staff_id = sqlc.arg(staff_id)
  AND t.created_at >= sqlc.arg(from_at) AND t.created_at < sqlc.arg(to_at)
ORDER BY t.created_at, t.id;

-- name: ListNightlyRunSessions :many
-- 夜间提炼要读的当天运行记录（工单 #604）：本收件箱在窗口内更新过的运行会话（会话消息只增不减，run_ends 是窗口内每次运行的结束时刻、从早到晚，
-- 调用方据此只取窗口内的尾部，并跳过前几晚已经处理过的运行）；夜间整理自己的运行（会话里有 memory_nightly 周期事件）和 AI 告警检查的运行（ai_alert_check）不算。
SELECT s.id, s.updated_at, s.messages,
  COALESCE((SELECT array_agg(r.ended_at ORDER BY r.ended_at) FROM ai_run_ends r
   WHERE r.tenant_id = s.tenant_id AND r.store_id = s.store_id AND r.session_id = s.id
     AND r.ended_at >= sqlc.arg(from_at) AND r.ended_at < sqlc.arg(to_at)), '{}')::timestamptz[] AS run_ends
FROM ai_sessions s
WHERE s.store_id = sqlc.arg(store_id) AND s.inbox_id = sqlc.arg(inbox_id)
  AND s.updated_at >= sqlc.arg(from_at) AND s.updated_at < sqlc.arg(to_at)
  AND NOT EXISTS (
    SELECT 1 FROM ai_inbox_events e
    WHERE e.tenant_id = s.tenant_id AND e.store_id = s.store_id AND e.session_id = s.id
      AND e.kind = 'periodic_due' AND e.payload ->> 'periodic_key' IN ('memory_nightly', 'ai_alert_check')
  )
ORDER BY s.updated_at, s.id;

-- name: AggregateNightlyRevisitFeedback :many
-- 夜间业务反馈聚合（零隐私）：按回访原因、状态和反应类别汇总窗口内已处理的回访条数；
-- 员工收件箱按本人过滤，门店收件箱传 NULL 汇总全店；不返回顾客编号、姓名、手机号或话术正文。
SELECT
  reason,
  status,
  COALESCE(reaction, CASE WHEN status = 'done' THEN 'handled' ELSE 'skipped' END)::text AS reaction_bucket,
  count(*)::bigint AS total
FROM ai_revisits
WHERE store_id = sqlc.arg(store_id)
  AND (sqlc.narg(staff_id)::uuid IS NULL OR staff_id = sqlc.narg(staff_id))
  AND handled_at IS NOT NULL
  AND handled_at >= sqlc.arg(from_at) AND handled_at < sqlc.arg(to_at)
GROUP BY reason, status, reaction_bucket
ORDER BY reason, status, reaction_bucket;

-- name: AggregateNightlyDraftFeedback :many
-- 夜间业务反馈聚合（零隐私）：按操作名、决定状态、是否被员工改过参数以及归类后的拒绝原因类别汇总草稿结果；
-- 绝不返回 reject_reason 原文、utterance 或 params，杜绝顾客姓名和手机号进入夜间记忆。
SELECT
  operation,
  status,
  (params IS DISTINCT FROM original_params)::boolean AS edited,
  CASE
    WHEN status <> 'rejected' THEN ''
    WHEN COALESCE(trim(reject_reason), '') = '' THEN 'unspecified'
    WHEN reject_reason ~ '(价格|金额|算错|贵|便宜|折扣|抹零)' THEN 'price_or_amount'
    WHEN reject_reason ~ '(时间|日期|冲突|改期|约满|排班)' THEN 'schedule_or_time'
    WHEN reject_reason ~ '(人|顾客|错人|发型师|员工|岗位)' THEN 'person_mismatch'
    WHEN reject_reason ~ '(重复|已有|多开|已经)' THEN 'duplicate'
    WHEN reject_reason ~ '(取消|不用|不需要|不做|听错|误解)' THEN 'not_needed_or_misunderstood'
    WHEN reject_reason ~ '(权限|规则|不允许|超限|封账)' THEN 'policy_or_permission'
    ELSE 'other'
  END::text AS reason_category,
  count(*)::bigint AS total
FROM ai_drafts
WHERE store_id = sqlc.arg(store_id)
  AND (sqlc.narg(staff_id)::uuid IS NULL OR initiator = sqlc.narg(staff_id))
  AND status IN ('confirmed', 'rejected')
  AND decided_at IS NOT NULL
  AND decided_at >= sqlc.arg(from_at) AND decided_at < sqlc.arg(to_at)
GROUP BY operation, status, edited, reason_category
ORDER BY operation, status, edited, reason_category;
