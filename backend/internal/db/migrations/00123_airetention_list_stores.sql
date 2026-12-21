-- +goose Up
-- 仅用于 ai_retention 后台定时任务在低权限运行角色（NOSUPERUSER NOBYPASSRLS）下枚举需要清理的门店；
-- 只返回租户与门店编号，不含任何业务字段。
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION public.list_stores_for_retention()
RETURNS TABLE (tenant_id uuid, store_id uuid)
LANGUAGE sql
STABLE
SECURITY DEFINER
SET search_path = pg_catalog, public
AS $$
  SELECT s.tenant_id, s.id
  FROM public.stores s
  ORDER BY s.tenant_id, s.id;
$$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION public.list_stores_for_retention() FROM PUBLIC;
GRANT EXECUTE ON FUNCTION public.list_stores_for_retention() TO salon_app;

-- ai_memory_versions 对 salon_app 保持只追加（TestMemoryVersionsCannotBeChangedByTheApp）；
-- 保留期清理改经窄 SECURITY DEFINER 函数按门店与租户上下文分批执行。
REVOKE DELETE ON public.ai_memory_versions FROM salon_app;

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION public.purge_ai_memory_versions_batch(p_store_id uuid, p_keep integer, p_limit integer)
RETURNS bigint
LANGUAGE plpgsql
SECURITY DEFINER
SET search_path = pg_catalog, public
AS $$
DECLARE
  v_tenant uuid := NULLIF(current_setting('app.tenant_id', true), '')::uuid;
  v_deleted bigint;
BEGIN
  IF v_tenant IS NULL THEN
    RAISE EXCEPTION 'app.tenant_id is required';
  END IF;
  WITH ranked AS (
    SELECT v.id,
           row_number() OVER (PARTITION BY v.inbox_id, v.path ORDER BY v.created_at DESC, v.id DESC) AS rn
    FROM public.ai_memory_versions v
    WHERE v.tenant_id = v_tenant
      AND v.store_id = p_store_id
  ),
  doomed AS (
    SELECT id FROM ranked WHERE rn > p_keep LIMIT p_limit
  )
  DELETE FROM public.ai_memory_versions m
  USING doomed d
  WHERE m.id = d.id;
  GET DIAGNOSTICS v_deleted = ROW_COUNT;
  RETURN v_deleted;
END;
$$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION public.purge_ai_memory_versions_batch(uuid, integer, integer) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION public.purge_ai_memory_versions_batch(uuid, integer, integer) TO salon_app;

-- +goose Down
DROP FUNCTION IF EXISTS public.purge_ai_memory_versions_batch(uuid, integer, integer);
GRANT DELETE ON public.ai_memory_versions TO salon_app;
DROP FUNCTION IF EXISTS public.list_stores_for_retention();
