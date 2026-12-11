-- +goose Up
-- 顾客、项目、员工的别名（工单 #618）：员工平时叫「张姐」「大波浪」「阿峰」，档案里是全名。
-- 一张表放三种实体：kind 决定哪一列有值（CHECK 保证恰好一个），各列各有组合外键；
-- 同一门店同一种实体里别名不重复（不分大小写），重复的由操作层转成规则错误。
CREATE TABLE aliases (
 tenant_id uuid NOT NULL,
 store_id uuid NOT NULL,
 id uuid PRIMARY KEY DEFAULT uuidv7(),
 kind text NOT NULL CHECK (kind IN ('customer', 'item', 'staff')),
 customer_id uuid,
 item_id uuid,
 staff_id uuid,
 alias text NOT NULL CHECK (alias = btrim(alias) AND char_length(alias) BETWEEN 2 AND 20),
 created_at timestamptz NOT NULL DEFAULT now(),
 CHECK (
  (kind = 'customer' AND customer_id IS NOT NULL AND item_id IS NULL AND staff_id IS NULL)
  OR (kind = 'item' AND item_id IS NOT NULL AND customer_id IS NULL AND staff_id IS NULL)
  OR (kind = 'staff' AND staff_id IS NOT NULL AND customer_id IS NULL AND item_id IS NULL)
 ),
 UNIQUE (tenant_id, id),
 FOREIGN KEY (tenant_id, store_id) REFERENCES stores (tenant_id, id),
 FOREIGN KEY (tenant_id, customer_id) REFERENCES customers (tenant_id, id),
 FOREIGN KEY (tenant_id, item_id) REFERENCES items (tenant_id, id),
 FOREIGN KEY (tenant_id, staff_id) REFERENCES staff (tenant_id, id)
);
CREATE UNIQUE INDEX aliases_store_kind_alias ON aliases (store_id, kind, lower(alias));
CREATE INDEX aliases_customer ON aliases (customer_id) WHERE customer_id IS NOT NULL;
CREATE INDEX aliases_item ON aliases (item_id) WHERE item_id IS NOT NULL;
CREATE INDEX aliases_staff ON aliases (staff_id) WHERE staff_id IS NOT NULL;
ALTER TABLE aliases ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON aliases
 USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)
 WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid);
GRANT SELECT, INSERT, UPDATE, DELETE ON aliases TO salon_app;

-- +goose Down
DROP TABLE aliases;
