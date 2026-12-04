package commission

import (
	"context"
	"strconv"
	"strings"

	"github.com/wzhlinhai/salon/backend/internal/ops"
)

var sourceLabel = map[string]string{"item": "项目提成", "consume": "消费提成", "labor": "手工提成", "sale": "销售提成"}

var baseLabel = map[string]string{"line_price": "按标价", "paid": "按实收", "performance": "按业绩", "cash_performance": "按现金业绩", "card_performance": "按卡业绩"}

// cellText 把一个格子写成「30%」「¥5.00」或「阶梯」。
func cellText(c CommissionCellView) string {
	switch {
	case c.Tiers != nil:
		return "阶梯"
	case c.Percent != nil:
		return c.Percent.Format() + "%"
	case c.FixedAmount != nil:
		return ops.Yuan(c.FixedAmount.Format())
	}
	return "无"
}

// ruleText 把一个来源的规则写成「按实收：30%、35%」；没有规则写「无」。
func ruleText(scheme *CommissionSchemeVersionView, source string) string {
	if scheme == nil {
		return "无"
	}
	for _, r := range scheme.Scheme.Rules {
		if r.Source != source {
			continue
		}
		seen := map[string]bool{}
		var values []string
		for _, c := range r.Cells {
			if text := cellText(c); !seen[text] {
				seen[text] = true
				values = append(values, text)
			}
		}
		if len(values) == 0 {
			return baseLabel[r.Base] + "：无格子"
		}
		return baseLabel[r.Base] + "：" + strings.Join(values, "、")
	}
	return "无"
}

func countText(n int) string { return strconv.Itoa(n) + " 条" }

// previewSaveScheme 复用 planScheme 的全部检查和计算（只读不锁），列出新旧版本的关键比例。
func previewSaveScheme(ctx context.Context, env ops.Env, in *SaveCommissionSchemeInput) (any, error) {
	plan, err := planScheme(ctx, env, in, false)
	if err != nil {
		return nil, err
	}
	oldVersion, oldOverrides, oldExcluded := "无", 0, 0
	if plan.before != nil {
		oldVersion = "第 " + strconv.Itoa(int(plan.before.Version)) + " 版，" + plan.before.EffectiveFrom + " 起"
		oldOverrides = len(plan.before.Scheme.Overrides)
		oldExcluded = len(plan.before.Scheme.ExcludedStaff)
	}
	rows := []ops.PreviewRow{ops.Row("版本", ops.Move(oldVersion, "第 "+strconv.Itoa(int(plan.version))+" 版，"+in.EffectiveFrom+" 起"))}
	for _, source := range []string{"item", "consume", "labor", "sale"} {
		before, after := ruleText(plan.before, source), ruleText(plan.after, source)
		if before == "无" && after == "无" {
			continue
		}
		rows = append(rows, ops.Row(sourceLabel[source], ops.Move(before, after)))
	}
	rows = append(rows,
		ops.Row("覆盖比例", ops.Move(countText(oldOverrides), countText(len(plan.after.Scheme.Overrides)))),
		ops.Row("不计提成员工", ops.Move(strconv.Itoa(oldExcluded)+" 人", strconv.Itoa(len(plan.after.Scheme.ExcludedStaff))+" 人")))
	return ops.NewPreview("保存提成方案第 "+strconv.Itoa(int(plan.version))+" 版，"+in.EffectiveFrom+" 起生效", rows...), nil
}
