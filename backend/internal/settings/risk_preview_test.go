package settings_test

import (
	"strings"
	"testing"
	"time"

	"github.com/wzhlinhai/salon/backend/internal/optest"
	"github.com/wzhlinhai/salon/backend/internal/settings"
)

func TestChangeSettingPreview(t *testing.T) {
	s := open(t)
	today := settings.Date(s.Now()).Format(time.DateOnly)
	p, perr := s.DraftPreview(t, s.Owner, "change_setting", map[string]any{"key": "draft_dual_confirm", "value": "on", "effective_from": today})
	if perr != nil || p["title"] != "修改门店设置「高风险草稿双人确认」，"+today+" 起执行" ||
		optest.PreviewRow(p, "高风险草稿双人确认") != "不强制（默认） → 必须另一人确认" || optest.PreviewRow(p, "生效日") != today {
		t.Fatal(p, perr)
	}
	s.Call(t, s.Owner, "change_setting", map[string]any{"key": "draft_dual_confirm", "value": "on", "effective_from": today}, 200)
	p, perr = s.DraftPreview(t, s.Owner, "change_setting", map[string]any{"key": "draft_dual_confirm", "value": nil, "effective_from": today})
	if perr != nil || optest.PreviewRow(p, "高风险草稿双人确认") != "必须另一人确认 → 不强制（默认）" {
		t.Fatal(p, perr)
	}
	yesterday := settings.Date(s.Now()).AddDate(0, 0, -1).Format(time.DateOnly)
	if p, perr = s.DraftPreview(t, s.Owner, "change_setting", map[string]any{"key": "draft_dual_confirm", "value": "on", "effective_from": yesterday}); p != nil || perr == nil ||
		!strings.Contains(perr.(string), "生效日期不能早于今天（"+today+"）") {
		t.Fatal(p, perr)
	}
	if p, perr = s.DraftPreview(t, s.Owner, "change_setting", map[string]any{"key": "no_such_setting", "value": "on", "effective_from": today}); p != nil || perr == nil ||
		!strings.Contains(perr.(string), "没有这项设置：no_such_setting") {
		t.Fatal(p, perr)
	}
}

func TestChangeSettingsPreview(t *testing.T) {
	s := open(t)
	today := settings.Date(s.Now()).Format(time.DateOnly)
	changes := []any{map[string]any{"key": "draft_dual_confirm", "value": "on"}, map[string]any{"key": settings.KeyPointsPerRechargeYuan, "value": 2}}
	p, perr := s.DraftPreview(t, s.Owner, "change_settings", map[string]any{"effective_from": today, "changes": changes})
	if perr != nil || p["title"] != "一次修改 2 项门店设置，"+today+" 起执行" || optest.PreviewRow(p, "高风险草稿双人确认") != "不强制（默认） → 必须另一人确认" ||
		!strings.HasSuffix(optest.PreviewRow(p, "充值积分"), " → 2") {
		t.Fatal(p, perr)
	}
	twice := append(changes, map[string]any{"key": "draft_dual_confirm", "value": "off"})
	if p, perr = s.DraftPreview(t, s.Owner, "change_settings", map[string]any{"effective_from": today, "changes": twice}); p != nil || perr == nil ||
		!strings.Contains(perr.(string), "同一项设置只能改一次：draft_dual_confirm") {
		t.Fatal(p, perr)
	}
}
