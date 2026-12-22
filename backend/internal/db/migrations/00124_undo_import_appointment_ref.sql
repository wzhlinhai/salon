-- +goose Up
-- 00120 重写 undo_import_batch 时漏掉了 00046 加的「已有预约」检查，撤销导入会撞外键返回 500；这里补回，其余不变。
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION undo_import_batch(p_batch_id uuid, p_store_id uuid) RETURNS text[]
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
    b import_batches%ROWTYPE;
    refs text[] := ARRAY[]::text[];
    created_customers uuid[] := ARRAY[]::uuid[];
    created_cards uuid[] := ARRAY[]::uuid[];
    batch_ledgers uuid[] := ARRAY[]::uuid[];
    batch_counts uuid[] := ARRAY[]::uuid[];
    batch_points uuid[] := ARRAY[]::uuid[];
    r record;
BEGIN
    SELECT * INTO b FROM import_batches WHERE id = p_batch_id;
    IF NOT FOUND
        OR b.tenant_id IS DISTINCT FROM NULLIF(current_setting('app.tenant_id', true), '')::uuid
        OR b.store_id IS DISTINCT FROM p_store_id THEN
        RAISE EXCEPTION '导入批次不存在';
    END IF;
    IF b.status <> 'committed' THEN
        RETURN ARRAY['导入批次不是已提交状态'];
    END IF;

    SELECT COALESCE(array_agg(entity_id), ARRAY[]::uuid[]) INTO created_customers
      FROM import_batch_records
     WHERE tenant_id = b.tenant_id AND batch_id = p_batch_id AND kind = 'customer' AND created;
    SELECT COALESCE(array_agg(entity_id), ARRAY[]::uuid[]) INTO created_cards
      FROM import_batch_records
     WHERE tenant_id = b.tenant_id AND batch_id = p_batch_id AND kind = 'card' AND created;
    SELECT COALESCE(array_agg(entity_id), ARRAY[]::uuid[]) INTO batch_ledgers
      FROM import_batch_records
     WHERE tenant_id = b.tenant_id AND batch_id = p_batch_id AND kind = 'card_ledger';
    SELECT COALESCE(array_agg(entity_id), ARRAY[]::uuid[]) INTO batch_counts
      FROM import_batch_records
     WHERE tenant_id = b.tenant_id AND batch_id = p_batch_id AND kind = 'card_count_ledger';
    SELECT COALESCE(array_agg(entity_id), ARRAY[]::uuid[]) INTO batch_points
      FROM import_batch_records
     WHERE tenant_id = b.tenant_id AND batch_id = p_batch_id AND kind = 'card_points_ledger';

    -- 先锁顾客再锁卡，按 UUID 顺序；与开卡/充值/合并一样先锁父行再写子表。
    PERFORM 1 FROM customers WHERE tenant_id = b.tenant_id AND id = ANY(created_customers) ORDER BY id FOR UPDATE;
    PERFORM 1 FROM cards WHERE tenant_id = b.tenant_id AND id = ANY(created_cards) ORDER BY id FOR UPDATE;

    FOR r IN SELECT c.id, c.name, c.merged_into FROM customers c WHERE c.tenant_id = b.tenant_id AND c.id = ANY(created_customers) LOOP
        IF r.merged_into IS NOT NULL OR EXISTS (SELECT 1 FROM customers x WHERE x.tenant_id = b.tenant_id AND x.merged_into = r.id) THEN
            refs := refs || format('顾客 %s 已合并', COALESCE(r.name, r.id::text));
        ELSIF EXISTS (SELECT 1 FROM orders o WHERE o.tenant_id = b.tenant_id AND o.customer_id = r.id) THEN
            refs := refs || format('顾客 %s 已有单据', COALESCE(r.name, r.id::text));
        ELSIF EXISTS (SELECT 1 FROM appointments a WHERE a.tenant_id = b.tenant_id AND a.customer_id = r.id) THEN
            refs := refs || format('顾客 %s 已有预约', COALESCE(r.name, r.id::text));
        ELSIF EXISTS (SELECT 1 FROM debts d WHERE d.tenant_id = b.tenant_id AND d.customer_id = r.id) THEN
            refs := refs || format('顾客 %s 已有欠款', COALESCE(r.name, r.id::text));
        ELSIF EXISTS (SELECT 1 FROM red_packets p WHERE p.tenant_id = b.tenant_id AND p.customer_id = r.id) THEN
            refs := refs || format('顾客 %s 已有红包', COALESCE(r.name, r.id::text));
        ELSIF EXISTS (SELECT 1 FROM customer_safety_labels l WHERE l.tenant_id = b.tenant_id AND l.customer_id = r.id) THEN
            refs := refs || format('顾客 %s 已有安全标签', COALESCE(r.name, r.id::text));
        ELSIF EXISTS (SELECT 1 FROM cards c WHERE c.tenant_id = b.tenant_id AND c.customer_id = r.id AND NOT c.id = ANY(created_cards)) THEN
            refs := refs || format('顾客 %s 还有其他卡', COALESCE(r.name, r.id::text));
        ELSIF EXISTS (SELECT 1 FROM audit_log a WHERE a.tenant_id = b.tenant_id AND a.target_kind = 'customer' AND a.target_id = r.id AND a.at > b.committed_at) THEN
            refs := refs || format('顾客 %s 已被修改', COALESCE(r.name, r.id::text));
        END IF;
    END LOOP;

    FOR r IN SELECT c.id, c.status FROM cards c WHERE c.tenant_id = b.tenant_id AND c.id = ANY(created_cards) LOOP
        IF r.status <> 'active' THEN
            refs := refs || format('卡 %s 已退', r.id::text);
        ELSIF EXISTS (SELECT 1 FROM card_ledger l WHERE l.tenant_id = b.tenant_id AND l.card_id = r.id AND NOT l.id = ANY(batch_ledgers)) THEN
            refs := refs || format('卡 %s 有其他余额流水', r.id::text);
        ELSIF EXISTS (SELECT 1 FROM card_count_ledger l WHERE l.tenant_id = b.tenant_id AND l.card_id = r.id AND NOT l.id = ANY(batch_counts)) THEN
            refs := refs || format('卡 %s 有其他次数流水', r.id::text);
        ELSIF EXISTS (SELECT 1 FROM card_points_ledger l WHERE l.tenant_id = b.tenant_id AND l.card_id = r.id AND NOT l.id = ANY(batch_points)) THEN
            refs := refs || format('卡 %s 有其他积分流水', r.id::text);
        ELSIF EXISTS (SELECT 1 FROM card_adjustments a WHERE a.tenant_id = b.tenant_id AND a.card_id = r.id) THEN
            refs := refs || format('卡 %s 有调整单', r.id::text);
        ELSIF EXISTS (SELECT 1 FROM card_upgrades u WHERE u.tenant_id = b.tenant_id AND u.card_id = r.id) THEN
            refs := refs || format('卡 %s 有升级记录', r.id::text);
        ELSIF EXISTS (SELECT 1 FROM card_refunds f WHERE f.tenant_id = b.tenant_id AND f.card_id = r.id) THEN
            refs := refs || format('卡 %s 有退款记录', r.id::text);
        ELSIF EXISTS (SELECT 1 FROM card_transfers t WHERE t.tenant_id = b.tenant_id AND (t.from_card_id = r.id OR t.to_card_id = r.id)) THEN
            refs := refs || format('卡 %s 有转余额记录', r.id::text);
        ELSIF EXISTS (SELECT 1 FROM audit_log a WHERE a.tenant_id = b.tenant_id AND a.target_kind = 'card' AND a.target_id = r.id AND a.at > b.committed_at) THEN
            refs := refs || format('卡 %s 已被修改', r.id::text);
        END IF;
    END LOOP;

    IF EXISTS (SELECT 1 FROM performance_entries e WHERE e.tenant_id = b.tenant_id AND e.card_ledger_id = ANY(batch_ledgers)) THEN
        refs := refs || '导入的卡流水已产生业绩';
    END IF;
    IF EXISTS (SELECT 1 FROM order_payments p WHERE p.tenant_id = b.tenant_id AND (p.card_ledger_id = ANY(batch_ledgers) OR p.card_count_ledger_id = ANY(batch_counts))) THEN
        refs := refs || '导入的卡流水已用于支付';
    END IF;
    IF EXISTS (SELECT 1 FROM card_ledger_sales s WHERE s.tenant_id = b.tenant_id AND s.ledger_id = ANY(batch_ledgers)) THEN
        refs := refs || '导入的卡流水有业绩归属人';
    END IF;
    IF EXISTS (
        SELECT 1 FROM card_items i
         WHERE i.tenant_id = b.tenant_id AND i.card_id = ANY(created_cards)
           AND NOT EXISTS (
               SELECT 1 FROM import_batch_records rec
                WHERE rec.tenant_id = b.tenant_id AND rec.batch_id = p_batch_id
                  AND rec.kind = 'card_item' AND rec.entity_id = i.card_id AND rec.source_key = i.item_id::text
           )
    ) THEN
        refs := refs || '导入的卡有新增项目';
    END IF;

    IF cardinality(refs) > 0 THEN
        RETURN refs;
    END IF;

    DELETE FROM card_points_ledger WHERE tenant_id = b.tenant_id AND id = ANY(batch_points);
    DELETE FROM card_count_ledger WHERE tenant_id = b.tenant_id AND id = ANY(batch_counts);
    DELETE FROM card_ledger WHERE tenant_id = b.tenant_id AND id = ANY(batch_ledgers);
    DELETE FROM card_items WHERE tenant_id = b.tenant_id AND card_id = ANY(created_cards);
    DELETE FROM cards WHERE tenant_id = b.tenant_id AND id = ANY(created_cards);
    DELETE FROM customers WHERE tenant_id = b.tenant_id AND id = ANY(created_customers);
    DELETE FROM import_batch_records WHERE tenant_id = b.tenant_id AND batch_id = p_batch_id;
    RETURN ARRAY[]::text[];
END $$;
REVOKE EXECUTE ON FUNCTION undo_import_batch(uuid, uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION undo_import_batch(uuid, uuid) TO salon_app;
-- +goose StatementEnd

-- +goose Down
-- 恢复 00120 的版本。
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION undo_import_batch(p_batch_id uuid, p_store_id uuid) RETURNS text[]
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
    b import_batches%ROWTYPE;
    refs text[] := ARRAY[]::text[];
    created_customers uuid[] := ARRAY[]::uuid[];
    created_cards uuid[] := ARRAY[]::uuid[];
    batch_ledgers uuid[] := ARRAY[]::uuid[];
    batch_counts uuid[] := ARRAY[]::uuid[];
    batch_points uuid[] := ARRAY[]::uuid[];
    r record;
BEGIN
    SELECT * INTO b FROM import_batches WHERE id = p_batch_id;
    IF NOT FOUND
        OR b.tenant_id IS DISTINCT FROM NULLIF(current_setting('app.tenant_id', true), '')::uuid
        OR b.store_id IS DISTINCT FROM p_store_id THEN
        RAISE EXCEPTION '导入批次不存在';
    END IF;
    IF b.status <> 'committed' THEN
        RETURN ARRAY['导入批次不是已提交状态'];
    END IF;

    SELECT COALESCE(array_agg(entity_id), ARRAY[]::uuid[]) INTO created_customers
      FROM import_batch_records
     WHERE tenant_id = b.tenant_id AND batch_id = p_batch_id AND kind = 'customer' AND created;
    SELECT COALESCE(array_agg(entity_id), ARRAY[]::uuid[]) INTO created_cards
      FROM import_batch_records
     WHERE tenant_id = b.tenant_id AND batch_id = p_batch_id AND kind = 'card' AND created;
    SELECT COALESCE(array_agg(entity_id), ARRAY[]::uuid[]) INTO batch_ledgers
      FROM import_batch_records
     WHERE tenant_id = b.tenant_id AND batch_id = p_batch_id AND kind = 'card_ledger';
    SELECT COALESCE(array_agg(entity_id), ARRAY[]::uuid[]) INTO batch_counts
      FROM import_batch_records
     WHERE tenant_id = b.tenant_id AND batch_id = p_batch_id AND kind = 'card_count_ledger';
    SELECT COALESCE(array_agg(entity_id), ARRAY[]::uuid[]) INTO batch_points
      FROM import_batch_records
     WHERE tenant_id = b.tenant_id AND batch_id = p_batch_id AND kind = 'card_points_ledger';

    -- 先锁顾客再锁卡，按 UUID 顺序；与开卡/充值/合并一样先锁父行再写子表。
    PERFORM 1 FROM customers WHERE tenant_id = b.tenant_id AND id = ANY(created_customers) ORDER BY id FOR UPDATE;
    PERFORM 1 FROM cards WHERE tenant_id = b.tenant_id AND id = ANY(created_cards) ORDER BY id FOR UPDATE;

    FOR r IN SELECT c.id, c.name, c.merged_into FROM customers c WHERE c.tenant_id = b.tenant_id AND c.id = ANY(created_customers) LOOP
        IF r.merged_into IS NOT NULL OR EXISTS (SELECT 1 FROM customers x WHERE x.tenant_id = b.tenant_id AND x.merged_into = r.id) THEN
            refs := refs || format('顾客 %s 已合并', COALESCE(r.name, r.id::text));
        ELSIF EXISTS (SELECT 1 FROM orders o WHERE o.tenant_id = b.tenant_id AND o.customer_id = r.id) THEN
            refs := refs || format('顾客 %s 已有单据', COALESCE(r.name, r.id::text));
        ELSIF EXISTS (SELECT 1 FROM debts d WHERE d.tenant_id = b.tenant_id AND d.customer_id = r.id) THEN
            refs := refs || format('顾客 %s 已有欠款', COALESCE(r.name, r.id::text));
        ELSIF EXISTS (SELECT 1 FROM red_packets p WHERE p.tenant_id = b.tenant_id AND p.customer_id = r.id) THEN
            refs := refs || format('顾客 %s 已有红包', COALESCE(r.name, r.id::text));
        ELSIF EXISTS (SELECT 1 FROM customer_safety_labels l WHERE l.tenant_id = b.tenant_id AND l.customer_id = r.id) THEN
            refs := refs || format('顾客 %s 已有安全标签', COALESCE(r.name, r.id::text));
        ELSIF EXISTS (SELECT 1 FROM cards c WHERE c.tenant_id = b.tenant_id AND c.customer_id = r.id AND NOT c.id = ANY(created_cards)) THEN
            refs := refs || format('顾客 %s 还有其他卡', COALESCE(r.name, r.id::text));
        ELSIF EXISTS (SELECT 1 FROM audit_log a WHERE a.tenant_id = b.tenant_id AND a.target_kind = 'customer' AND a.target_id = r.id AND a.at > b.committed_at) THEN
            refs := refs || format('顾客 %s 已被修改', COALESCE(r.name, r.id::text));
        END IF;
    END LOOP;

    FOR r IN SELECT c.id, c.status FROM cards c WHERE c.tenant_id = b.tenant_id AND c.id = ANY(created_cards) LOOP
        IF r.status <> 'active' THEN
            refs := refs || format('卡 %s 已退', r.id::text);
        ELSIF EXISTS (SELECT 1 FROM card_ledger l WHERE l.tenant_id = b.tenant_id AND l.card_id = r.id AND NOT l.id = ANY(batch_ledgers)) THEN
            refs := refs || format('卡 %s 有其他余额流水', r.id::text);
        ELSIF EXISTS (SELECT 1 FROM card_count_ledger l WHERE l.tenant_id = b.tenant_id AND l.card_id = r.id AND NOT l.id = ANY(batch_counts)) THEN
            refs := refs || format('卡 %s 有其他次数流水', r.id::text);
        ELSIF EXISTS (SELECT 1 FROM card_points_ledger l WHERE l.tenant_id = b.tenant_id AND l.card_id = r.id AND NOT l.id = ANY(batch_points)) THEN
            refs := refs || format('卡 %s 有其他积分流水', r.id::text);
        ELSIF EXISTS (SELECT 1 FROM card_adjustments a WHERE a.tenant_id = b.tenant_id AND a.card_id = r.id) THEN
            refs := refs || format('卡 %s 有调整单', r.id::text);
        ELSIF EXISTS (SELECT 1 FROM card_upgrades u WHERE u.tenant_id = b.tenant_id AND u.card_id = r.id) THEN
            refs := refs || format('卡 %s 有升级记录', r.id::text);
        ELSIF EXISTS (SELECT 1 FROM card_refunds f WHERE f.tenant_id = b.tenant_id AND f.card_id = r.id) THEN
            refs := refs || format('卡 %s 有退款记录', r.id::text);
        ELSIF EXISTS (SELECT 1 FROM card_transfers t WHERE t.tenant_id = b.tenant_id AND (t.from_card_id = r.id OR t.to_card_id = r.id)) THEN
            refs := refs || format('卡 %s 有转余额记录', r.id::text);
        ELSIF EXISTS (SELECT 1 FROM audit_log a WHERE a.tenant_id = b.tenant_id AND a.target_kind = 'card' AND a.target_id = r.id AND a.at > b.committed_at) THEN
            refs := refs || format('卡 %s 已被修改', r.id::text);
        END IF;
    END LOOP;

    IF EXISTS (SELECT 1 FROM performance_entries e WHERE e.tenant_id = b.tenant_id AND e.card_ledger_id = ANY(batch_ledgers)) THEN
        refs := refs || '导入的卡流水已产生业绩';
    END IF;
    IF EXISTS (SELECT 1 FROM order_payments p WHERE p.tenant_id = b.tenant_id AND (p.card_ledger_id = ANY(batch_ledgers) OR p.card_count_ledger_id = ANY(batch_counts))) THEN
        refs := refs || '导入的卡流水已用于支付';
    END IF;
    IF EXISTS (SELECT 1 FROM card_ledger_sales s WHERE s.tenant_id = b.tenant_id AND s.ledger_id = ANY(batch_ledgers)) THEN
        refs := refs || '导入的卡流水有业绩归属人';
    END IF;
    IF EXISTS (
        SELECT 1 FROM card_items i
         WHERE i.tenant_id = b.tenant_id AND i.card_id = ANY(created_cards)
           AND NOT EXISTS (
               SELECT 1 FROM import_batch_records rec
                WHERE rec.tenant_id = b.tenant_id AND rec.batch_id = p_batch_id
                  AND rec.kind = 'card_item' AND rec.entity_id = i.card_id AND rec.source_key = i.item_id::text
           )
    ) THEN
        refs := refs || '导入的卡有新增项目';
    END IF;

    IF cardinality(refs) > 0 THEN
        RETURN refs;
    END IF;

    DELETE FROM card_points_ledger WHERE tenant_id = b.tenant_id AND id = ANY(batch_points);
    DELETE FROM card_count_ledger WHERE tenant_id = b.tenant_id AND id = ANY(batch_counts);
    DELETE FROM card_ledger WHERE tenant_id = b.tenant_id AND id = ANY(batch_ledgers);
    DELETE FROM card_items WHERE tenant_id = b.tenant_id AND card_id = ANY(created_cards);
    DELETE FROM cards WHERE tenant_id = b.tenant_id AND id = ANY(created_cards);
    DELETE FROM customers WHERE tenant_id = b.tenant_id AND id = ANY(created_customers);
    DELETE FROM import_batch_records WHERE tenant_id = b.tenant_id AND batch_id = p_batch_id;
    RETURN ARRAY[]::text[];
END $$;
REVOKE EXECUTE ON FUNCTION undo_import_batch(uuid, uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION undo_import_batch(uuid, uuid) TO salon_app;
-- +goose StatementEnd
