package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/ai/eval"
	"github.com/wzhlinhai/salon/backend/internal/db"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/optest"
	"github.com/wzhlinhai/salon/backend/internal/staff"
)

// 线上抽样待审用例的审核命令（#637）：导出、回写、入库的四条拦截、统计、租户门店隔离。

var sampleNow = time.Date(2026, 11, 28, 12, 0, 0, 0, time.FixedZone("CST", 8*3600))

type sampleCLI struct {
	shop *optest.Shop
}

func (c sampleCLI) tx(tenant uuid.UUID) sampleTx {
	return func(ctx context.Context, fn func(q *dbgen.Queries) error) error {
		return db.InTenant(ctx, c.shop.Pool, tenant, fn)
	}
}

func (c sampleCLI) own() sampleTx { return c.tx(c.shop.Res.TenantID) }

func (c sampleCLI) insert(t *testing.T, question string) uuid.UUID {
	t.Helper()
	id := uuid.New()
	if _, err := c.shop.Pool.Exec(t.Context(), `INSERT INTO ai_eval_samples (tenant_id, store_id, id, source_kind, source_id, signal, sampled_on, question, actual_calls, actual_answer, created_at) VALUES ($1,$2,$3,'chat_turn',$4,'tool_error','2026-11-27',$5,'[]','抱歉',now())`,
		c.shop.Res.TenantID, c.shop.Res.StoreID, id, uuid.New(), question); err != nil {
		t.Fatal(err)
	}
	return id
}

func (c sampleCLI) apply(t *testing.T, tx sampleTx, lines ...map[string]any) error {
	t.Helper()
	var buf bytes.Buffer
	for _, l := range lines {
		raw, _ := json.Marshal(l)
		buf.Write(raw)
		buf.WriteByte('\n')
	}
	_, err := applySamples(t.Context(), tx, c.shop.Res.StoreID, &buf, sampleNow)
	return err
}

func casesCopy(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile("../../internal/ai/eval/cases.json")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "cases.json")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func fullReview(id uuid.UUID, extra map[string]any) map[string]any {
	l := map[string]any{
		"id": id.String(), "role": "owner", "reason": "工具设计", "status": "待审",
		"expected_calls":  []map[string]any{{"tool": "get_business_report", "args": map[string]any{"from": "$today", "to": "$today", "granularity": "day"}}},
		"expected_answer": "今天营业额是多少", "answer_contains": []string{"营业额"}, "note": "测试备注",
	}
	for k, v := range extra {
		l[k] = v
	}
	return l
}

func TestIngestRefusesWhatIsNotReady(t *testing.T) {
	c := sampleCLI{optest.OpenShop(t)}
	noReason := c.insert(t, "没标原因")
	asking := c.insert(t, "待问店主")
	strict := c.insert(t, "规则太死")
	noExpect := c.insert(t, "期望没填")
	good := c.insert(t, "能入库")
	ok := func(id uuid.UUID, extra map[string]any) map[string]any { return fullReview(id, extra) }
	err := c.apply(t, c.own(),
		map[string]any{"id": noReason.String(), "role": "owner", "status": "待审"},
		ok(asking, map[string]any{"status": "待问店主"}),
		ok(strict, map[string]any{"reason": "评测规则太死"}),
		map[string]any{"id": noExpect.String(), "role": "owner", "reason": "提示词", "status": "待审"},
		ok(good, nil),
	)
	if err != nil {
		t.Fatal(err)
	}
	path := casesCopy(t)
	before, _ := os.ReadFile(path)
	// 指名入库：四条各自被拒并说明原因，只有标好的入库。
	result, err := ingestSamples(t.Context(), c.own(), c.shop.Res.StoreID, []uuid.UUID{noReason, asking, strict, noExpect, good}, path, sampleNow)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Ingested) != 1 || len(result.Rejected) != 4 {
		t.Fatalf("ingested %v rejected %v", result.Ingested, result.Rejected)
	}
	joined := strings.Join(result.Rejected, "\n")
	for _, want := range []string{"还没标原因", "先问店主", "评测规则太死", "期望工具调用没填"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("rejections lack %q: %s", want, joined)
		}
	}
	after, _ := os.ReadFile(path)
	cases, err := eval.ParseCases(after)
	if err != nil {
		t.Fatal(err)
	}
	old, _ := eval.ParseCases(before)
	if len(cases) != len(old)+1 || !bytes.HasPrefix(after[:len(after)-1], before[:len(before)-3]) {
		t.Fatalf("cases %d -> %d, or the old part changed", len(old), len(cases))
	}
	last := cases[len(cases)-1]
	if last.Category != "online" || last.Messages[0].Content != "能入库" || !strings.HasPrefix(last.ID, "online-2026-11-27-") {
		t.Fatalf("appended case = %+v", last)
	}
	// 再入一次：已入库的不会重复追加。
	again, err := ingestSamples(t.Context(), c.own(), c.shop.Res.StoreID, []uuid.UUID{good}, path, sampleNow)
	if err != nil || len(again.Ingested) != 0 || len(again.Rejected) != 1 {
		t.Fatalf("second ingest = %+v, %v", again, err)
	}
	if final, _ := os.ReadFile(path); !bytes.Equal(final, after) {
		t.Fatal("the case file changed on a repeated ingest")
	}
	// 已入库的不能再回写。
	if err := c.apply(t, c.own(), fullReview(good, map[string]any{"note": "再改"})); err == nil || !strings.Contains(err.Error(), "不能再改") {
		t.Fatalf("an ingested sample was rewritten, err = %v", err)
	}
}

func TestExportApplyAndStats(t *testing.T) {
	c := sampleCLI{optest.OpenShop(t)}
	a := c.insert(t, "问题甲")
	b := c.insert(t, "问题乙")
	var out bytes.Buffer
	if n, err := exportSamples(t.Context(), c.own(), c.shop.Res.StoreID, "待审", &out); err != nil || n != 2 {
		t.Fatalf("export = %d, %v", n, err)
	}
	if err := c.apply(t, c.own(), fullReview(a, nil), fullReview(b, map[string]any{"reason": "提示词", "status": "不收", "owner_check": "不一致"})); err != nil {
		t.Fatal(err)
	}
	stats, err := statsOf(t.Context(), c.own(), c.shop.Res.StoreID)
	if err != nil {
		t.Fatal(err)
	}
	if stats.ByReason["tool_design"] != 1 || stats.ByReason["prompt"] != 1 || stats.ByStatus["dropped"] != 1 || stats.ByStatus["pending"] != 1 || stats.Checked != 1 || stats.Disagree != 1 {
		t.Fatalf("stats = %+v", stats)
	}
	// 有一行不合格就一行都不写。
	err = c.apply(t, c.own(), fullReview(a, map[string]any{"note": "改过"}), fullReview(b, map[string]any{"reason": "随便写"}))
	if err == nil || !strings.Contains(err.Error(), "一行都没写") || !strings.Contains(err.Error(), "随便写") {
		t.Fatalf("a bad line was accepted or the error does not say why: %v", err)
	}
	var after bytes.Buffer
	if _, err := exportSamples(t.Context(), c.own(), c.shop.Res.StoreID, "待审", &after); err != nil || strings.Contains(after.String(), "改过") {
		t.Fatalf("the good line was written despite the bad one: %v %s", err, after.String())
	}
}

func TestSamplesCommandsAreTenantAndStoreIsolated(t *testing.T) {
	c := sampleCLI{optest.OpenShop(t)}
	id := c.insert(t, "本店的问题")
	other, err := staff.Bootstrap(t.Context(), c.shop.Pool, staff.BootstrapInput{
		TenantName: "第二家", StoreName: "第二家", OwnerName: "李老板", OwnerNumber: "001", OwnerAccount: "other", OwnerPassword: "other-password",
	})
	if err != nil {
		t.Fatal(err)
	}
	// 别的租户的事务：导出看不到、回写不进、入库不了。
	foreign := c.tx(other.TenantID)
	var out bytes.Buffer
	if n, err := exportSamples(t.Context(), foreign, c.shop.Res.StoreID, "", &out); err != nil || n != 0 {
		t.Fatalf("foreign export = %d, %v", n, err)
	}
	if err := c.apply(t, foreign, fullReview(id, nil)); err == nil || !strings.Contains(err.Error(), "找不到") {
		t.Fatalf("a foreign tenant wrote a review or the error does not say why: %v", err)
	}
	// 本租户但门店编号不对：同样找不到。
	if _, err := applySamples(t.Context(), c.own(), other.StoreID, strings.NewReader(mustLine(fullReview(id, nil))), sampleNow); err == nil || !strings.Contains(err.Error(), "找不到") {
		t.Fatalf("another store wrote a review or the error does not say why: %v", err)
	}
	if n, err := exportSamples(t.Context(), c.own(), other.StoreID, "", &out); err != nil || n != 0 {
		t.Fatalf("another store export = %d, %v", n, err)
	}
	var row dbgen.AiEvalSample
	if err := c.own()(t.Context(), func(q *dbgen.Queries) (err error) {
		rows, err := q.GetEvalSamples(t.Context(), dbgen.GetEvalSamplesParams{StoreID: c.shop.Res.StoreID, Ids: []uuid.UUID{id}})
		if len(rows) == 1 {
			row = rows[0]
		}
		return err
	}); err != nil || row.Reason != nil || row.Status != "pending" {
		t.Fatalf("the sample changed: %+v %v", row, err)
	}
}

func mustLine(l map[string]any) string {
	raw, _ := json.Marshal(l)
	return string(raw) + "\n"
}

func (c sampleCLI) names(t *testing.T) (customer, staffName string) {
	t.Helper()
	customer = "测试顾客甲"
	customerID := uuid.New()
	if _, err := c.shop.Pool.Exec(t.Context(), `INSERT INTO customers (id,tenant_id,store_id,name,phone,created_by) VALUES ($1,$2,$3,$4,'13800138003',$5)`,
		customerID, c.shop.Res.TenantID, c.shop.Res.StoreID, customer, c.shop.Res.OwnerID); err != nil {
		t.Fatal(err)
	}
	if _, err := c.shop.Pool.Exec(t.Context(), `INSERT INTO aliases (tenant_id,store_id,kind,customer_id,alias) VALUES ($1,$2,'customer',$3,'小红')`,
		c.shop.Res.TenantID, c.shop.Res.StoreID, customerID); err != nil {
		t.Fatal(err)
	}
	if err := c.shop.Pool.QueryRow(t.Context(), `SELECT name FROM staff WHERE id = $1`, c.shop.Res.OwnerID).Scan(&staffName); err != nil {
		t.Fatal(err)
	}
	if _, err := c.shop.Pool.Exec(t.Context(), `INSERT INTO aliases (tenant_id,store_id,kind,staff_id,alias) VALUES ($1,$2,'staff',$3,'阿美')`,
		c.shop.Res.TenantID, c.shop.Res.StoreID, c.shop.Res.OwnerID); err != nil {
		t.Fatal(err)
	}
	return customer, staffName
}

// 回写：审核填的自由文本里有手机号、本店顾客姓名、员工姓名、线上编号的整批拒绝，提示说明是哪个字段、什么问题。
func TestApplyRejectsPrivateTextInReviewFields(t *testing.T) {
	c := sampleCLI{optest.OpenShop(t)}
	id := c.insert(t, "问题")
	customer, staffName := c.names(t)
	for _, tc := range []struct {
		name  string
		extra map[string]any
		want  []string
	}{
		{"phone", map[string]any{"expected_answer": "请打 13800138009 联系"}, []string{"期望答案（expected_answer）含手机号"}},
		{"customer", map[string]any{"answer_contains": []string{customer}}, []string{"答案关键词（answer_contains）含本店顾客姓名"}},
		{"staff", map[string]any{"note": "找" + staffName + "做"}, []string{"审核备注（note）含本店员工姓名"}},
		{"customer alias", map[string]any{"expected_answer": "找小红做"}, []string{"期望答案（expected_answer）含本店顾客姓名"}},
		{"staff alias", map[string]any{"note": "找阿美做"}, []string{"审核备注（note）含本店员工姓名"}},
		{"uuid", map[string]any{"review_question": "查 " + uuid.NewString() + " 的卡"}, []string{"改写后的问题（review_question）含线上的编号"}},
		{"call args", map[string]any{"expected_calls": []map[string]any{{"tool": "find_customer", "args": map[string]any{"name": customer}}}}, []string{"期望工具调用（expected_calls）含本店顾客姓名"}},
	} {
		err := c.apply(t, c.own(), fullReview(id, tc.extra))
		if err == nil {
			t.Fatalf("%s: private text was accepted", tc.name)
		}
		for _, want := range tc.want {
			if !strings.Contains(err.Error(), want) {
				t.Fatalf("%s: error %q lacks %q", tc.name, err, want)
			}
		}
	}
	var out bytes.Buffer
	if _, err := exportSamples(t.Context(), c.own(), c.shop.Res.StoreID, "待审", &out); err != nil || strings.Contains(out.String(), "13800138009") {
		t.Fatalf("a rejected review was written: %v %s", err, out.String())
	}
}

// 入库：库里已有的审核文本（即使绕过回写写进去）含手机号、顾客姓名、线上编号也不能进用例文件，并说明是哪个字段。
func TestIngestRejectsPrivateTextAlreadyInTheTable(t *testing.T) {
	c := sampleCLI{optest.OpenShop(t)}
	customer, _ := c.names(t)
	dirty := map[string]string{}
	for name, update := range map[string]string{
		"phone":    `expected_answer = '请打 13800138009 联系'`,
		"customer": `answer_contains = '["` + customer + `"]'`,
		"uuid":     `review_question = '查 ` + uuid.NewString() + ` 的卡'`,
	} {
		id := c.insert(t, "问题"+name)
		if err := c.apply(t, c.own(), fullReview(id, nil)); err != nil {
			t.Fatal(err)
		}
		if _, err := c.shop.Pool.Exec(t.Context(), `UPDATE ai_eval_samples SET `+update+` WHERE id = $1`, id); err != nil {
			t.Fatal(err)
		}
		dirty[name] = id.String()
	}
	path := casesCopy(t)
	before, _ := os.ReadFile(path)
	var ids []uuid.UUID
	for _, id := range dirty {
		ids = append(ids, uuid.MustParse(id))
	}
	result, err := ingestSamples(t.Context(), c.own(), c.shop.Res.StoreID, ids, path, sampleNow)
	if err != nil || len(result.Ingested) != 0 || len(result.Rejected) != 3 {
		t.Fatalf("result = %+v, err = %v", result, err)
	}
	joined := strings.Join(result.Rejected, "\n")
	for _, want := range []string{"期望答案（expected_answer）含手机号", "答案关键词（answer_contains）含本店顾客姓名", "改写后的问题（review_question）含线上的编号"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("rejections lack %q: %s", want, joined)
		}
	}
	if after, _ := os.ReadFile(path); !bytes.Equal(after, before) {
		t.Fatal("the case file changed")
	}
}

// 用例文件找不到时提示在 backend/ 下运行或传绝对路径。
func TestIngestMissingCaseFileSaysHowToFixIt(t *testing.T) {
	c := sampleCLI{optest.OpenShop(t)}
	_, err := ingestSamples(t.Context(), c.own(), c.shop.Res.StoreID, nil, filepath.Join(t.TempDir(), "没有.json"), sampleNow)
	if err == nil || !strings.Contains(err.Error(), "backend/") || !strings.Contains(err.Error(), "绝对路径") {
		t.Fatalf("err = %v", err)
	}
}
