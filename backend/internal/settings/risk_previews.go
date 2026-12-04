package settings

import (
	"context"
	"encoding/json"
	"strconv"

	"github.com/wzhlinhai/salon/backend/internal/ops"
)

// valueText 把一项设置的值写成给人看的文字：选项用目录里的选项名，系统默认做法加「（默认）」。
func valueText(d Def, raw json.RawMessage, isDefault bool) string {
	var v any
	text := string(raw)
	if err := json.Unmarshal(raw, &v); err == nil {
		switch x := v.(type) {
		case string:
			text = x
			for _, o := range d.Options {
				if o.Value == x {
					text = o.Label
				}
			}
		case float64:
			text = strconv.FormatFloat(x, 'f', -1, 64)
		}
	}
	if isDefault {
		text += "（默认）"
	}
	return text
}

// changeRow 是一项设置修改在预览里的一行：设置项目录名，改前 → 改后。
func changeRow(p *changePlan) ops.PreviewRow {
	return ops.Row(p.def.Label, ops.Move(valueText(p.def, p.old.value, p.old.isDefault), valueText(p.def, p.value, p.isDefault)))
}

// previewChangeSetting 复用 planChange 的全部检查（只读不锁），列出这项设置改前改后的值。
func previewChangeSetting(ctx context.Context, env ops.Env, in *ChangeSettingInput) (any, error) {
	return previewChanges(ctx, env, in.EffectiveFrom, []SettingValue{{Key: in.Key, Value: in.Value}}, "修改门店设置")
}

// previewChangeSettings 先查同批不重复，再对每一项复用 planChange（只读不锁）。
func previewChangeSettings(ctx context.Context, env ops.Env, in *ChangeSettingsInput) (any, error) {
	if err := checkDistinct(in.Changes); err != nil {
		return nil, err
	}
	return previewChanges(ctx, env, in.EffectiveFrom, in.Changes, "一次修改 "+strconv.Itoa(len(in.Changes))+" 项门店设置")
}

func previewChanges(ctx context.Context, env ops.Env, effectiveFrom string, changes []SettingValue, title string) (any, error) {
	today, err := BusinessDate(ctx, env.Q, env.Caller.StoreID, env.Now)
	if err != nil {
		return nil, err
	}
	rows := make([]ops.PreviewRow, 0, len(changes)+1)
	var only *changePlan
	for _, c := range changes {
		plan, err := planChange(ctx, env, today, effectiveFrom, c, false)
		if err != nil {
			return nil, err
		}
		only = plan
		rows = append(rows, changeRow(plan))
	}
	if len(changes) == 1 {
		title = "修改门店设置「" + only.def.Label + "」"
	}
	return ops.NewPreview(title+"，"+effectiveFrom+" 起执行", append(rows, ops.Row("生效日", effectiveFrom))...), nil
}
