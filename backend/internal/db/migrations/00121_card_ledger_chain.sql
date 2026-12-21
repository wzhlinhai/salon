-- +goose Up
-- +goose StatementBegin
CREATE FUNCTION check_card_ledger_chain() RETURNS trigger AS $$
DECLARE
 prev_principal numeric(10,2);
 prev_bonus numeric(10,2);
BEGIN
 PERFORM 1 FROM cards WHERE tenant_id = NEW.tenant_id AND id = NEW.card_id FOR NO KEY UPDATE;
 SELECT principal_after, bonus_after
 INTO prev_principal, prev_bonus
 FROM card_ledger
 WHERE tenant_id = NEW.tenant_id AND card_id = NEW.card_id AND id <> NEW.id
 ORDER BY at DESC, id DESC
 LIMIT 1;
 IF FOUND THEN
  IF NEW.principal_before <> prev_principal OR NEW.bonus_before <> prev_bonus THEN
   RAISE EXCEPTION '卡流水余额链断裂：本行前值（本金 %, 赠送金 %）不等于上一行后值（本金 %, 赠送金 %）',
    NEW.principal_before, NEW.bonus_before, prev_principal, prev_bonus
    USING ERRCODE = '23514';
  END IF;
 ELSE
  IF NEW.principal_before <> 0 OR NEW.bonus_before <> 0 THEN
   RAISE EXCEPTION '卡流水首行前值必须为 0（当前本金 %, 赠送金 %）',
    NEW.principal_before, NEW.bonus_before
    USING ERRCODE = '23514';
  END IF;
 END IF;
 RETURN NEW;
END;
$$ LANGUAGE plpgsql;
-- +goose StatementEnd

CREATE TRIGGER card_ledger_chain_check
 AFTER INSERT ON card_ledger
 FOR EACH ROW EXECUTE FUNCTION check_card_ledger_chain();

-- +goose Down
DROP TRIGGER card_ledger_chain_check ON card_ledger;
DROP FUNCTION check_card_ledger_chain();
