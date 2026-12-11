package storeai_test

import (
	"strings"
	"testing"
	"time"
)

// 行业趋势采集的告警（#641 接进 #638）：登录失效马上提醒，其他错误累计到 5 次才提醒。

func (e *alertEnv) trendCall(t *testing.T, platform, outcome string, at time.Time) {
	t.Helper()
	e.exec(t, `INSERT INTO trend_calls (tenant_id,store_id,platform,kind,target,outcome,called_at) VALUES ($1,$2,$3,'keyword','挑染',$4,$5)`,
		e.shop.Res.TenantID, e.shop.Res.StoreID, platform, outcome, at)
}

func TestTrendLoginExpiredAlertsOnceAndClearsAfterRecovery(t *testing.T) {
	env := newAlertEnv(t)
	env.tick(t, alertDay1, 11)
	env.requireAlerts(t, 0)
	env.trendCall(t, "xiaohongshu", "login_expired", at(alertDay1, 11, 30))
	env.tick(t, alertDay1, 12)
	bodies := env.requireAlerts(t, 1)
	if !strings.Contains(bodies[0], "小红书") || !strings.Contains(bodies[0], "重新登录") {
		t.Fatalf("alert = %s", bodies[0])
	}
	// 还没处理：不重复提醒。
	env.tick(t, alertDay1, 13)
	env.requireAlerts(t, 1)
	if !env.states(t, env.shop.Res.StoreID)["trend_login:xiaohongshu"] {
		t.Fatalf("states = %v", env.states(t, env.shop.Res.StoreID))
	}
	// 重新登录后这个平台的最近一次调用成功了：告警恢复。
	env.trendCall(t, "xiaohongshu", "ok", at(alertDay1, 13, 30))
	env.tick(t, alertDay1, 14)
	if env.states(t, env.shop.Res.StoreID)["trend_login:xiaohongshu"] {
		t.Fatalf("states = %v", env.states(t, env.shop.Res.StoreID))
	}
}

func TestTrendErrorsAlertNeedsFiveInAWeek(t *testing.T) {
	env := newAlertEnv(t)
	for i := range 4 {
		env.trendCall(t, "douyin", "error", at(alertDay1, 10, 30+i))
	}
	env.tick(t, alertDay1, 11)
	env.requireAlerts(t, 0)
	env.trendCall(t, "douyin", "error", at(alertDay1, 11, 30))
	env.tick(t, alertDay1, 12)
	bodies := env.requireAlerts(t, 1)
	if !strings.Contains(bodies[0], "5 次") || !strings.Contains(bodies[0], "行业趋势") {
		t.Fatalf("alert = %s", bodies[0])
	}
}

// 登录失效不算「其他错误」：只出登录那一条，不凑出错误次数的提醒。
func TestTrendLoginExpiryDoesNotCountAsAnError(t *testing.T) {
	env := newAlertEnv(t)
	for i := range 6 {
		env.trendCall(t, "xiaohongshu", "login_expired", at(alertDay1, 10, 30+i))
	}
	env.tick(t, alertDay1, 11)
	bodies := env.requireAlerts(t, 1)
	if strings.Contains(bodies[0], "出错多") {
		t.Fatalf("alert = %s", bodies[0])
	}
}
