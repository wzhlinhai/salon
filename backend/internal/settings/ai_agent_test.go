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
		{settings.KeyAICouponLinkWaitMinutes, 30, 5, 240, "团购券核销后多久查关联"},
		{settings.KeyAIHandoverRemindMinutes, 30, 5, 240, "交办多久没处理再提醒"},
		{settings.KeyAIHandoverManagerMarginMinutes, 15, 0, 120, "交办离时限多久交店长"},
		{settings.KeyAIHandoverMaxReminders, 3, 1, 20, "交办没处理最多提醒几次"},
		{settings.KeyAIDailyCostLimitYuan, 100, 0, 1000000, "AI 每天最多花多少钱"},
		{settings.KeyAIWrapUpMarginSeconds, 60, 10, 60, "AI 运行离期限多久开始收尾"},
		{settings.KeyAIBudgetStoreRunCents, 300, 0, 100000, "门店 AI 一次运行最多花多少钱"},
		{settings.KeyAIBudgetStaffRunCents, 200, 0, 100000, "员工 AI 一次运行最多花多少钱"},
		{settings.KeyAIBudgetConversationCents, 300, 0, 100000, "员工 AI 对话一次回答最多花多少钱"},
		{settings.KeyAIBudgetSubRunCents, 100, 0, 100000, "AI 一个子运行最多花多少钱"},
		{settings.KeyAIDelegateHintReads, 5, 1, 50, "门店 AI 直接查几次后提醒派子运行"},
		{settings.KeyAIBrowseDailyPages, 200, 1, 5000, "AI 每天最多翻多少页商家后台"},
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
	if daily["group"] != "ai" || daily["kind"] != "time" || daily["label"] != "当日汇总几点发" || daily["value"] != "09:30" || daily["default"] != "09:30" || daily["is_default"] != true {
		t.Fatalf("daily digest = %v", daily)
	}
	weekday := setting(t, r, settings.KeyAIWeeklyDigestWeekday)
	if weekday["group"] != "ai" || weekday["kind"] != "choice" || weekday["label"] != "每周汇总星期几发" || weekday["value"] != "mon" || weekday["default"] != "mon" || weekday["is_default"] != true {
		t.Fatalf("weekly weekday = %v", weekday)
	}
	options := weekday["options"].([]any)
	if len(options) != 7 || options[0].(map[string]any)["value"] != "mon" || options[6].(map[string]any)["value"] != "sun" {
		t.Fatalf("weekday options = %v", options)
	}
	weekly := setting(t, r, settings.KeyAIWeeklyDigestAt)
	if weekly["group"] != "ai" || weekly["kind"] != "time" || weekly["label"] != "每周汇总几点发" || weekly["value"] != "09:30" || weekly["default"] != "09:30" || weekly["is_default"] != true {
		t.Fatalf("weekly digest = %v", weekly)
	}
}

func TestAIOffDutyNowRedirectSetting(t *testing.T) {
	s := open(t)
	r := s.Call(t, s.Owner, "get_settings", map[string]any{}, 200)
	got := setting(t, r, settings.KeyAIOffDutyNowRedirect)
	if got["group"] != "ai" || got["kind"] != "choice" || got["label"] != "不在班的人收到立即通知" {
		t.Fatalf("off-duty redirect = %v", got)
	}
	if got["value"] != "same_position_then_manager" || got["default"] != "same_position_then_manager" || got["is_default"] != true {
		t.Fatalf("off-duty redirect default = %v, want same_position_then_manager", got)
	}
	want := []struct {
		value string
		label string
	}{
		{"same_position_then_manager", "当班同岗位，没有就交店长"},
		{"manager", "只交当班店长"},
		{"off", "不改送"},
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
	if bad := s.change(s.owner, settings.KeyAIOffDutyNowRedirect, "invalid", day(0), 409); bad.Detail() != "不在班的人收到立即通知的做法无效" {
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
	if at["group"] != "ai" || at["kind"] != "time" || at["label"] != "回访清单几点出" || at["value"] != "09:30" || at["is_default"] != true {
		t.Fatalf("revisit list at = %v", at)
	}
	cases := []struct {
		key      string
		def      float64
		min, max float64
		label    string
		badAbove int
	}{
		{settings.KeyAIRevisitLapsedDays, 60, 1, 3650, "多少天没来算好久没来", 3651},
		{settings.KeyAIRevisitCardIdleDays, 14, 0, 365, "卡里有余量的顾客多少天没来才列", 366},
		{settings.KeyAIRevisitCooldownDays, 30, 0, 365, "回访过的顾客多久不再列", 366},
		{settings.KeyAIRevisitPerStaff, 3, 0, 20, "每位员工每天回访几位", 21},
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
	if bad := s.change(s.owner, settings.KeyAIRevisitListAt, "9点半", day(0), 409); bad.Detail() != "回访清单几点出的格式是 \"HH:MM\"" {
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
	if at["group"] != "ai" || at["kind"] != "time" || at["label"] != "工资锁定前检查几点做" || at["value"] != "10:00" || at["is_default"] != true {
		t.Fatalf("precheck at = %v", at)
	}
	days := setting(t, r, settings.KeyAIPayrollPrecheckDays)
	if days["group"] != "ai" || days["kind"] != "integer" || days["label"] != "工资自动锁定前几天提醒检查" || days["hint"] == "" {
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
	if bad := s.change(s.owner, settings.KeyAIPayrollPrecheckAt, "10点", day(0), 409); bad.Detail() != "工资锁定前检查几点做的格式是 \"HH:MM\"" {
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
		if want := "AI 每天最多花多少钱须为 0 到 1000000 的整数"; r.Detail() != want {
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
		{settings.KeyAIWrapUpMarginSeconds, 10, 60, "AI 运行离期限多久开始收尾"},
		{settings.KeyAIBudgetStoreRunCents, 0, 100000, "门店 AI 一次运行最多花多少钱"},
		{settings.KeyAIBudgetStaffRunCents, 0, 100000, "员工 AI 一次运行最多花多少钱"},
		{settings.KeyAIBudgetConversationCents, 0, 100000, "员工 AI 对话一次回答最多花多少钱"},
		{settings.KeyAIBudgetSubRunCents, 0, 100000, "AI 一个子运行最多花多少钱"},
		{settings.KeyAIDelegateHintReads, 1, 50, "门店 AI 直接查几次后提醒派子运行"},
		{settings.KeyAIBrowseDailyPages, 1, 5000, "AI 每天最多翻多少页商家后台"},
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
