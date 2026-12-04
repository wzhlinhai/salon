package commission_test

import (
	"strings"
	"testing"
	"time"

	"github.com/wzhlinhai/salon/backend/internal/optest"
)

func ruleWith(source, base string, percents ...string) map[string]any {
	r := rule(source)
	r["base"] = base
	cells := []any{}
	for _, p := range percents {
		cells = append(cells, map[string]any{"percent": p})
	}
	r["cells"] = cells
	return r
}

func TestSaveCommissionSchemePreview(t *testing.T) {
	s := optest.OpenShop(t)
	d := today(t, s)
	day := d.AddDate(0, 0, 3).Format(time.DateOnly)
	first := map[string]any{"rules": []any{ruleWith("item", "paid", "30")}, "overrides": []any{}, "excluded_staff": []any{}}
	p, perr := s.DraftPreview(t, s.Owner, "save_commission_scheme", map[string]any{"effective_from": day, "scheme": first})
	if perr != nil || p["title"] != "保存提成方案第 1 版，"+day+" 起生效" || optest.PreviewRow(p, "版本") != "无 → 第 1 版，"+day+" 起" ||
		optest.PreviewRow(p, "项目提成") != "无 → 按实收：30.00%" || optest.PreviewRow(p, "覆盖比例") != "0 条 → 0 条" {
		t.Fatal(p, perr)
	}
	save(t, s, d.AddDate(0, 0, 3), first)
	second := map[string]any{"rules": []any{ruleWith("item", "paid", "35"), ruleWith("sale", "performance", "5")}, "overrides": []any{map[string]any{"source": "item", "staff_id": s.Res.OwnerID, "percent": "50"}}, "excluded_staff": []any{s.Res.OwnerID}}
	next := d.AddDate(0, 0, 4).Format(time.DateOnly)
	p, perr = s.DraftPreview(t, s.Owner, "save_commission_scheme", map[string]any{"effective_from": next, "scheme": second})
	if perr != nil || p["title"] != "保存提成方案第 2 版，"+next+" 起生效" || optest.PreviewRow(p, "版本") != "第 1 版，"+day+" 起 → 第 2 版，"+next+" 起" ||
		optest.PreviewRow(p, "项目提成") != "按实收：30.00% → 按实收：35.00%" || optest.PreviewRow(p, "销售提成") != "无 → 按业绩：5.00%" ||
		optest.PreviewRow(p, "覆盖比例") != "0 条 → 1 条" || optest.PreviewRow(p, "不计提成员工") != "0 人 → 1 人" {
		t.Fatal(p, perr)
	}
	early := d.AddDate(0, 0, 2).Format(time.DateOnly)
	if p, perr = s.DraftPreview(t, s.Owner, "save_commission_scheme", map[string]any{"effective_from": early, "scheme": first}); p != nil || perr == nil ||
		!strings.Contains(perr.(string), "提成方案生效日期不能早于最新版本（"+day+"）") {
		t.Fatal(p, perr)
	}
}
