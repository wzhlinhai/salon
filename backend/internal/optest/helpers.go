package optest

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/wzhlinhai/salon/backend/internal/dbtest"
	"github.com/wzhlinhai/salon/backend/internal/settings"
)

// CountingApp 基于给定连接池组装带查询计数的后端实例。
func CountingApp(t testing.TB, base *pgxpool.Pool, onStart ...func(pgx.TraceQueryStartData)) (*App, *dbtest.QueryCounter) {
	t.Helper()
	pool, c := dbtest.CountingPool(t, base, onStart...)
	return New(t, pool), c
}

// RequireRejected 断言操作被拒绝，同时校验状态码和包含期望文字的提示（detail 不能为空）。
func RequireRejected(t testing.TB, r Result, status int, detail string) {
	t.Helper()
	if detail == "" {
		t.Fatal("RequireRejected requires non-empty detail")
	}
	if r.Status != status || !strings.Contains(r.Detail(), detail) {
		t.Fatalf("got %d %q (%v), want %d containing %q", r.Status, r.Detail(), r.Body, status, detail)
	}
}

// At 构造门店时区下指定日期（YYYY-MM-DD）和时分的时刻。
func At(day string, hour, minute int) time.Time {
	d, err := time.ParseInLocation(settings.DateLayout, day, settings.Location)
	if err != nil {
		panic(err)
	}
	return time.Date(d.Year(), d.Month(), d.Day(), hour, minute, 0, 0, settings.Location)
}

// AssertAudit 断言 audit_log 里目标对象最新一条指定动作的变更前后 JSON。
func (s *Shop) AssertAudit(t testing.TB, kind, action string, id uuid.UUID, before, after any) {
	t.Helper()
	var old, newValue []byte
	dbtest.QueryRow(t, s.Pool, s.Res.TenantID,
		"SELECT before,after FROM audit_log WHERE target_kind=$1 AND action=$2 AND target_id=$3 ORDER BY at DESC,id DESC LIMIT 1",
		[]any{kind, action, id}, &old, &newValue)
	for i, raw := range [][]byte{old, newValue} {
		var got any
		if len(raw) > 0 {
			if err := json.Unmarshal(raw, &got); err != nil {
				t.Fatal(err)
			}
		}
		if !reflect.DeepEqual(got, []any{before, after}[i]) {
			t.Fatalf("audit %s %s: %v want %v", kind, action, got, []any{before, after}[i])
		}
	}
}

// RequireDraftCreated 断言 AI 对写操作的调用创建了一条 pending 草稿，而不是执行写操作。
// unchanged 表示调用前后业务数据快照相同；草稿本身不在业务数据快照里。
func RequireDraftCreated(t testing.TB, r Result, unchanged bool) map[string]any {
	t.Helper()
	if r.Status != http.StatusOK || r.Err != nil {
		t.Fatalf("AI write should create a pending draft: status=%d body=%v err=%v", r.Status, r.Body, r.Err)
	}
	if r.Body["id"] == nil || r.Body["status"] != "pending" {
		t.Fatalf("AI write should create a pending draft: %v", r.Body)
	}
	if !unchanged {
		t.Fatal("AI write changed business data")
	}
	return r.Body
}

// Call 用凭证通过 HTTP 调用操作，want 为零时由调用方自行断言状态。
func (a *App) Call(t testing.TB, token, op string, args any, want int) Result {
	t.Helper()
	r := a.HTTPWithToken(t, token, op, args)
	if want != 0 && r.Status != want {
		t.Fatalf("%s: got %d %v (%v), want %d", op, r.Status, r.Body, r.Err, want)
	}
	return r
}

// WaitResult 等待并发请求完成并检查状态，十秒内未返回即失败。
func WaitResult(t testing.TB, done <-chan Result, want int) Result {
	t.Helper()
	select {
	case r := <-done:
		if r.Status != want {
			t.Fatalf("concurrent request: got %d %v (%v), want %d", r.Status, r.Body, r.Err, want)
		}
		return r
	case <-time.After(10 * time.Second):
		t.Fatal("concurrent request timed out")
	}
	return Result{}
}

// AssertWaiting 检查并发请求尚未返回且当前数据库至少有 waiters 个会话等待锁，超过五秒则失败。
func AssertWaiting(t testing.TB, pool *pgxpool.Pool, done <-chan Result, waiters int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	observed := 0
	for {
		select {
		case r := <-done:
			t.Fatalf("request returned while transaction holds lock: expected at least %d lock waiters, observed %d: %+v", waiters, observed, r)
		default:
		}
		waiting, err := dbtest.LockWaits(ctx, pool)
		if err == nil {
			observed = waiting
		}
		select {
		case r := <-done:
			t.Fatalf("request returned while transaction holds lock: expected at least %d lock waiters, observed %d: %+v", waiters, observed, r)
		default:
		}
		if ctx.Err() != nil {
			t.Fatalf("database lock waits: expected at least %d, observed %d within 5 seconds", waiters, observed)
		}
		if err != nil {
			t.Fatalf("waiting for a database lock wait: %v", err)
		}
		if waiting >= waiters {
			return
		}
		select {
		case r := <-done:
			t.Fatalf("request returned while transaction holds lock: expected at least %d lock waiters, observed %d: %+v", waiters, observed, r)
		case <-ctx.Done():
			t.Fatalf("database lock waits: expected at least %d, observed %d within 5 seconds", waiters, observed)
		case <-ticker.C:
		}
	}
}

// DraftPreview 用凭证起草一份草稿再读 get_draft，返回代码预览和预览错误（预览没通过时 preview 为 nil）。
// 起草时的试跑会先拦下预览不过的高风险草稿（「试跑没通过：预览没通过：…」）；这种情况下把同样的参数直接放进库里，
// 再读 get_draft，检查的仍是 get_draft 里 preview_error 那条真实路径。
func (s *Shop) DraftPreview(t testing.TB, token, op string, params any) (map[string]any, any) {
	t.Helper()
	r := s.HTTPWithToken(t, token, "create_draft", map[string]any{"operation": op, "params": params, "summary": "", "utterance": ""})
	var d map[string]any
	switch detail, _ := r.Body["detail"].(string); {
	case r.Status == http.StatusOK:
		d = r.Body
	case strings.HasPrefix(detail, "试跑没通过：预览没通过："):
		d = s.InsertDraft(t, token, op, params)
		if d["preview_error"] == nil {
			t.Fatalf("trial refused the draft (%s) but get_draft has no preview_error: %v", detail, d)
		}
	default:
		t.Fatalf("create_draft: got %d %v", r.Status, r.Body)
	}
	got := s.Call(t, token, "get_draft", map[string]any{"id": d["id"]}, http.StatusOK).Body
	p, _ := got["preview"].(map[string]any)
	return p, got["preview_error"]
}

// PreviewRow 取预览里某个标签的那一行文字，没有则返回空串。
func PreviewRow(p map[string]any, label string) string {
	rows, _ := p["rows"].([]any)
	for _, raw := range rows {
		r, _ := raw.(map[string]any)
		if r["label"] == label {
			value, _ := r["value"].(string)
			return value
		}
	}
	return ""
}
