-- name: CountAIBrowsePage :one
-- 本店当天的浏览页数加 1：已到上限（page_limit）时不加，也没有返回行（调用方按 pgx.ErrNoRows 判超限）。判断和自增在同一条语句里，并发的运行不会一起越过上限。
INSERT INTO ai_browse_pages (tenant_id, store_id, business_date, pages)
VALUES (sqlc.arg(tenant_id), sqlc.arg(store_id), sqlc.arg(business_date), 1)
ON CONFLICT (store_id, business_date) DO UPDATE
SET pages = ai_browse_pages.pages + 1
WHERE ai_browse_pages.pages < sqlc.arg(page_limit)::int
RETURNING pages;
