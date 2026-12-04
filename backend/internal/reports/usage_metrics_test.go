package reports_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/aiusage"
	"github.com/wzhlinhai/salon/backend/internal/db"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/dbtest"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/optest"
	"github.com/wzhlinhai/salon/backend/internal/settings"
)

var usageArgs = map[string]any{"from": "2026-11-02", "to": "2026-11-04"}

func usageAt(day string, hour, minute int) time.Time {
	d, err := time.ParseInLocation(settings.DateLayout, day, settings.Location)
	if err != nil {
		panic(err)
	}
	return time.Date(d.Year(), d.Month(), d.Day(), hour, minute, 0, 0, settings.Location)
}

func (f *fixture) insertDraft(storeID uuid.UUID, operation, status, day string, expiresAt time.Time) {
	f.t.Helper()
	tx := dbtest.AppTx(f.t, f.Pool, f.Res.TenantID)
	dbtest.Exec(f.t, tx, `INSERT INTO ai_drafts (tenant_id,store_id,initiator,operation,utterance,params,original_params,summary,status,business_date,expires_at,created_at)
		VALUES ($1,$2,$3,$4,'口述','{}','{}','摘要',$5,$6,$7,$7)`, f.Res.TenantID, storeID, f.Res.OwnerID, operation, status, day, expiresAt)
	dbtest.Commit(f.t, tx)
}

func (f *fixture) insertTurn(storeID uuid.UUID, at time.Time, firstMs *int32, totalMs, calls int32, ok bool) {
	f.t.Helper()
	tx := dbtest.AppTx(f.t, f.Pool, f.Res.TenantID)
	dbtest.Exec(f.t, tx, `INSERT INTO ai_chat_turns (tenant_id,store_id,conversation_id,started_at,first_reply_ms,total_ms,model_calls,ok) VALUES ($1,$2,$3,$4,$5,$6,$7,$8)`,
		f.Res.TenantID, storeID, uuid.New(), at, firstMs, totalMs, calls, ok)
	dbtest.Commit(f.t, tx)
}

func (f *fixture) insertCall(storeID uuid.UUID, kind string, at time.Time, input, cached, output *int64, ok bool) {
	f.t.Helper()
	call := ai.ModelCall{TenantID: f.Res.TenantID, StoreID: storeID, Model: "test-model", RunKind: kind, CalledAt: at, OK: ok}
	if input != nil || output != nil {
		call.Usage = &ai.Usage{InputTokens: input, CachedInputTokens: cached, OutputTokens: output}
	}
	err := db.InTenant(context.Background(), f.Pool, f.Res.TenantID, func(q *dbgen.Queries) error {
		return aiusage.Insert(context.Background(), q, call)
	})
	if err != nil {
		f.t.Fatal(err)
	}
}

// httpChannels 只含 HTTP：get_usage_metrics 不向 AI 开放（AINone），AI 通道下它不存在。
func (f *fixture) httpChannels() []optest.Channel {
	var out []optest.Channel
	for _, ch := range f.Channels() {
		if ch.Name == "http" {
			out = append(out, ch)
		}
	}
	return out
}

// 权限、日期范围和 AI 通道：要 report.view；范围校验；不向 AI 开放。
func TestUsageMetricsAccess(t *testing.T) {
	f := open(t)
	owner := f.MustCaller(f.Owner)
	denied := owner
	denied.Permissions = map[ops.Permission]ops.Grant{}
	for key, grant := range owner.Permissions {
		if string(key) != "report.view" {
			denied.Permissions[key] = grant
		}
	}
	got := f.HTTP(t, &denied, "get_usage_metrics", usageArgs)
	if got.Status != 403 || got.Detail() != "permission denied" {
		t.Fatalf("%d %q", got.Status, got.Detail())
	}
	for _, tc := range []struct {
		args   map[string]any
		detail string
	}{
		{map[string]any{"from": "2026-01-01", "to": "2026-04-04"}, "查询范围最多 92 天"},
		{map[string]any{"from": "2026-04-04", "to": "2026-01-01"}, "开始营业日不能晚于结束营业日"},
	} {
		got := f.HTTP(t, &owner, "get_usage_metrics", tc.args)
		if got.Status != 409 || got.Detail() != tc.detail {
			t.Fatalf("%d %q", got.Status, got.Detail())
		}
	}
	for _, ch := range f.Channels() {
		if ch.Name == "http" {
			continue
		}
		if got := ch.Call(t, owner, "get_usage_metrics", usageArgs); got.Status != 404 {
			t.Fatalf("%s: %d %v, want not exposed to AI", ch.Name, got.Status, got.Body)
		}
	}
}

func int64p(v int64) *int64 { return &v }
func int32p(v int32) *int32 { return &v }

// 每种草稿结果各一个，按操作分组，范围外的草稿不计；到了期限还标着待确认的算过期。
func TestUsageMetricsDraftOutcomes(t *testing.T) {
	f := open(t)
	now := usageAt("2026-11-05", 12, 0)
	f.SetNow(now)
	future, past := usageAt("2026-11-09", 12, 0), usageAt("2026-11-02", 1, 0)
	store := f.Res.StoreID
	for _, d := range []struct{ op, status, day string }{
		{"open_order", "confirmed", "2026-11-02"}, {"open_order", "confirmed", "2026-11-03"},
		{"open_order", "confirmed_modified", "2026-11-02"}, {"open_order", "rejected", "2026-11-04"}, {"open_order", "rejected", "2026-11-03"},
		{"open_order", "expired", "2026-11-02"}, {"open_order", "confirmed", "2026-10-01"},
		{"create_customer", "confirmed", "2026-11-02"},
	} {
		f.insertDraft(store, d.op, d.status, d.day, future)
	}
	f.insertDraft(store, "create_customer", "pending", "2026-11-02", past)   // 到期还没落库：算过期
	f.insertDraft(store, "create_customer", "pending", "2026-11-03", future) // 还在等
	f.insertDraft(store, "create_customer", "pending", "2026-11-03", now)    // 期限正好是现在：算过期
	other := uuid.New()
	tx := dbtest.AppTx(t, f.Pool, f.Res.TenantID)
	if err := tx.QueryRow(context.Background(), `INSERT INTO stores (tenant_id,name) VALUES ($1,'外店') RETURNING id`, f.Res.TenantID).Scan(&other); err != nil {
		t.Fatal(err)
	}
	dbtest.Commit(t, tx)
	f.insertDraft(other, "open_order", "confirmed", "2026-11-02", future)

	for _, ch := range f.httpChannels() {
		got := ch.Call(t, f.MustCaller(f.Owner), "get_usage_metrics", usageArgs)
		if got.Status != 200 {
			t.Fatal(ch.Name, got)
		}
		drafts := got.Body["drafts"].(map[string]any)
		rows := drafts["rows"].([]any)
		if len(rows) != 2 {
			t.Fatal(ch.Name, rows)
		}
		want := map[string][]float64{ // confirmed, confirmed_modified, rejected, expired, pending, total
			"create_customer": {1, 0, 0, 2, 1, 4},
			"open_order":      {2, 1, 2, 1, 0, 6},
		}
		for _, raw := range rows {
			row := raw.(map[string]any)
			w := want[row["operation"].(string)]
			if row["operation"] == "open_order" && row["title"] != "开单并保存规则快照" {
				t.Fatalf("%s open_order title = %v", ch.Name, row["title"])
			}
			for i, field := range []string{"confirmed", "confirmed_modified", "rejected", "expired", "pending", "total"} {
				if row[field].(float64) != w[i] {
					t.Fatalf("%s %s %s = %v, want %v: %v", ch.Name, row["operation"], field, row[field], w[i], row)
				}
			}
		}
		if rows[0].(map[string]any)["operation"] != "create_customer" {
			t.Fatalf("rows not ordered by operation: %v", rows)
		}
		total := drafts["total"].(map[string]any)
		if total["confirmed"].(float64) != 3 || total["confirmed_modified"].(float64) != 1 || total["rejected"].(float64) != 2 || total["expired"].(float64) != 3 || total["pending"].(float64) != 1 || total["total"].(float64) != 10 {
			t.Fatal(ch.Name, total)
		}
	}
}

// 多张单的中位数和 p90 按结账营业日算；补录单、撤单不计；没有单的日子返回单数 0 和空值。
func TestUsageMetricsCheckoutDurations(t *testing.T) {
	f := open(t)
	customer := f.customer("顾客甲", "13800000071", nil)
	run := func(day string, seconds ...int) {
		for _, s := range seconds {
			start := usageAt(day, 10, 0)
			f.SetNow(start)
			order := f.order(customer, []uuid.UUID{f.staffA}, true, "female", f.item)
			f.SetNow(start.Add(time.Duration(s) * time.Second))
			f.checkout(order, payment("cash", "100"))
		}
	}
	run("2026-11-02", 600, 1200, 1800, 2400, 6000)
	run("2026-11-03", 300, 900)
	// 补录单和撤单不计。
	f.SetNow(usageAt("2026-11-03", 11, 0))
	backfill := f.backfillOrder(customer, []uuid.UUID{f.staffA}, true, "female", "2026-11-02", f.item)
	f.checkout(backfill, payment("cash", "100"))
	voided := f.order(customer, []uuid.UUID{f.staffA}, true, "female", f.item)
	f.SetNow(usageAt("2026-11-03", 11, 5))
	voidedItem := f.checkout(voided, payment("cash", "100"))
	f.call("void_order", map[string]any{"order_id": voidedItem["id"], "reason": "录入错误"}, 200)

	for _, ch := range f.httpChannels() {
		got := ch.Call(t, f.MustCaller(f.Owner), "get_usage_metrics", usageArgs)
		if got.Status != 200 {
			t.Fatal(ch.Name, got)
		}
		d := got.Body["checkout_durations"].(map[string]any)
		days := d["days"].([]any)
		if len(days) != 3 {
			t.Fatal(ch.Name, days)
		}
		for i, w := range []struct {
			day         string
			orders      float64
			median, p90 any
		}{
			{"2026-11-02", 5, 1800.0, 4560.0},
			{"2026-11-03", 2, 600.0, 840.0},
			{"2026-11-04", 0, nil, nil},
		} {
			row := days[i].(map[string]any)
			if row["day"] != w.day || row["orders"].(float64) != w.orders || row["median_seconds"] != w.median || row["p90_seconds"] != w.p90 {
				t.Fatalf("%s day %d = %v, want %+v", ch.Name, i, row, w)
			}
		}
		total := d["total"].(map[string]any)
		if total["orders"].(float64) != 7 || total["median_seconds"].(float64) != 1200 || total["p90_seconds"].(float64) != 3840 {
			t.Fatal(ch.Name, total)
		}
	}
	// 没有任何单的范围：整体也是空值。
	empty := f.call("get_usage_metrics", map[string]any{"from": "2026-12-01", "to": "2026-12-01"}, 200)["checkout_durations"].(map[string]any)["total"].(map[string]any)
	if empty["orders"].(float64) != 0 || empty["median_seconds"] != nil || empty["p90_seconds"] != nil {
		t.Fatal(empty)
	}
}

// 结账时刻取操作的当前时刻（env.Now），不取数据库时钟，开发时钟下彩排的用时才对。
func TestCheckoutAtFollowsOperationClock(t *testing.T) {
	f := open(t)
	customer := f.customer("顾客甲", "13800000072", nil)
	start := usageAt("2026-11-02", 15, 0)
	f.SetNow(start)
	order := f.order(customer, []uuid.UUID{f.staffA}, true, "female", f.item)
	f.SetNow(start.Add(25 * time.Minute))
	f.checkout(order, payment("cash", "100"))
	var at time.Time
	if err := f.Pool.QueryRow(context.Background(), `SELECT c.at FROM checkouts c JOIN orders o ON o.checkout_id = c.id WHERE o.id = $1`, order["id"]).Scan(&at); err != nil {
		t.Fatal(err)
	}
	if !at.Equal(start.Add(25 * time.Minute)) {
		t.Fatalf("checkouts.at = %s, want %s", at, start.Add(25*time.Minute))
	}
}

// 对话延迟只统计成功的运行（失败的只计次数），token 按运行种类汇总；范围外的不计。
func TestUsageMetricsAI(t *testing.T) {
	f := open(t)
	store := f.Res.StoreID
	f.insertTurn(store, usageAt("2026-11-02", 9, 0), int32p(500), 3000, 2, true)
	f.insertTurn(store, usageAt("2026-11-03", 9, 0), int32p(800), 5000, 3, true)
	f.insertTurn(store, usageAt("2026-11-04", 9, 0), int32p(1100), 9000, 4, true)
	f.insertTurn(store, usageAt("2026-11-04", 10, 0), nil, 30000, 1, false)
	f.insertTurn(store, usageAt("2026-11-10", 9, 0), int32p(9999), 99999, 9, true)
	f.insertCall(store, ai.RunKindChat, usageAt("2026-11-02", 9, 0), int64p(1000), int64p(400), int64p(200), true)
	f.insertCall(store, ai.RunKindChat, usageAt("2026-11-03", 9, 0), int64p(500), int64p(0), int64p(100), true)
	f.insertCall(store, ai.RunKindChat, usageAt("2026-11-04", 9, 0), nil, nil, nil, false)
	f.insertCall(store, ai.RunKindDelegate, usageAt("2026-11-03", 9, 5), int64p(300), int64p(100), int64p(50), true)
	f.insertCall(store, ai.RunKindChat, usageAt("2026-11-10", 9, 0), int64p(7000), int64p(0), int64p(7000), true)

	for _, ch := range f.httpChannels() {
		got := ch.Call(t, f.MustCaller(f.Owner), "get_usage_metrics", usageArgs)
		if got.Status != 200 {
			t.Fatal(ch.Name, got)
		}
		chat := got.Body["ai"].(map[string]any)["chat"].(map[string]any)
		want := map[string]float64{
			"turns": 4, "failures": 1, "first_reply_median_ms": 800, "first_reply_p90_ms": 1040,
			"total_median_ms": 5000, "total_p90_ms": 8200, "model_calls": 10, "model_calls_median": 3,
		}
		for field, w := range want {
			if chat[field].(float64) != w {
				t.Fatalf("%s chat.%s = %v, want %v: %v", ch.Name, field, chat[field], w, chat)
			}
		}
		usage := got.Body["ai"].(map[string]any)["model_usage"].(map[string]any)
		total := usage["total"].(map[string]any)
		if total["calls"].(float64) != 4 || total["failures"].(float64) != 1 || total["input_tokens"].(float64) != 1800 || total["cached_input_tokens"].(float64) != 500 || total["output_tokens"].(float64) != 350 {
			t.Fatal(ch.Name, total)
		}
		kinds := usage["by_run_kind"].([]any)
		if len(kinds) != 2 {
			t.Fatal(ch.Name, kinds)
		}
		chatKind, delegate := kinds[0].(map[string]any), kinds[1].(map[string]any)
		if chatKind["run_kind"] != "chat" || chatKind["calls"].(float64) != 3 || chatKind["failures"].(float64) != 1 || chatKind["input_tokens"].(float64) != 1500 || chatKind["output_tokens"].(float64) != 300 {
			t.Fatal(ch.Name, chatKind)
		}
		if delegate["run_kind"] != "delegate" || delegate["calls"].(float64) != 1 || delegate["cached_input_tokens"].(float64) != 100 {
			t.Fatal(ch.Name, delegate)
		}
	}
	// 成功的运行但没有首个回复时间（旧数据）：总时长照算，首个回复时间为空而不是 0。
	f.insertTurn(store, usageAt("2026-11-20", 9, 0), nil, 4000, 1, true)
	noFirst := f.call("get_usage_metrics", map[string]any{"from": "2026-11-20", "to": "2026-11-20"}, 200)["ai"].(map[string]any)["chat"].(map[string]any)
	if noFirst["turns"].(float64) != 1 || noFirst["first_reply_median_ms"] != nil || noFirst["first_reply_p90_ms"] != nil || noFirst["total_median_ms"].(float64) != 4000 {
		t.Fatal(noFirst)
	}
	// 范围里没有对话：延迟为空，不是 0。
	empty := f.call("get_usage_metrics", map[string]any{"from": "2026-12-01", "to": "2026-12-01"}, 200)["ai"].(map[string]any)["chat"].(map[string]any)
	if empty["turns"].(float64) != 0 || empty["first_reply_median_ms"] != nil || empty["total_p90_ms"] != nil || empty["model_calls_median"] != nil {
		t.Fatal(empty)
	}
}

// 别家门店（以及别的租户）的数据一条都看不到。
func TestUsageMetricsStoreAndTenantIsolation(t *testing.T) {
	f := open(t)
	customer := f.customer("顾客甲", "13800000073", nil)
	f.SetNow(usageAt("2026-11-02", 10, 0))
	order := f.order(customer, []uuid.UUID{f.staffA}, true, "female", f.item)
	f.SetNow(usageAt("2026-11-02", 10, 10))
	f.checkout(order, payment("cash", "100"))
	f.insertDraft(f.Res.StoreID, "open_order", "confirmed", "2026-11-02", usageAt("2026-11-09", 12, 0))
	f.insertTurn(f.Res.StoreID, usageAt("2026-11-02", 9, 0), int32p(500), 3000, 2, true)
	f.insertCall(f.Res.StoreID, ai.RunKindChat, usageAt("2026-11-02", 9, 0), int64p(10), int64p(0), int64p(10), true)

	owner := f.MustCaller(f.Owner)
	otherStore, otherTenant := owner, owner
	otherStore.StoreID = uuid.New()
	otherTenant.TenantID, otherTenant.StoreID = uuid.New(), uuid.New()
	for name, caller := range map[string]ops.Caller{"other store": otherStore, "other tenant": otherTenant} {
		got := f.HTTP(t, &caller, "get_usage_metrics", usageArgs)
		if got.Status != 200 {
			t.Fatal(name, got)
		}
		body := got.Body
		if rows := body["drafts"].(map[string]any)["rows"].([]any); len(rows) != 0 {
			t.Fatal(name, rows)
		}
		durations := body["checkout_durations"].(map[string]any)
		if total := durations["total"].(map[string]any); total["orders"].(float64) != 0 {
			t.Fatal(name, total)
		}
		for _, day := range durations["days"].([]any) {
			if day.(map[string]any)["orders"].(float64) != 0 {
				t.Fatal(name, day)
			}
		}
		aiBody := body["ai"].(map[string]any)
		if aiBody["chat"].(map[string]any)["turns"].(float64) != 0 || aiBody["model_usage"].(map[string]any)["total"].(map[string]any)["calls"].(float64) != 0 {
			t.Fatal(name, aiBody)
		}
	}
	// 本店能看到。
	own := f.call("get_usage_metrics", usageArgs, 200)
	if own["checkout_durations"].(map[string]any)["total"].(map[string]any)["orders"].(float64) != 1 {
		t.Fatal(own)
	}
}

// 对话和模型调用的窗口是按营业日算的 [起点, 终点)：from 营业日开始的那一刻算，to 营业日结束的那一刻不算。
func TestUsageMetricsAIWindow(t *testing.T) {
	for _, tc := range []struct {
		name, dayEnd string
		args         map[string]any
		at           []time.Time // 依次：开始前一刻、开始时刻、to 营业日结束前一刻、to 营业日结束时刻
		counted      []bool
	}{
		{"midnight", "", usageArgs, []time.Time{usageAt("2026-11-01", 23, 59), usageAt("2026-11-02", 0, 0), usageAt("2026-11-04", 23, 59), usageAt("2026-11-05", 0, 0)}, []bool{false, true, true, false}},
		{"2am", "02:00", map[string]any{"from": "2026-11-04", "to": "2026-11-05"}, []time.Time{usageAt("2026-11-04", 1, 59), usageAt("2026-11-04", 2, 0), usageAt("2026-11-06", 1, 59), usageAt("2026-11-06", 2, 0)}, []bool{false, true, true, false}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := open(t)
			if tc.dayEnd != "" {
				f.call("change_setting", map[string]any{"key": "business_day_end", "value": tc.dayEnd, "effective_from": "2026-11-03"}, 200)
			}
			want := 0
			for i, at := range tc.at {
				f.insertTurn(f.Res.StoreID, at, int32p(100), 1000, 1, true)
				f.insertCall(f.Res.StoreID, ai.RunKindChat, at, int64p(10), int64p(0), int64p(1), true)
				if tc.counted[i] {
					want++
				}
			}
			got := f.call("get_usage_metrics", tc.args, 200)["ai"].(map[string]any)
			turns := got["chat"].(map[string]any)["turns"].(float64)
			calls := got["model_usage"].(map[string]any)["total"].(map[string]any)["calls"].(float64)
			if turns != float64(want) || calls != float64(want) {
				t.Fatalf("turns=%v calls=%v, want %d each", turns, calls, want)
			}
		})
	}
}
