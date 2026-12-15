package eval

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/wzhlinhai/salon/backend/internal/db"
	"github.com/wzhlinhai/salon/backend/internal/dbtest"
	"github.com/wzhlinhai/salon/backend/internal/groupbuy"
	"github.com/wzhlinhai/salon/backend/internal/groupbuy/fakeprovider"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/optest"
	"github.com/wzhlinhai/salon/backend/internal/staff"
)

// evalTemplate 缓存当前进程只写入一次的固定门店模板库，供每条评测用例克隆隔离数据库。
// 模板库名称沿用 dbtest 的 salon_test_<pid>_<rand>_ 前缀，进程退出时由 dbtest janitor（共用库）
// 或容器销毁（testcontainers）自动清理。
type evalTemplate struct {
	adminDSN    string
	dbName      string
	res         staff.BootstrapResult
	refs        map[string]string
	callers     map[string]ops.Caller
	fingerprint string

	tokenMu    sync.Mutex
	ownerToken string
}

var (
	evalTplOnce    sync.Once
	evalTpl        *evalTemplate
	evalTplErr     error
	evalTplCloneMu sync.Mutex
	evalCloneSeq   atomic.Int64
)

// seedFromTemplate 从进程内缓存的已初始化门店模板克隆独立数据库并组装 Fixture。
func seedFromTemplate(t testing.TB) *Fixture {
	t.Helper()
	evalTplOnce.Do(func() {
		evalTpl, evalTplErr = buildEvalTemplate()
	})
	if evalTplErr != nil {
		t.Fatal(evalTplErr)
	}
	return cloneFromTemplate(t, evalTpl)
}

type templatePanic struct{ msg string }

// templateTB 是创建进程级模板库时使用的 testing.TB 替身：收集清理函数但不立即执行，
// 避免关闭或删除仍要被后续用例克隆的模板库。
type templateTB struct {
	testing.TB
	mu       sync.Mutex
	cleanups []func()
}

func (t *templateTB) Helper() {}

func (t *templateTB) Cleanup(f func()) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.cleanups = append(t.cleanups, f)
}

func (t *templateTB) Fatal(args ...any) {
	panic(templatePanic{msg: fmt.Sprint(args...)})
}

func (t *templateTB) Fatalf(format string, args ...any) {
	panic(templatePanic{msg: fmt.Sprintf(format, args...)})
}

func (t *templateTB) Error(args ...any) {
	panic(templatePanic{msg: fmt.Sprint(args...)})
}

func (t *templateTB) Errorf(format string, args ...any) {
	panic(templatePanic{msg: fmt.Sprintf(format, args...)})
}

func buildEvalTemplate() (tpl *evalTemplate, err error) {
	defer func() {
		if r := recover(); r != nil {
			if tp, ok := r.(templatePanic); ok {
				err = fmt.Errorf("eval template seed: %s", tp.msg)
				return
			}
			panic(r)
		}
	}()
	tb := &templateTB{}
	f := seedFresh(tb)
	adminDSN := dbtest.DSN(tb)
	dbName := f.Shop.Pool.Config().ConnConfig.Database
	// 关闭连接池并断开所有残余会话，确保 CREATE DATABASE ... TEMPLATE 不会报 55006。
	f.Shop.Pool.Close()
	if err := terminateConnections(context.Background(), adminDSN, dbName); err != nil {
		return nil, err
	}
	return &evalTemplate{
		adminDSN:    adminDSN,
		dbName:      dbName,
		res:         cloneBootstrapResult(f.Shop.Res),
		refs:        cloneRefs(f.Refs),
		callers:     cloneCallers(f.Callers),
		fingerprint: f.Fingerprint,
		ownerToken:  f.Shop.Owner,
	}, nil
}

func terminateConnections(ctx context.Context, adminDSN, dbName string) error {
	admin, err := db.Connect(ctx, adminDSN)
	if err != nil {
		return fmt.Errorf("connect admin for eval template: %w", err)
	}
	defer func() { _ = admin.Close(ctx) }()
	_, err = admin.Exec(ctx, "SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = $1 AND pid <> pg_backend_pid()", dbName)
	return err
}

func cloneFromTemplate(t testing.TB, tpl *evalTemplate) *Fixture {
	t.Helper()
	ctx := context.Background()
	cloneName := fmt.Sprintf("%s_e%d", tpl.dbName, evalCloneSeq.Add(1))

	// PostgreSQL 不允许对同一模板数据库并发执行 CREATE DATABASE ... TEMPLATE，按互斥锁串行克隆。
	evalTplCloneMu.Lock()
	admin, err := db.Connect(ctx, tpl.adminDSN)
	if err != nil {
		evalTplCloneMu.Unlock()
		t.Fatal(err)
	}
	_, cloneErr := admin.Exec(ctx, "CREATE DATABASE "+pgx.Identifier{cloneName}.Sanitize()+" TEMPLATE "+pgx.Identifier{tpl.dbName}.Sanitize())
	_ = admin.Close(ctx)
	evalTplCloneMu.Unlock()
	if cloneErr != nil {
		t.Fatal(cloneErr)
	}

	t.Cleanup(func() {
		conn, err := db.Connect(context.Background(), tpl.adminDSN)
		if err != nil {
			t.Error(err)
			return
		}
		defer func() { _ = conn.Close(context.Background()) }()
		if _, err := conn.Exec(context.Background(), "DROP DATABASE "+pgx.Identifier{cloneName}.Sanitize()+" WITH (FORCE)"); err != nil {
			t.Error(err)
		}
	})

	cfg, err := pgxpool.ParseConfig(tpl.adminDSN)
	if err != nil {
		t.Fatal(err)
	}
	cfg.MaxConns = 4
	cfg.ConnConfig.Database = cloneName
	pool, err := db.NewPoolWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)

	app := optest.New(t, pool)
	app.SetNow(fixtureNow)
	mt := fakeprovider.New("meituan", fixtureNow)
	_, _ = mt.Redeem(ctx, groupbuy.CouponRequest{
		TenantID: tpl.res.TenantID, StoreID: tpl.res.StoreID,
		Platform: "meituan", CouponCode: "MT20261110001", Key: "eval-meituan-1",
	})
	app.Groupbuy.Register("meituan", mt)

	ownerToken := tpl.validOwnerToken(t, app)
	// 注意：optest.Shop 的内部 t 字段未导出，从模板克隆的夹具不可调依赖 s.t 的 Hire/MustLogin/MustCaller；
	// 需额外造数据时请通过 shop.Call(t, shop.Owner, ...) 或 shop.CallerFor(t, ...) 显式传入 t。
	shop := &optest.Shop{
		App:   app,
		Pool:  pool,
		Res:   cloneBootstrapResult(tpl.res),
		Owner: ownerToken,
	}
	return &Fixture{
		Shop:        shop,
		Now:         fixtureNow,
		Refs:        cloneRefs(tpl.refs),
		Callers:     cloneCallers(tpl.callers),
		Fingerprint: tpl.fingerprint,
	}
}

// validOwnerToken 复用模板登录凭证；长耗时实跑（超过 1 小时 JWT 有效期）时自动重新登录刷新。
func (tpl *evalTemplate) validOwnerToken(t testing.TB, app *optest.App) string {
	t.Helper()
	tpl.tokenMu.Lock()
	token := tpl.ownerToken
	tpl.tokenMu.Unlock()
	if _, ok := app.CallerFor(t, token); ok {
		return token
	}
	tpl.tokenMu.Lock()
	defer tpl.tokenMu.Unlock()
	if _, ok := app.CallerFor(t, tpl.ownerToken); ok {
		return tpl.ownerToken
	}
	code, refreshed := app.Login(t, "boss", optest.OwnerPassword)
	if code != 200 || refreshed == "" {
		t.Fatalf("eval template refresh owner login: status=%d", code)
	}
	tpl.ownerToken = refreshed
	return refreshed
}

func cloneBootstrapResult(res staff.BootstrapResult) staff.BootstrapResult {
	out := res
	if res.Roles != nil {
		out.Roles = maps.Clone(res.Roles)
	}
	return out
}

func cloneCallers(callers map[string]ops.Caller) map[string]ops.Caller {
	out := make(map[string]ops.Caller, len(callers))
	for k, c := range callers {
		copied := c
		if c.CustomerID != nil {
			id := *c.CustomerID
			copied.CustomerID = &id
		}
		if c.LoginID != nil {
			id := *c.LoginID
			copied.LoginID = &id
		}
		if c.Roles != nil {
			copied.Roles = slices.Clone(c.Roles)
		}
		if c.Permissions != nil {
			perms := make(map[ops.Permission]ops.Grant, len(c.Permissions))
			for pk, grant := range c.Permissions {
				g := grant
				if grant.WindowDays != nil {
					days := *grant.WindowDays
					g.WindowDays = &days
				}
				perms[pk] = g
			}
			copied.Permissions = perms
		}
		out[k] = copied
	}
	return out
}
