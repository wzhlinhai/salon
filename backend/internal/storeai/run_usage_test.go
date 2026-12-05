package storeai_test

import (
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/aiusage"
	"github.com/wzhlinhai/salon/backend/internal/dbtest"
	"github.com/wzhlinhai/salon/backend/internal/optest"
)

// insertModelCall 直接写一条挂在会话下的模型调用；token 为空表示服务商没返回用量。
func insertModelCall(t *testing.T, shop *optest.Shop, sessionID uuid.UUID, model, runKind string, input, cached, output *int64) {
	t.Helper()
	tx := dbtest.AppTx(t, shop.Pool, shop.Res.TenantID)
	dbtest.Exec(t, tx, `INSERT INTO ai_model_calls (tenant_id, store_id, called_at, model, run_kind, session_id, input_tokens, cached_input_tokens, output_tokens, latency_ms, ok)
		VALUES ($1, $2, now(), $3, $4, $5, $6, $7, $8, 10, true)`,
		shop.Res.TenantID, shop.Res.StoreID, model, runKind, sessionID, input, cached, output)
	dbtest.Commit(t, tx)
}

func usageOf(t *testing.T, runBody map[string]any) map[string]any {
	t.Helper()
	return runBody["usage"].(map[string]any)
}

func TestRunUsageSumsOnlyThisRunsCalls(t *testing.T) {
	shop, now, _, _ := chatShop(t, nil)
	prices, err := aiusage.ParsePrices("flash=1,0.02,2")
	if err != nil {
		t.Fatal(err)
	}
	shop.SetAIPrices(prices)
	inbox := storeInbox(t, shop)
	run := insertRun(t, shop, runRow{inboxID: inbox.ID, updatedAt: now})
	other := insertRun(t, shop, runRow{inboxID: inbox.ID, updatedAt: now.Add(-time.Hour)})
	silent := insertRun(t, shop, runRow{inboxID: inbox.ID, updatedAt: now.Add(-2 * time.Hour)})

	// 本次运行：两次主调用加一次子运行的调用，都挂在这个会话下。
	insertModelCall(t, shop, run, "flash", ai.RunKindStore, ptr(int64(1_000_000)), ptr(int64(400_000)), ptr(int64(500_000)))
	insertModelCall(t, shop, run, "flash", ai.RunKindStore, ptr(int64(1_000_000)), ptr(int64(0)), ptr(int64(0)))
	insertModelCall(t, shop, run, "flash", ai.RunKindDelegate, ptr(int64(500_000)), ptr(int64(0)), ptr(int64(100_000)))
	// 没返回用量的调用只进次数。
	insertModelCall(t, shop, run, "flash", ai.RunKindCompaction, nil, nil, nil)
	// 别的运行的调用不能算进来。
	insertModelCall(t, shop, other, "flash", ai.RunKindStore, ptr(int64(7_000_000)), ptr(int64(0)), ptr(int64(7_000_000)))
	// 别的门店的调用不能算进来。
	otherShop := optest.OpenShop(t)
	foreign := insertRun(t, otherShop, runRow{inboxID: storeInbox(t, otherShop).ID, updatedAt: now})
	insertModelCall(t, otherShop, foreign, "flash", ai.RunKindStore, ptr(int64(9)), ptr(int64(0)), ptr(int64(9)))

	// 输入 2.5M（其中缓存 0.4M）、输出 0.6M：2.1*1 + 0.4*0.02 + 0.6*2 = 3.3080 元。
	want := func(usage map[string]any) {
		t.Helper()
		if usage["calls"] != float64(4) || usage["input_tokens"] != float64(2_500_000) ||
			usage["cached_input_tokens"] != float64(400_000) || usage["output_tokens"] != float64(600_000) || usage["estimated_cost"] != "3.3080" {
			t.Fatalf("usage = %v", usage)
		}
	}
	detail := shop.Call(t, shop.Owner, "get_ai_run", map[string]any{"scope": "store", "id": run}, 200).Body
	want(usageOf(t, detail["run"].(map[string]any)))

	listed := shop.Call(t, shop.Owner, "list_ai_runs", map[string]any{"scope": "store"}, 200).Body["runs"].([]any)
	byID := map[string]map[string]any{}
	for _, item := range listed {
		run := item.(map[string]any)
		byID[run["id"].(string)] = run
	}
	want(usageOf(t, byID[run.String()]))
	if usage := usageOf(t, byID[other.String()]); usage["calls"] != float64(1) || usage["estimated_cost"] != "21.0000" {
		t.Fatalf("other run usage = %v", usage)
	}
	if usage := usageOf(t, byID[silent.String()]); usage["calls"] != float64(0) || usage["estimated_cost"] != nil || usage["input_tokens"] != float64(0) {
		t.Fatalf("run without calls = %v", usage)
	}
}

func TestRunUsageMarksUnpricedModelsAsNotEstimated(t *testing.T) {
	shop, now, _, _ := chatShop(t, nil)
	prices, err := aiusage.ParsePrices("flash=1,0.02,2")
	if err != nil {
		t.Fatal(err)
	}
	shop.SetAIPrices(prices)
	inbox := storeInbox(t, shop)
	run := insertRun(t, shop, runRow{inboxID: inbox.ID, updatedAt: now})
	insertModelCall(t, shop, run, "flash", ai.RunKindStore, ptr(int64(1_000_000)), ptr(int64(0)), ptr(int64(0)))
	insertModelCall(t, shop, run, "mystery", ai.RunKindStore, ptr(int64(1_000_000)), ptr(int64(0)), ptr(int64(0)))

	detail := shop.Call(t, shop.Owner, "get_ai_run", map[string]any{"scope": "store", "id": run}, 200).Body
	usage := usageOf(t, detail["run"].(map[string]any))
	// token 照常合计，花费不给一个只算了一半的数。
	if usage["calls"] != float64(2) || usage["input_tokens"] != float64(2_000_000) || usage["estimated_cost"] != nil {
		t.Fatalf("usage with an unpriced model = %v", usage)
	}
}
