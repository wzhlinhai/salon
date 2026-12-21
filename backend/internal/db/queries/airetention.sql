-- name: DeleteAIChatTracesBatch :execrows
DELETE FROM ai_chat_traces
WHERE id IN (
  SELECT t.id FROM ai_chat_traces t
  WHERE t.store_id = sqlc.arg(store_id) AND t.created_at < sqlc.arg(before)
  LIMIT sqlc.arg(row_limit)
);

-- name: DeleteAIToolCallsBatch :execrows
DELETE FROM ai_tool_calls
WHERE id IN (
  SELECT t.id FROM ai_tool_calls t
  WHERE t.store_id = sqlc.arg(store_id) AND t.called_at < sqlc.arg(before)
  LIMIT sqlc.arg(row_limit)
);

-- name: DeleteAIModelCallsBatch :execrows
DELETE FROM ai_model_calls
WHERE id IN (
  SELECT t.id FROM ai_model_calls t
  WHERE t.store_id = sqlc.arg(store_id) AND t.called_at < sqlc.arg(before)
  LIMIT sqlc.arg(row_limit)
);

-- name: DeleteAIClassifierChecksBatch :execrows
DELETE FROM ai_classifier_checks
WHERE id IN (
  SELECT t.id FROM ai_classifier_checks t
  WHERE t.store_id = sqlc.arg(store_id) AND t.created_at < sqlc.arg(before)
  LIMIT sqlc.arg(row_limit)
);

-- name: DeleteAIMemoryVersionsExcessBatch :execrows
DELETE FROM ai_memory_versions
WHERE id IN (
  SELECT ranked.id FROM (
    SELECT v.id, row_number() OVER (PARTITION BY v.inbox_id, v.path ORDER BY v.created_at DESC, v.id DESC) AS rn
    FROM ai_memory_versions v
    WHERE v.store_id = sqlc.arg(store_id)
  ) ranked
  WHERE ranked.rn > sqlc.arg(keep_count)::bigint
  LIMIT sqlc.arg(row_limit)
);

-- name: DeleteAIInboxEventsBatch :execrows
DELETE FROM ai_inbox_events
WHERE id IN (
  SELECT e.id FROM ai_inbox_events e
  WHERE e.store_id = sqlc.arg(store_id)
    AND e.status IN ('done', 'failed')
    AND COALESCE(e.done_at, e.created_at) < sqlc.arg(before)
    AND NOT EXISTS (SELECT 1 FROM ai_memory_versions v WHERE v.event_id = e.id)
  LIMIT sqlc.arg(row_limit)
);

-- name: DeleteAIOutboxBatch :execrows
DELETE FROM ai_outbox
WHERE id IN (
  SELECT o.id FROM ai_outbox o
  WHERE o.store_id = sqlc.arg(store_id)
    AND o.status IN ('sent', 'withdrawn')
    AND COALESCE(o.withdrawn_at, o.sent_at, o.queued_at) < sqlc.arg(before)
    AND NOT EXISTS (SELECT 1 FROM ai_outbox c WHERE c.parent_id = o.id)
  LIMIT sqlc.arg(row_limit)
);

-- name: DeleteAISessionsBatch :execrows
DELETE FROM ai_sessions
WHERE id IN (
  SELECT s.id FROM ai_sessions s
  WHERE s.store_id = sqlc.arg(store_id)
    AND s.status = 'closed'
    AND s.updated_at < sqlc.arg(before)
    AND NOT EXISTS (SELECT 1 FROM ai_inbox_events e WHERE e.session_id = s.id)
    AND NOT EXISTS (SELECT 1 FROM ai_outbox o WHERE o.session_id = s.id)
    AND NOT EXISTS (SELECT 1 FROM ai_classifier_checks c WHERE c.session_id = s.id)
    AND NOT EXISTS (SELECT 1 FROM ai_model_calls m WHERE m.session_id = s.id)
  LIMIT sqlc.arg(row_limit)
);
