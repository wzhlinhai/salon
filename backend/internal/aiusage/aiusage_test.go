package aiusage_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/aiusage"
	"github.com/wzhlinhai/salon/backend/internal/db"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/dbtest"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/optest"
	"github.com/wzhlinhai/salon/backend/internal/settings"
)

func ptr(v int64) *int64 { return &v }

func at(day string, hour, minute int) time.Time {
	d, err := time.ParseInLocation(settings.DateLayout, day, settings.Location)
	if err != nil {
		panic(err)
	}
	return time.Date(d.Year(), d.Month(), d.Day(), hour, minute, 0, 0, settings.Location)
}

func insert(t *testing.T, shop *optest.Shop, call ai.ModelCall) {
	t.Helper()
	call.TenantID, call.StoreID = shop.Res.TenantID, shop.Res.StoreID
	if call.Model == "" {
		call.Model = "deepseek-flash"
	}
	if call.RunKind == "" {
		call.RunKind = ai.RunKindChat
	}
	err := db.InTenant(context.Background(), shop.Pool, shop.Res.TenantID, func(q *dbgen.Queries) error {
		return aiusage.Insert(context.Background(), q, call)
	})
	if err != nil {
		t.Fatal(err)
	}
}

func okCall(calledAt time.Time, input, cached, output *int64) ai.ModelCall {
	return ai.ModelCall{CalledAt: calledAt, OK: true, Usage: &ai.Usage{InputTokens: input, CachedInputTokens: cached, OutputTokens: output}}
}

func summaryOf(t *testing.T, shop *optest.Shop, now time.Time, prices aiusage.Prices) *aiusage.UsageSummary {
	t.Helper()
	var out *aiusage.UsageSummary
	err := db.InTenant(context.Background(), shop.Pool, shop.Res.TenantID, func(q *dbgen.Queries) error {
		caller := ops.Caller{TenantID: shop.Res.TenantID, StoreID: shop.Res.StoreID, StaffID: shop.Res.OwnerID}
		var err error
		out, err = aiusage.Summarize(context.Background(), ops.Env{Now: now, Caller: caller, Q: q}, prices)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestSummaryWindowIsSevenBusinessDays(t *testing.T) {
	shop := optest.OpenShop(t)
	now := at("2026-11-27", 12, 0)
	start := time.Time{}
	err := db.InTenant(context.Background(), shop.Pool, shop.Res.TenantID, func(q *dbgen.Queries) error {
		var err error
		// 第一个营业日（11-21）从 11-20 的结束时刻起。
		start, err = settings.BusinessDayDeadline(context.Background(), q, shop.Res.StoreID, at("2026-11-20", 0, 0))
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	insert(t, shop, okCall(start.Add(-time.Minute), ptr(1000), ptr(0), ptr(100))) // 第 8 天，不算
	insert(t, shop, okCall(start, ptr(10), ptr(0), ptr(1)))                       // 第 7 天，算
	insert(t, shop, okCall(now, ptr(20), ptr(0), ptr(2)))                         // 今天
	got := summaryOf(t, shop, now, nil)
	if len(got.Days) != 7 || got.Days[0].Day != "2026-11-27" || got.Days[6].Day != "2026-11-21" {
		t.Fatalf("days = %+v", got.Days)
	}
	if got.Total.Calls != 2 || got.Total.InputTokens != 30 || got.Total.OutputTokens != 3 {
		t.Fatalf("total = %+v", got.Total)
	}
	if got.Days[0].Calls != 1 || got.Days[6].Calls != 1 || got.Days[3].Calls != 0 {
		t.Fatalf("days = %+v", got.Days)
	}
}

func TestSummaryCacheRateUnknownTokensAndRunKinds(t *testing.T) {
	shop := optest.OpenShop(t)
	now := at("2026-11-27", 12, 0)
	insert(t, shop, okCall(now, ptr(1000), ptr(600), ptr(50)))
	insert(t, shop, okCall(now, ptr(1000), ptr(200), ptr(50)))
	unknown := ai.ModelCall{CalledAt: now, OK: true, RunKind: ai.RunKindClassifier}
	insert(t, shop, unknown)
	// 输入未知时，即使服务商给了缓存命中数也不能进合计，否则命中数会大于输入数。
	insert(t, shop, okCall(now, nil, ptr(500), nil))
	failed := ai.ModelCall{CalledAt: now, OK: false, Error: "timeout", RunKind: ai.RunKindDigest}
	insert(t, shop, failed)
	got := summaryOf(t, shop, now, nil)
	total := got.Total
	if total.Calls != 5 || total.Failures != 1 || total.InputTokens != 2000 || total.CachedInputTokens != 800 || total.OutputTokens != 100 {
		t.Fatalf("total = %+v", total)
	}
	if total.CacheHitRate == nil || *total.CacheHitRate != 0.4 {
		t.Fatalf("cache hit rate = %v", total.CacheHitRate)
	}
	if total.EstimatedCost != nil {
		t.Fatalf("no price configured, cost = %v", *total.EstimatedCost)
	}
	kinds := map[string]aiusage.UsageFigures{}
	for _, kind := range got.ByRunKind {
		kinds[kind.RunKind] = kind.UsageFigures
	}
	if kinds["classifier"].Calls != 1 || kinds["classifier"].InputTokens != 0 || kinds["classifier"].CacheHitRate != nil {
		t.Fatalf("classifier = %+v", kinds["classifier"])
	}
	if kinds["digest"].Failures != 1 || kinds["chat"].Calls != 3 || len(got.Days[0].ByRunKind) != 3 {
		t.Fatalf("kinds = %+v day = %+v", kinds, got.Days[0].ByRunKind)
	}
	if got.Days[1].CacheHitRate != nil || got.Days[1].EstimatedCost != nil || got.Days[1].Calls != 0 {
		t.Fatalf("empty day = %+v", got.Days[1])
	}
}

func TestSummaryCostFollowsConfiguredPrice(t *testing.T) {
	shop := optest.OpenShop(t)
	now := at("2026-11-27", 12, 0)
	insert(t, shop, okCall(now, ptr(1_000_000), ptr(400_000), ptr(500_000)))
	other := okCall(now, ptr(1_000_000), ptr(0), ptr(0))
	other.Model = "unpriced"
	insert(t, shop, other)
	prices, err := aiusage.ParsePrices("deepseek-flash=1,0.02,2")
	if err != nil {
		t.Fatal(err)
	}
	got := summaryOf(t, shop, now, prices)
	if got.Days[0].ByRunKind[0].EstimatedCost != nil {
		t.Fatal("a run kind that includes an unpriced model must have no cost")
	}
	if got.Total.EstimatedCost != nil {
		t.Fatalf("an unpriced model in the total must hide the cost, got %v", *got.Total.EstimatedCost)
	}
	// 只剩有单价的模型时，花费按缓存价和输入价分别算：0.6*1 + 0.4*0.02 + 0.5*2 = 1.608。
	shop = optest.OpenShop(t)
	insert(t, shop, okCall(now, ptr(1_000_000), ptr(400_000), ptr(500_000)))
	// 没返回用量的调用没有花费可算：那一类的花费为空，不是 0，也不拖累合计。
	insert(t, shop, ai.ModelCall{CalledAt: now, OK: true, RunKind: ai.RunKindClassifier})
	got = summaryOf(t, shop, now, prices)
	for _, kind := range got.ByRunKind {
		if kind.RunKind == ai.RunKindClassifier && (kind.EstimatedCost != nil || kind.Calls != 1) {
			t.Fatalf("classifier with unknown tokens = %+v", kind)
		}
	}
	if got.Total.EstimatedCost == nil || *got.Total.EstimatedCost != "1.6080" || got.Days[0].EstimatedCost == nil || *got.Days[0].EstimatedCost != "1.6080" {
		t.Fatalf("total = %+v day = %+v", got.Total, got.Days[0])
	}
}

func TestSummaryOperationNeedsSettingsPermission(t *testing.T) {
	shop := optest.OpenShop(t)
	_, stylist := shop.Hire("小李", "002", "stylist", shop.Role("发型师"))
	denied := shop.HTTPWithToken(t, stylist, "ai_usage_summary", map[string]any{})
	if denied.Status != 403 || denied.Detail() != "permission denied" {
		t.Fatalf("stylist = %d %v", denied.Status, denied.Body)
	}
	shop.SetNow(at("2026-11-27", 12, 0))
	insert(t, shop, okCall(at("2026-11-27", 11, 0), ptr(10), ptr(5), ptr(1)))
	got := shop.HTTPWithToken(t, shop.Owner, "ai_usage_summary", map[string]any{})
	if got.Status != 200 {
		t.Fatalf("owner: %d %v", got.Status, got.Body)
	}
	total := got.Body["total"].(map[string]any)
	if total["calls"] != float64(1) || total["estimated_cost"] != nil {
		t.Fatalf("total = %v", total)
	}
}

func TestModelCallsAreTenantIsolated(t *testing.T) {
	pool := dbtest.NewPool(t)
	tenantA, storeA := dbtest.NewTenant(t, pool, "A")
	tenantB, storeB := dbtest.NewTenant(t, pool, "B")
	call := ai.ModelCall{TenantID: tenantA, StoreID: storeA, Model: "m", RunKind: ai.RunKindChat, CalledAt: time.Now(), OK: true} //nolint:forbidigo // 测试造数据
	if err := db.InTenant(context.Background(), pool, tenantA, func(q *dbgen.Queries) error {
		return aiusage.Insert(context.Background(), q, call)
	}); err != nil {
		t.Fatal(err)
	}
	count := func(tenant uuid.UUID) int {
		tx := dbtest.AppTx(t, pool, tenant)
		var n int
		if err := tx.QueryRow(context.Background(), `SELECT count(*) FROM ai_model_calls`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		dbtest.Rollback(t, tx)
		return n
	}
	if count(tenantA) != 1 || count(tenantB) != 0 {
		t.Fatalf("A sees %d, B sees %d", count(tenantA), count(tenantB))
	}
	// 租户 B 不能替租户 A 写记录。
	foreign := call
	foreign.StoreID = storeB
	err := db.InTenant(context.Background(), pool, tenantB, func(q *dbgen.Queries) error {
		return aiusage.Insert(context.Background(), q, foreign)
	})
	if err == nil {
		t.Fatal("tenant B wrote a row for tenant A")
	}
}

func TestModelCallsRunKindAndErrorLength(t *testing.T) {
	shop := optest.OpenShop(t)
	bad := ai.ModelCall{TenantID: shop.Res.TenantID, StoreID: shop.Res.StoreID, Model: "m", RunKind: "bogus", CalledAt: at("2026-11-27", 9, 0)}
	err := db.InTenant(context.Background(), shop.Pool, shop.Res.TenantID, func(q *dbgen.Queries) error {
		return aiusage.Insert(context.Background(), q, bad)
	})
	if err == nil || !strings.Contains(err.Error(), "run_kind") {
		t.Fatalf("unknown run_kind accepted: %v", err)
	}
	long := ai.ModelCall{CalledAt: at("2026-11-27", 9, 0), Error: strings.Repeat("错", 500)}
	insert(t, shop, long)
	tx := dbtest.AppTx(t, shop.Pool, shop.Res.TenantID)
	var stored string
	var model string
	if err := tx.QueryRow(context.Background(), `SELECT error, model FROM ai_model_calls`).Scan(&stored, &model); err != nil {
		t.Fatal(err)
	}
	dbtest.Rollback(t, tx)
	if len([]rune(stored)) != 200 || model != "deepseek-flash" {
		t.Fatalf("stored %d runes, model %q", len([]rune(stored)), model)
	}
	// 越过 CHECK 直接写 201 字也要被表拒绝。
	tx = dbtest.AppTx(t, shop.Pool, shop.Res.TenantID)
	_, err = tx.Exec(context.Background(), `INSERT INTO ai_model_calls (tenant_id,store_id,called_at,model,run_kind,latency_ms,ok,error) VALUES ($1,$2,now(),'m','chat',1,false,$3)`,
		shop.Res.TenantID, shop.Res.StoreID, strings.Repeat("x", 201))
	dbtest.Rollback(t, tx)
	if err == nil {
		t.Fatal("201 character error accepted by the table")
	}
}

func TestInsertTreatsBadUsageAsUnknown(t *testing.T) {
	shop := optest.OpenShop(t)
	insert(t, shop, okCall(at("2026-11-27", 9, 0), ptr(-1), ptr(50), ptr(-5)))
	insert(t, shop, okCall(at("2026-11-27", 9, 1), ptr(10), ptr(50), ptr(1)))
	tx := dbtest.AppTx(t, shop.Pool, shop.Res.TenantID)
	rows, err := tx.Query(context.Background(), `SELECT input_tokens, cached_input_tokens, output_tokens FROM ai_model_calls ORDER BY called_at`)
	if err != nil {
		t.Fatal(err)
	}
	type row struct{ in, cached, out *int64 }
	got, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (row, error) {
		var x row
		return x, r.Scan(&x.in, &x.cached, &x.out)
	})
	dbtest.Rollback(t, tx)
	if err != nil || len(got) != 2 {
		t.Fatal(err, got)
	}
	if got[0].in != nil || got[0].out != nil || got[0].cached == nil {
		t.Fatalf("negative values must become unknown: %+v", got[0])
	}
	if *got[1].cached != 10 {
		t.Fatalf("cached must not exceed input, got %d", *got[1].cached)
	}
}
