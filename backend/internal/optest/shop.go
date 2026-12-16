package optest

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/wzhlinhai/salon/backend/internal/dbtest"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/settings"
	"github.com/wzhlinhai/salon/backend/internal/staff"
)

// OwnerPassword 是 OpenShop 建的老板账号（boss）的密码。
const OwnerPassword = "owner-password"

// Shop 是一家用 staff.Bootstrap 开好的店：本店租户、门店、老板角色、四个默认角色和老板王老板（编号 001）。
type Shop struct {
	*App
	t    testing.TB
	Pool *pgxpool.Pool
	Res  staff.BootstrapResult
	// Owner 是老板的登录凭证。
	Owner string
}

// OpenShop 在一个全新的数据库里开一家店。
func OpenShop(t testing.TB) *Shop {
	t.Helper()
	pool := dbtest.NewPool(t)
	res, err := staff.Bootstrap(context.Background(), pool, staff.BootstrapInput{
		TenantName: "本店", StoreName: "本店", OwnerName: "王老板", OwnerNumber: "001",
		OwnerAccount: "boss", OwnerPassword: OwnerPassword,
	})
	if err != nil {
		t.Fatal(err)
	}
	// 开店时间定在一年前：开店月是结算月的下限，测试往前补录几天（月初会跨到上个月）不应被它拦住。
	// 要测下限的测试自己 UPDATE stores.created_at。
	if _, err := pool.Exec(context.Background(), "UPDATE stores SET created_at = now() - interval '1 year' WHERE id = $1", res.StoreID); err != nil {
		t.Fatal(err)
	}
	s := &Shop{App: New(t, pool), t: t, Pool: pool, Res: res}
	s.Owner = s.MustLogin("boss", OwnerPassword)
	return s
}

// MustLogin 登录并返回登录凭证，登录失败时测试失败。
func (s *Shop) MustLogin(account, password string) string {
	s.t.Helper()
	code, token := s.Login(s.t, account, password)
	if code != http.StatusOK {
		s.t.Fatalf("login %s: %d", account, code)
	}
	return token
}

// Role 返回默认角色或老板角色的 ID。
func (s *Shop) Role(name string) uuid.UUID { return s.Res.Roles[name] }

// Hire 由老板建一名有登录账号的员工（密码为 "password-" + 账号），返回员工 ID 和登录凭证。
func (s *Shop) Hire(name, number, account string, roles ...uuid.UUID) (uuid.UUID, string) {
	s.t.Helper()
	if roles == nil {
		roles = []uuid.UUID{}
	}
	r := s.HTTPWithToken(s.t, s.Owner, "create_staff", map[string]any{"name": name, "number": number, "role_ids": roles})
	if r.Status != http.StatusOK {
		s.t.Fatalf("create_staff: %d %v", r.Status, r.Body)
	}
	id := uuid.MustParse(r.Body["id"].(string))
	password := "password-" + account
	r = s.HTTPWithToken(s.t, s.Owner, "set_staff_login", map[string]any{"staff_id": id, "login_account": account, "password": password})
	if r.Status != http.StatusOK {
		s.t.Fatalf("set_staff_login: %d %v", r.Status, r.Body)
	}
	return id, s.MustLogin(account, password)
}

// MustCaller 返回登录凭证对应的员工本人的调用者，HTTP 和 AI 两条路径都可以用它。
func (s *Shop) MustCaller(token string) ops.Caller {
	s.t.Helper()
	c, ok := s.CallerFor(s.t, token)
	if !ok {
		s.t.Fatal("token does not authenticate")
	}
	return c
}

// InsertDraft 在库里直接放一张该登录人起草的待确认草稿（连同 created 事件），不经起草的试跑，返回他看到的草稿（get_draft）。
// 起草会试跑、规则已经不成立的草稿建不出来；测试要的正是「起草之后目标变了、没了」的草稿（预览出错、确认失败）时用它。
func (s *Shop) InsertDraft(t testing.TB, token, operation string, params any) map[string]any {
	t.Helper()
	raw, err := json.Marshal(params)
	if err != nil {
		t.Fatal(err)
	}
	staffID := s.MustCaller(token).StaffID
	tx := dbtest.AppTx(t, s.Pool, s.Res.TenantID)
	var draftID uuid.UUID
	if err := tx.QueryRow(context.Background(), `
		INSERT INTO ai_drafts (tenant_id,store_id,initiator,operation,utterance,params,original_params,summary,status,business_date,expires_at,created_at)
		VALUES ($1,$2,$3,$4,'口述',$5,$5,'直接放入','pending',$6,$7,$7) RETURNING id`,
		s.Res.TenantID, s.Res.StoreID, staffID, operation, raw, settings.Date(s.Now()), s.Now().Add(time.Hour)).Scan(&draftID); err != nil {
		dbtest.Rollback(t, tx)
		t.Fatal(err)
	}
	if _, err := tx.Exec(context.Background(), `
		INSERT INTO ai_draft_events (tenant_id,store_id,draft_id,kind,after_params,actor_id,at)
		VALUES ($1,$2,$3,'created',$4,$5,$6)`,
		s.Res.TenantID, s.Res.StoreID, draftID, raw, staffID, s.Now()); err != nil {
		dbtest.Rollback(t, tx)
		t.Fatal(err)
	}
	dbtest.Commit(t, tx)
	r := s.HTTPWithToken(t, token, "get_draft", map[string]any{"id": draftID})
	if r.Status != http.StatusOK {
		t.Fatalf("get_draft: %d %v", r.Status, r.Body)
	}
	return r.Body
}

// CountingApp 基于本店连接池组装带查询计数的后端实例。
func (s *Shop) CountingApp(t testing.TB, onStart ...func(pgx.TraceQueryStartData)) (*App, *dbtest.QueryCounter) {
	t.Helper()
	return CountingApp(t, s.Pool, onStart...)
}

// OtherStore 在同一租户下新建另一家门店并返回其编号。
func (s *Shop) OtherStore(t testing.TB, name string) uuid.UUID {
	t.Helper()
	tx := dbtest.AppTx(t, s.Pool, s.Res.TenantID)
	var id uuid.UUID
	err := tx.QueryRow(context.Background(), "INSERT INTO stores (tenant_id,name) VALUES ($1,$2) RETURNING id", s.Res.TenantID, name).Scan(&id)
	if err != nil {
		dbtest.Rollback(t, tx)
		t.Fatal(err)
	}
	dbtest.Commit(t, tx)
	return id
}

// CallOK 以老板身份调用操作并要求返回 200，返回响应体。
func (s *Shop) CallOK(t testing.TB, op string, args any) map[string]any {
	t.Helper()
	return s.Call(t, s.Owner, op, args, http.StatusOK).Body
}

// AssertQueryCountStable 断言 op 在 HTTP 和 AI 两条路径上，调用 addRows 扩充数据前后执行的 SQL 条数不变。
// check 若非 nil，每次返回 200 后按轮次（0 为扩充前，1 为扩充后）校验响应。
func (s *Shop) AssertQueryCountStable(t testing.TB, op string, args any, addRows func(), check func(round int, r Result)) {
	t.Helper()
	s.assertQueryCounts(t, op, args, args, addRows, check)
}

// AssertQueryCountEqual 断言 op 在 HTTP 和 AI 两条路径上，用 argsA 和 argsB 调用时执行的 SQL 条数相等。
func (s *Shop) AssertQueryCountEqual(t testing.TB, op string, argsA, argsB any, check func(round int, r Result)) {
	t.Helper()
	s.assertQueryCounts(t, op, argsA, argsB, nil, check)
}

func (s *Shop) assertQueryCounts(t testing.TB, op string, argsA, argsB any, between func(), check func(round int, r Result)) {
	t.Helper()
	app, counter := CountingApp(t, s.Pool)
	s.mu.Lock()
	fixed := s.instant
	s.mu.Unlock()
	if fixed != nil {
		app.SetNow(*fixed)
	}
	caller := s.MustCaller(s.Owner)
	channels := app.Channels()
	before := make([]int64, len(channels))
	for i, ch := range channels {
		counter.Reset()
		r := ch.Call(t, caller, op, argsA)
		if r.Status != http.StatusOK {
			t.Fatalf("%s %s (round 0): %+v", ch.Name, op, r)
		}
		if check != nil {
			check(0, r)
		}
		if before[i] = counter.Count(); before[i] == 0 {
			t.Fatalf("%s %s: query counter observed no SQL", ch.Name, op)
		}
	}
	if between != nil {
		between()
	}
	for i, ch := range channels {
		counter.Reset()
		r := ch.Call(t, caller, op, argsB)
		if r.Status != http.StatusOK {
			t.Fatalf("%s %s (round 1): %+v", ch.Name, op, r)
		}
		if check != nil {
			check(1, r)
		}
		if after := counter.Count(); before[i] != after {
			t.Fatalf("%s %s: query count grew: %d -> %d", ch.Name, op, before[i], after)
		}
	}
}
