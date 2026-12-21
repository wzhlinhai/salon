-- +goose Up
GRANT DELETE ON ai_sessions, ai_inbox_events, ai_outbox, ai_classifier_checks, ai_model_calls, ai_tool_calls, ai_memory_versions TO salon_app;

-- +goose Down
REVOKE DELETE ON ai_sessions, ai_inbox_events, ai_outbox, ai_classifier_checks, ai_model_calls, ai_tool_calls, ai_memory_versions FROM salon_app;
