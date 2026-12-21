package analysisdata_test

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/ai/eval"
	"github.com/wzhlinhai/salon/backend/internal/analysis"
	"github.com/wzhlinhai/salon/backend/internal/analysisdata"
	"github.com/wzhlinhai/salon/backend/internal/db"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/ops"
)

// exportedOrderIDs 经 Service.Call 的真实导出路径取 orders.csv，返回其中的订单号。
func exportedOrderIDs(t *testing.T, f *eval.Fixture) map[string]bool {
	t.Helper()
	exec := &fakeExec{}
	if _, err := newService(f, exec).Call(context.Background(), f.Callers["owner"], `{"datasets":["orders"],"code":"x"}`); err != nil {
		t.Fatal(err)
	}
	rows, err := csv.NewReader(strings.NewReader(string(exec.files["orders.csv"]))).ReadAll()
	if err != nil || len(rows) < 2 {
		t.Fatalf("orders.csv rows = %d, err = %v", len(rows), err)
	}
	ids := map[string]bool{}
	for _, row := range rows[1:] {
		ids[row[0]] = true
	}
	return ids
}

// 导出窗口：营业日（f.Now 当天，不是真实当前时间）往前 24 个月，含两端。窗口起点当天的订单要导出，前一天的不导出；
// 营业日当天的要导出，后一天的不导出。
func TestExportWindowIsTwentyFourBusinessMonths(t *testing.T) {
	f := eval.Seed(t)
	ctx := context.Background()
	var ids []string
	rows, err := f.Shop.Pool.Query(ctx, `SELECT id::text FROM orders WHERE store_id = $1 ORDER BY opened_at, id LIMIT 4`, f.Callers["owner"].StoreID)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	rows.Close()
	if len(ids) != 4 {
		t.Fatalf("seed has %d orders, want at least 4", len(ids))
	}
	dates := []string{"2024-11-10", "2024-11-09", "2026-11-10", "2026-11-11"}
	for i, id := range ids {
		if _, err := f.Shop.Pool.Exec(ctx, `UPDATE orders SET business_date = $1 WHERE id = $2`, dates[i], id); err != nil {
			t.Fatal(err)
		}
	}
	got := exportedOrderIDs(t, f)
	for i, want := range []bool{true, false, true, false} {
		if got[ids[i]] != want {
			t.Errorf("order on %s exported = %v, want %v", dates[i], got[ids[i]], want)
		}
	}
}

// 单个数据集超过行数上限就拒绝、不静默截断；刚好等于上限放行。上限在这里临时改小，线上常量不变。
func TestExportRejectsADatasetOverTheRowLimit(t *testing.T) {
	f := eval.Seed(t)
	owner := f.Callers["owner"]
	n := len(exportedOrderIDs(t, f))
	if n < 2 {
		t.Fatalf("seed has %d orders", n)
	}
	call := func() error {
		_, err := newService(f, &fakeExec{}).Call(context.Background(), owner, `{"datasets":["orders"],"code":"x"}`)
		return err
	}
	t.Cleanup(analysisdata.SetMaxRows(n))
	if err := call(); err != nil {
		t.Fatalf("exactly at the limit: %v", err)
	}
	restore := analysisdata.SetMaxRows(n - 1)
	defer restore()
	err := call()
	want := fmt.Sprintf("数据集 orders 超过 %d 行，太大了，不能分析", n-1)
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("over the limit: err = %v, want containing %q", err, want)
	}
}

// 图存不进库：不报工具错误，文字结果照给，images 说明图没保存、让模型只用文字回答。
func TestCallTellsTheModelWhenImagesCouldNotBeSaved(t *testing.T) {
	f := eval.Seed(t)
	owner := f.Callers["owner"]
	exec := &fakeExec{result: analysis.Result{Output: "好了", Images: []analysis.Image{{Name: "趋势.png", PNG: []byte("\x89PNG\r\n\x1a\nx")}}}}
	calls := 0
	svc := analysisdata.New(analysisdata.Config{
		Exec: exec, TenantID: owner.TenantID, StoreID: owner.StoreID, ConversationID: uuid.New(), Now: func() time.Time { return f.Now },
		Tx: func(ctx context.Context, fn func(q *dbgen.Queries) error) error {
			calls++
			if calls == 2 { // 第一次是导数据，第二次是存图
				return errors.New("disk full")
			}
			return db.InTenant(ctx, f.Shop.Pool, owner.TenantID, fn)
		},
	})
	out, err := svc.Call(context.Background(), owner, `{"datasets":["orders"],"code":"x"}`)
	if err != nil {
		t.Fatalf("a failed image save must not fail the call: %v", err)
	}
	var got map[string]any
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatal(err)
	}
	if got["output"] != ops.WrapFreeText(ops.FreeTextStaff, "好了") || got["images"] != "图没有保存成功，员工看不到；请只用文字回答，并告诉员工图没有生成" {
		t.Fatalf("result = %s", out)
	}
}
