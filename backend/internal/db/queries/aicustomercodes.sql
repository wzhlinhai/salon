-- name: LockAICustomerCodes :exec
-- 同一个会话或对话的代号分配串行：模型请求、分类器、记忆提取可能同时来要代号。
SELECT pg_advisory_xact_lock(hashtextextended('ai_customer_codes:' || sqlc.arg(owner_id)::uuid::text, 0));

-- name: ListAICustomerCodes :many
-- 一个会话（session_id）或一个员工对话（conversation_id）已分配的代号，按分配先后。
SELECT customer_id, code FROM ai_customer_codes
WHERE store_id = sqlc.arg(store_id)
  AND session_id IS NOT DISTINCT FROM sqlc.narg(session_id)
  AND conversation_id IS NOT DISTINCT FROM sqlc.narg(conversation_id)
ORDER BY length(code), code;

-- name: InsertAICustomerCode :exec
INSERT INTO ai_customer_codes (tenant_id, store_id, session_id, conversation_id, customer_id, code)
VALUES (sqlc.arg(tenant_id), sqlc.arg(store_id), sqlc.narg(session_id), sqlc.narg(conversation_id), sqlc.arg(customer_id), sqlc.arg(code));

-- name: ListCustomerNamesByIDs :many
-- 本门店这些编号里的顾客和姓名（没有姓名的顾客 name 为空）；不是顾客的编号查不到。
SELECT id, name FROM customers WHERE store_id = sqlc.arg(store_id) AND id = ANY(sqlc.arg(ids)::uuid[]) ORDER BY id;

-- name: ListCustomersNamedInText :many
-- 本门店姓名（去掉首尾空白后至少两个字）出现在这段文字里的顾客；去标识靠它抓到没有编号的人名（记忆、备注里的名字）。
SELECT id, name FROM customers
WHERE store_id = sqlc.arg(store_id)
  AND char_length(btrim(name)) >= 2
  AND strpos(sqlc.arg(body)::text, btrim(name)) > 0
ORDER BY id;
