package settings_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/settings"
)

func TestAIAgentSettingDefaultsAndRanges(t *testing.T) {
	s := open(t)
	r := s.Call(t, s.Owner, "get_settings", map[string]any{}, 200)
	cases := []struct {
		key   string
		def   float64
		min   float64
		max   float64
		label string
	}{
		{settings.KeyAICouponLinkWaitMinutes, 30, 5, 240, "团购券关联检查等待时间"},
		{settings.KeyAIHandoverRemindMinutes, 30, 5, 240, "交办再提醒间隔"},
		{settings.KeyAIHandoverManagerMarginMinutes, 15, 0, 120, "交办转店长提前时间"},
		{settings.KeyAIHandoverMaxReminders, 3, 1, 20, "交办最多提醒次数"},
		{settings.KeyAIDailyCostLimitYuan, 100, 0, 1000000, "AI 每日费用上限"},
		{settings.KeyAIWrapUpMarginSeconds, 60, 10, 60, "AI 运行收尾提前秒数"},
		{settings.KeyAIBudgetStoreRunCents, 300, 0, 100000, "门店 AI 单次运行费用上限"},
		{settings.KeyAIBudgetStaffRunCents, 200, 0, 100000, "员工 AI 单次运行费用上限"},
		{settings.KeyAIBudgetConversationCents, 300, 0, 100000, "员工 AI 单次回答费用上限"},
		{settings.KeyAIBudgetSubRunCents, 100, 0, 100000, "AI 子运行费用上限"},
		{settings.KeyAIDelegateHintReads, 5, 1, 50, "子运行提醒的直接查询次数"},
		{settings.KeyAIBrowseDailyPages, 200, 1, 5000, "AI 每日商家后台浏览页数上限"},
	}
	for _, tc := range cases {
		got := setting(t, r, tc.key)
		if got["group"] != "ai" || got["kind"] != "integer" || got["label"] != tc.label {
			t.Fatalf("%s = %v", tc.key, got)
		}
		if got["value"] != tc.def || got["default"] != tc.def || got["min"] != tc.min || got["max"] != tc.max || got["is_default"] != true {
			t.Fatalf("%s = %v", tc.key, got)
		}
	}
}

func TestAIDigestSettings(t *testing.T) {
	s := open(t)
	r := s.Call(t, s.Owner, "get_settings", map[string]any{}, 200)
	daily := setting(t, r, settings.KeyAIDailyDigestAt)
	if daily["group"] != "ai" || daily["kind"] != "time" || daily["label"] != "当日汇总发送时间" || daily["value"] != "09:30" || daily["default"] != "09:30" || daily["is_default"] != true {
		t.Fatalf("daily digest = %v", daily)
	}
	weekday := setting(t, r, settings.KeyAIWeeklyDigestWeekday)
	if weekday["group"] != "ai" || weekday["kind"] != "choice" || weekday["label"] != "每周汇总发送日" || weekday["value"] != "mon" || weekday["default"] != "mon" || weekday["is_default"] != true {
		t.Fatalf("weekly weekday = %v", weekday)
	}
	options := weekday["options"].([]any)
	if len(options) != 7 || options[0].(map[string]any)["value"] != "mon" || options[6].(map[string]any)["value"] != "sun" {
		t.Fatalf("weekday options = %v", options)
	}
	weekly := setting(t, r, settings.KeyAIWeeklyDigestAt)
	if weekly["group"] != "ai" || weekly["kind"] != "time" || weekly["label"] != "每周汇总发送时间" || weekly["value"] != "09:30" || weekly["default"] != "09:30" || weekly["is_default"] != true {
		t.Fatalf("weekly digest = %v", weekly)
	}
}

func TestAIOffDutyNowRedirectSetting(t *testing.T) {
	s := open(t)
	r := s.Call(t, s.Owner, "get_settings", map[string]any{}, 200)
	got := setting(t, r, settings.KeyAIOffDutyNowRedirect)
	if got["group"] != "ai" || got["kind"] != "choice" || got["label"] != "不在班收件人的立即通知" {
		t.Fatalf("off-duty redirect = %v", got)
	}
	if got["value"] != "same_position_then_manager" || got["default"] != "same_position_then_manager" || got["is_default"] != true {
		t.Fatalf("off-duty redirect default = %v, want same_position_then_manager", got)
	}
	want := []struct {
		value string
		label string
	}{
		{"same_position_then_manager", "转当班同岗位，无则转店长"},
		{"manager", "转当班店长"},
		{"off", "不转送"},
	}
	options := got["options"].([]any)
	if len(options) != len(want) {
		t.Fatalf("off-duty redirect options = %v, want %d", options, len(want))
	}
	for i, tc := range want {
		option := options[i].(map[string]any)
		if option["value"] != tc.value || option["label"] != tc.label {
			t.Fatalf("option %d = %v, want %s/%s", i, option, tc.value, tc.label)
		}
	}
	if bad := s.change(s.owner, settings.KeyAIOffDutyNowRedirect, "invalid", day(0), 409); bad.Detail() != "不在班收件人的立即通知的做法无效" {
		t.Fatal(bad)
	}
	for _, tc := range want {
		s.change(s.owner, settings.KeyAIOffDutyNowRedirect, tc.value, day(0), 200)
		s.inTenant(func(ctx context.Context, q *dbgen.Queries) error {
			rules, err := settings.Effective(ctx, q, s.Res.StoreID, settings.Date(time.Now()))
			if err != nil {
				return err
			}
			if mode := rules.AIOffDutyNowRedirect(); mode != tc.value {
				t.Errorf("AIOffDutyNowRedirect() = %s, want %s", mode, tc.value)
			}
			return nil
		})
	}
}

func TestAIRevisitSettings(t *testing.T) {
	s := open(t)
	r := s.Call(t, s.Owner, "get_settings", map[string]any{}, 200)
	at := setting(t, r, settings.KeyAIRevisitListAt)
	if at["group"] != "ai" || at["kind"] != "time" || at["label"] != "回访清单生成时间" || at["value"] != "09:30" || at["is_default"] != true {
		t.Fatalf("revisit list at = %v", at)
	}
	cases := []struct {
		key      string
		def      float64
		min, max float64
		label    string
		badAbove int
	}{
		{settings.KeyAIRevisitLapsedDays, 60, 1, 3650, "流失判定天数", 3651},
		{settings.KeyAIRevisitCardIdleDays, 14, 0, 365, "有余量卡顾客未到店天数", 366},
		{settings.KeyAIRevisitCooldownDays, 30, 0, 365, "回访冷却天数", 366},
		{settings.KeyAIRevisitPerStaff, 3, 0, 20, "每员工每日回访人数", 21},
	}
	for _, tc := range cases {
		got := setting(t, r, tc.key)
		if got["group"] != "ai" || got["kind"] != "integer" || got["label"] != tc.label || got["hint"] == "" {
			t.Fatalf("%s = %v", tc.key, got)
		}
		if got["value"] != tc.def || got["default"] != tc.def || got["min"] != tc.min || got["max"] != tc.max || got["is_default"] != true {
			t.Fatalf("%s = %v", tc.key, got)
		}
		if bad := s.change(s.owner, tc.key, tc.badAbove, day(0), 409); bad.Detail() == "" {
			t.Fatal(bad)
		}
	}
	if bad := s.change(s.owner, settings.KeyAIRevisitListAt, "9点半", day(0), 409); bad.Detail() != "回访清单生成时间的格式是 \"HH:MM\"" {
		t.Fatal(bad)
	}
	s.change(s.owner, settings.KeyAIRevisitListAt, "10:15", day(0), 200)
	s.change(s.owner, settings.KeyAIRevisitLapsedDays, 90, day(0), 200)
	s.change(s.owner, settings.KeyAIRevisitCooldownDays, 0, day(0), 200)
	s.change(s.owner, settings.KeyAIRevisitPerStaff, 0, day(0), 200)
	s.change(s.owner, settings.KeyAIRevisitCardIdleDays, 7, day(0), 200)
	s.inTenant(func(ctx context.Context, q *dbgen.Queries) error {
		rules, err := settings.Effective(ctx, q, s.Res.StoreID, settings.Date(time.Now()))
		if err != nil {
			return err
		}
		if rules.AIRevisitListAt() != "10:15" || rules.AIRevisitLapsedDays() != 90 || rules.AIRevisitCooldownDays() != 0 || rules.AIRevisitPerStaff() != 0 || rules.AIRevisitCardIdleDays() != 7 {
			t.Errorf("revisit rules = %s %d %d %d", rules.AIRevisitListAt(), rules.AIRevisitLapsedDays(), rules.AIRevisitCooldownDays(), rules.AIRevisitPerStaff())
		}
		return nil
	})
}

func TestAIPayrollPrecheckSettings(t *testing.T) {
	s := open(t)
	r := s.Call(t, s.Owner, "get_settings", map[string]any{}, 200)
	at := setting(t, r, settings.KeyAIPayrollPrecheckAt)
	if at["group"] != "ai" || at["kind"] != "time" || at["label"] != "工资锁定前检查时间" || at["value"] != "10:00" || at["is_default"] != true {
		t.Fatalf("precheck at = %v", at)
	}
	days := setting(t, r, settings.KeyAIPayrollPrecheckDays)
	if days["group"] != "ai" || days["kind"] != "integer" || days["label"] != "工资锁定前提醒提前天数" || days["hint"] == "" {
		t.Fatalf("precheck days = %v", days)
	}
	if days["value"] != float64(2) || days["default"] != float64(2) || days["min"] != float64(0) || days["max"] != float64(10) || days["is_default"] != true {
		t.Fatalf("precheck days = %v", days)
	}
	if bad := s.change(s.owner, settings.KeyAIPayrollPrecheckDays, 11, day(0), 409); bad.Detail() == "" {
		t.Fatal(bad)
	}
	if bad := s.change(s.owner, settings.KeyAIPayrollPrecheckDays, -1, day(0), 409); bad.Detail() == "" {
		t.Fatal(bad)
	}
	if bad := s.change(s.owner, settings.KeyAIPayrollPrecheckAt, "10点", day(0), 409); bad.Detail() != "工资锁定前检查时间的格式是 \"HH:MM\"" {
		t.Fatal(bad)
	}
	s.change(s.owner, settings.KeyAIPayrollPrecheckAt, "08:45", day(0), 200)
	s.change(s.owner, settings.KeyAIPayrollPrecheckDays, 0, day(0), 200)
	s.inTenant(func(ctx context.Context, q *dbgen.Queries) error {
		rules, err := settings.Effective(ctx, q, s.Res.StoreID, settings.Date(time.Now()))
		if err != nil {
			return err
		}
		if rules.AIPayrollPrecheckAt() != "08:45" || rules.AIPayrollPrecheckDays() != 0 {
			t.Errorf("precheck rules = %s %d", rules.AIPayrollPrecheckAt(), rules.AIPayrollPrecheckDays())
		}
		return nil
	})
}

func TestAIDailyCostLimitRejectsOutOfRange(t *testing.T) {
	s := open(t)
	for _, value := range []int{-1, 1000001} {
		r := s.Call(t, s.Owner, "change_setting", map[string]any{"key": settings.KeyAIDailyCostLimitYuan, "value": value, "effective_from": "2026-12-31"}, 409)
		if want := "AI 每日费用上限须为 0 到 1000000 的整数"; r.Detail() != want {
			t.Fatalf("value %d: detail = %q, want %q", value, r.Detail(), want)
		}
	}
	s.Call(t, s.Owner, "change_setting", map[string]any{"key": settings.KeyAIDailyCostLimitYuan, "value": 0, "effective_from": "2026-12-31"}, 200)
}

// 运行护栏的设置越界时拒绝，说明里写明范围；边界值本身可以存。
func TestAIRunGuardSettingsRejectOutOfRangeValues(t *testing.T) {
	s := open(t)
	cases := []struct {
		key      string
		min, max int
		label    string
	}{
		{settings.KeyAIWrapUpMarginSeconds, 10, 60, "AI 运行收尾提前秒数"},
		{settings.KeyAIBudgetStoreRunCents, 0, 100000, "门店 AI 单次运行费用上限"},
		{settings.KeyAIBudgetStaffRunCents, 0, 100000, "员工 AI 单次运行费用上限"},
		{settings.KeyAIBudgetConversationCents, 0, 100000, "员工 AI 单次回答费用上限"},
		{settings.KeyAIBudgetSubRunCents, 0, 100000, "AI 子运行费用上限"},
		{settings.KeyAIDelegateHintReads, 1, 50, "子运行提醒的直接查询次数"},
		{settings.KeyAIBrowseDailyPages, 1, 5000, "AI 每日商家后台浏览页数上限"},
	}
	for _, tc := range cases {
		want := fmt.Sprintf("%s须为 %d 到 %d 的整数", tc.label, tc.min, tc.max)
		if tc.min > 0 {
			if bad := s.change(s.owner, tc.key, tc.min-1, day(0), 409); bad.Detail() != want {
				t.Fatalf("%s below the minimum: %v", tc.key, bad.Detail())
			}
		}
		if bad := s.change(s.owner, tc.key, tc.max+1, day(0), 409); bad.Detail() != want {
			t.Fatalf("%s above the maximum: %v", tc.key, bad.Detail())
		}
		s.change(s.owner, tc.key, tc.min, day(0), 200)
		s.change(s.owner, tc.key, tc.max, day(0), 200)
	}
}
