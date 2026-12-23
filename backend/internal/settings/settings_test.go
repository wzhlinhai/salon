package settings_test

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/wzhlinhai/salon/backend/internal/db"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/dbtest"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/optest"
	"github.com/wzhlinhai/salon/backend/internal/settings"
)

type shop struct {
	*optest.Shop
	t     *testing.T
	owner ops.Caller // 老板本人的调用者
}

func open(t *testing.T) *shop {
	sh := optest.OpenShop(t)
	return &shop{Shop: sh, t: t, owner: sh.MustCaller(sh.Owner)}
}

// hire 由老板建一名有指定角色的员工，返回其调用者。
func (s *shop) hire(name, number, account, role string) ops.Caller {
	_, token := s.Hire(name, number, account, s.Role(role))
	return s.MustCaller(token)
}

// setting 从 get_settings 的结果里取出一项。
func setting(t *testing.T, r optest.Result, key string) map[string]any {
	t.Helper()
	if r.Status != http.StatusOK {
		t.Fatalf("get_settings: %d %v %v", r.Status, r.Body, r.Err)
	}
	for _, it := range r.Body["settings"].([]any) {
		if m := it.(map[string]any); m["key"] == key {
			return m
		}
	}
	t.Fatalf("setting %s missing from %v", key, r.Body)
	return nil
}

func TestUnconfiguredSettingsShowSystemDefault(t *testing.T) {
	s := open(t)
	stylist := s.hire("小王", "002", "stylist", "发型师")
	for _, ch := range s.Channels() {
		t.Run(ch.Name, func(t *testing.T) {
			r := ch.Call(t, stylist, "get_settings", map[string]any{})
			end := setting(t, r, "business_day_end")
			if end["value"] != "00:00" || end["default"] != "00:00" || end["is_default"] != true {
				t.Fatalf("business_day_end = %v, want default 00:00 unconfigured", end)
			}
			hours := setting(t, r, "business_hours")
			want := map[string]any{"open": "09:00", "close": "22:00"}
			if !reflect.DeepEqual(hours["value"], want) || hours["is_default"] != true {
				t.Fatalf("business_hours = %v, want default %v unconfigured", hours, want)
			}
			for key, value := range map[string]any{
				"backfill_max_days": float64(3), "auto_seal_days": float64(3), "receipt_paper_width": "80mm", "receipt_header": "",
				"receipt_footer": "谢谢惠顾", "receipt_show_customer_name": "show", "receipt_show_staff": "show",
				"receipt_show_payments": "show", "receipt_show_card_balance": "show",
			} {
				got := setting(t, r, key)
				if !reflect.DeepEqual(got["value"], value) || got["default"] != value || got["is_default"] != true {
					t.Fatalf("%s = %v, want default %v", key, got, value)
				}
			}
			header := setting(t, r, "receipt_header")
			if header["kind"] != "text" || header["max"] != float64(60) {
				t.Fatalf("receipt_header = %v, want text max 60", header)
			}
		})
	}
}

// day 返回今天之后第 n 天的日期（n 可以为负）。
func day(n int) string {
	return settings.Date(time.Now()).AddDate(0, 0, n).Format(settings.DateLayout)
}

// change 由 caller 通过 HTTP 修改一项设置；want 不为 0 时检查状态码。
func (s *shop) change(caller ops.Caller, key string, value any, from string, want int) optest.Result {
	s.t.Helper()
	r := s.HTTP(s.t, &caller, "change_setting", map[string]any{"key": key, "value": value, "effective_from": from})
	if want != 0 && r.Status != want {
		s.t.Fatalf("change_setting %s=%v from %s: got %d %v, want %d", key, value, from, r.Status, r.Body, want)
	}
	return r
}

func TestChangeTakesEffectOnlyFromItsEffectiveDate(t *testing.T) {
	s := open(t)
	s.change(s.owner, "business_day_end", "02:00", day(7), http.StatusOK)

	for _, ch := range s.Channels() {
		t.Run(ch.Name, func(t *testing.T) {
			before := setting(t, ch.Call(t, s.owner, "get_settings", map[string]any{"date": day(6)}), "business_day_end")
			if before["value"] != "00:00" || before["is_default"] != true {
				t.Fatalf("day before effective date: %v, want default 00:00", before)
			}
			upcoming := before["upcoming"].([]any)
			if len(upcoming) != 1 || upcoming[0].(map[string]any)["effective_from"] != day(7) || upcoming[0].(map[string]any)["value"] != "02:00" {
				t.Fatalf("upcoming = %v, want 02:00 from %s", upcoming, day(7))
			}
			on := setting(t, ch.Call(t, s.owner, "get_settings", map[string]any{"date": day(7)}), "business_day_end")
			if on["value"] != "02:00" || on["is_default"] != false || on["effective_from"] != day(7) {
				t.Fatalf("on effective date: %v, want configured 02:00 from %s", on, day(7))
			}
		})
	}
}

// inTenant 在本店租户的事务里执行 fn。
func (s *shop) inTenant(fn func(ctx context.Context, q *dbgen.Queries) error) {
	s.t.Helper()
	ctx := context.Background()
	if err := db.InTenant(ctx, s.Pool, s.Res.TenantID, func(q *dbgen.Queries) error { return fn(ctx, q) }); err != nil {
		s.t.Fatal(err)
	}
}

// effective 读取指定时刻在门店生效的规则。
func (s *shop) effective(at time.Time) settings.Rules {
	s.t.Helper()
	var rules settings.Rules
	s.inTenant(func(ctx context.Context, q *dbgen.Queries) error {
		var err error
		rules, err = settings.Effective(ctx, q, s.Res.StoreID, at)
		return err
	})
	return rules
}

// takeAndLoadSnapshot 拍一份当前快照并立刻回读其规则。
func (s *shop) takeAndLoadSnapshot() settings.Rules {
	s.t.Helper()
	tx := dbtest.AppTx(s.t, s.Pool, s.Res.TenantID)
	defer dbtest.Rollback(s.t, tx)
	q := dbgen.New(tx)
	snap, err := settings.TakeSnapshot(context.Background(), q, s.Res.TenantID, s.Res.StoreID, time.Now())
	if err != nil {
		s.t.Fatal(err)
	}
	rules, err := settings.LoadSnapshot(context.Background(), q, s.Res.StoreID, snap.ID)
	if err != nil {
		s.t.Fatal(err)
	}
	return rules
}

type choiceSettingSpec struct {
	key, label, def, newVal, invalidDetail string
	options                                []settings.ChoiceOption
	fromSnapshot                           func(settings.Rules) string
}

// assertChoiceSetting 检查枚举型设置的目录定义、双通道默认值、非法值拒绝、修改后双通道回读及快照回读。
func assertChoiceSetting(t *testing.T, spec choiceSettingSpec) {
	t.Helper()
	s := open(t)
	if spec.options != nil {
		def, ok := settings.Lookup(spec.key)
		if !ok || def.Label != spec.label || !reflect.DeepEqual(def.Options, spec.options) {
			t.Fatal(def)
		}
	}
	for _, ch := range s.Channels() {
		got := setting(t, ch.Call(t, s.owner, "get_settings", map[string]any{}), spec.key)
		if got["value"] != spec.def || got["default"] != spec.def {
			t.Fatal(got)
		}
	}
	optest.RequireRejected(t, s.change(s.owner, spec.key, "invalid", day(0), 0), http.StatusConflict, spec.invalidDetail)
	s.change(s.owner, spec.key, spec.newVal, day(0), http.StatusOK)
	for _, ch := range s.Channels() {
		got := setting(t, ch.Call(t, s.owner, "get_settings", map[string]any{}), spec.key)
		if got["value"] != spec.newVal || got["is_default"] != false {
			t.Fatal(got)
		}
	}
	if spec.fromSnapshot != nil {
		if got := spec.fromSnapshot(s.takeAndLoadSnapshot()); got != spec.newVal {
			t.Fatalf("snapshot %s = %q, want %q", spec.key, got, spec.newVal)
		}
	}
}

// at 返回第 n 天（相对今天）门店时区的 hh:mm。
func at(n int, clock string) time.Time {
	d, _ := time.ParseInLocation(time.DateOnly+" 15:04", day(n)+" "+clock, settings.Location)
	return d
}

func TestBusinessDateFollowsDayEndEffectiveThatDay(t *testing.T) {
	s := open(t)
	s.change(s.owner, "business_day_end", "02:00", day(7), http.StatusOK)
	cases := []struct {
		t    time.Time
		want string
	}{
		// 生效前：营业日在 0 点结束，凌晨 1:30 算当天。
		{at(3, "01:30"), day(3)},
		// 生效后：营业日在次日 2 点结束，凌晨 1:30 算前一天。
		{at(8, "01:30"), day(7)},
		{at(8, "02:00"), day(8)},
		// 第 7 天凌晨按第 6 个营业日的设置判断（0 点结束），算第 7 天。
		{at(7, "01:30"), day(7)},
	}
	s.inTenant(func(ctx context.Context, q *dbgen.Queries) error {
		for _, c := range cases {
			got, err := settings.BusinessDate(ctx, q, s.Res.StoreID, c.t)
			if err != nil {
				return err
			}
			if got.Format(settings.DateLayout) != c.want {
				t.Errorf("BusinessDate(%v) = %s, want %s", c.t, got.Format(settings.DateLayout), c.want)
			}
		}
		return nil
	})
}

func TestCurrentRulesUsesSameBusinessDateBoundary(t *testing.T) {
	s := open(t)
	s.change(s.owner, "business_day_end", "02:00", day(1), http.StatusOK)
	cases := []struct {
		name string
		t    time.Time
		want string
	}{
		{"before day end", at(2, "01:30"), day(1)},
		{"at day end", at(2, "02:00"), day(2)},
	}
	s.inTenant(func(ctx context.Context, q *dbgen.Queries) error {
		for _, c := range cases {
			day, rules, err := settings.CurrentRules(ctx, q, s.Res.StoreID, c.t)
			if err != nil {
				return err
			}
			if got := day.Format(settings.DateLayout); got != c.want {
				t.Errorf("%s: CurrentRules(%v) day = %s, want %s", c.name, c.t, got, c.want)
			}
			if got := rules.BusinessDayEnd(); got != "02:00" {
				t.Errorf("%s: BusinessDayEnd = %s, want 02:00", c.name, got)
			}
		}
		return nil
	})
}

func TestSnapshotKeepsRulesInForceWhenTaken(t *testing.T) {
	s := open(t)
	// 已安排但还没生效的修改不进入今天的快照。
	s.change(s.owner, "business_day_end", "05:00", day(30), http.StatusOK)
	var before, again settings.Snapshot
	s.inTenant(func(ctx context.Context, q *dbgen.Queries) error {
		var err error
		if before, err = settings.TakeSnapshot(ctx, q, s.Res.TenantID, s.Res.StoreID, time.Now()); err != nil {
			return err
		}
		again, err = settings.TakeSnapshot(ctx, q, s.Res.TenantID, s.Res.StoreID, time.Now())
		return err
	})
	if before.BusinessDate.Format(settings.DateLayout) != day(0) || before.Rules.BusinessDayEnd() != "00:00" {
		t.Fatal(before)
	}
	if again.ID != before.ID {
		t.Fatalf("identical rules gave snapshots %s and %s, want one shared snapshot", before.ID, again.ID)
	}

	// 下单之后，把今天起执行的设置改掉。
	s.change(s.owner, "business_hours", map[string]any{"open": "10:00", "close": "21:00"}, day(0), http.StatusOK)

	s.inTenant(func(ctx context.Context, q *dbgen.Queries) error {
		rules, err := settings.LoadSnapshot(ctx, q, s.Res.StoreID, before.ID)
		if err != nil {
			return err
		}
		if got := rules.BusinessDayEnd(); got != "00:00" {
			t.Errorf("snapshot business day end = %s, want 00:00 as when taken", got)
		}
		if got := rules.BusinessHours(); got != (settings.TimeRange{Open: "09:00", Close: "22:00"}) {
			t.Errorf("snapshot business hours = %v, want 09:00-22:00 as when taken", got)
		}
		after, err := settings.TakeSnapshot(ctx, q, s.Res.TenantID, s.Res.StoreID, time.Now())
		if err != nil {
			return err
		}
		if got := after.Rules.BusinessHours(); got != (settings.TimeRange{Open: "10:00", Close: "21:00"}) {
			t.Fatalf("returned rules = %v", got)
		}
		if after.ID == before.ID {
			t.Errorf("snapshot after the change reused %s, want a new one", before.ID)
		}
		if rules, err = settings.LoadSnapshot(ctx, q, s.Res.StoreID, after.ID); err != nil {
			return err
		}
		if got := rules.BusinessHours(); got != (settings.TimeRange{Open: "10:00", Close: "21:00"}) {
			t.Errorf("new snapshot business hours = %v, want 10:00-21:00", got)
		}
		return nil
	})
}

func TestEveryChangeIsInTheLog(t *testing.T) {
	s := open(t)
	start := time.Now()
	s.change(s.owner, "business_day_end", "02:00", day(1), http.StatusOK)
	s.change(s.owner, "business_day_end", "03:00", day(1), http.StatusOK)
	s.change(s.owner, "business_day_end", nil, day(5), http.StatusOK)
	s.change(s.owner, "business_hours", map[string]any{"open": "10:00", "close": "21:00"}, day(1), http.StatusOK)
	manager := s.hire("张店长", "002", "manager", "店长")

	for _, ch := range s.Channels() {
		t.Run(ch.Name, func(t *testing.T) {
			r := ch.Call(t, manager, "list_setting_changes", map[string]any{"key": "business_day_end"})
			if r.Status != http.StatusOK {
				t.Fatalf("list_setting_changes: %d %v %v", r.Status, r.Body, r.Err)
			}
			type entry struct {
				old, value          any
				oldDefault, isReset bool
				from                string
			}
			// 最新的在前。
			want := []entry{
				{"03:00", "00:00", false, true, day(5)},
				{"02:00", "03:00", false, false, day(1)},
				{"00:00", "02:00", true, false, day(1)},
			}
			changes := r.Body["changes"].([]any)
			if len(changes) != len(want) {
				t.Fatalf("got %d changes %v, want %d", len(changes), changes, len(want))
			}
			for i, w := range want {
				c := changes[i].(map[string]any)
				got := entry{c["old_value"], c["value"], c["old_is_default"] == true, c["is_default"] == true, c["effective_from"].(string)}
				if got != w {
					t.Errorf("change %d = %+v, want %+v", i, got, w)
				}
				by := c["changed_by"].(map[string]any)
				when, _ := time.Parse(time.RFC3339Nano, c["changed_at"].(string))
				if by["id"] != s.owner.StaffID.String() || by["name"] != "王老板" || when.Before(start.Add(-time.Second)) || when.After(time.Now()) {
					t.Errorf("change %d by %v at %v, want 王老板 just now", i, by, c["changed_at"])
				}
			}
			pending := setting(t, ch.Call(t, s.owner, "get_settings", map[string]any{"date": day(1)}), "business_day_end")["upcoming"].([]any)
			if len(pending) != 1 || pending[0].(map[string]any)["is_default"] != true || pending[0].(map[string]any)["value"] != "00:00" {
				t.Fatalf("upcoming on day 1 = %v, want reset to default from day 5", pending)
			}
			reset := setting(t, ch.Call(t, s.owner, "get_settings", map[string]any{"date": day(5)}), "business_day_end")
			if reset["value"] != "00:00" || reset["is_default"] != true || reset["effective_from"] != nil {
				t.Fatalf("after reset: %v, want system default", reset)
			}
			all := ch.Call(t, manager, "list_setting_changes", map[string]any{})
			if n := len(all.Body["changes"].([]any)); n != 4 {
				t.Fatalf("unfiltered log has %d changes, want 4", n)
			}
		})
	}
}

// changeCount 返回修改记录的条数。
func (s *shop) changeCount() int {
	s.t.Helper()
	r := s.HTTP(s.t, &s.owner, "list_setting_changes", map[string]any{})
	if r.Status != http.StatusOK {
		s.t.Fatalf("list_setting_changes: %d %v", r.Status, r.Body)
	}
	return len(r.Body["changes"].([]any))
}

func TestInvalidChangesAreRejected(t *testing.T) {
	s := open(t)
	cases := []struct {
		name       string
		key        string
		value      any
		from       string
		wantDetail string
	}{
		{"effective before today", "business_hours", map[string]any{"open": "10:00", "close": "21:00"}, day(-1), "生效日期不能早于今天（" + day(0) + "）"},
		// 当天改营业日结束时间，会改变今天已经发生的业务属于哪一天。
		{"day end effective today", "business_day_end", "02:00", day(0), "营业日结束时间最早从明天（" + day(1) + "）开始执行"},
		{"unknown setting", "no_such_setting", "02:00", day(1), "没有这项设置：no_such_setting"},
		{"not a time", "business_day_end", "0:30", day(1), "营业日结束时间的格式是 \"HH:MM\""},
		{"day end at noon", "business_day_end", "12:00", day(1), "营业日结束时间要在 00:00 到 11:59 之间"},
		{"hours with wrong shape", "business_hours", "09:00-22:00", day(1), "营业时段的格式是 {\"open\": \"HH:MM\", \"close\": \"HH:MM\"}"},
		{"hours with extra field", "business_hours", map[string]any{"open": "09:00", "close": "22:00", "lunch": "12:00"}, day(1), "营业时段的格式是 {\"open\": \"HH:MM\", \"close\": \"HH:MM\"}"},
		{"open not before close", "business_hours", map[string]any{"open": "22:00", "close": "09:00"}, day(1), "开门时间要早于关门时间"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s.t = t
			if r := s.change(s.owner, c.key, c.value, c.from, http.StatusConflict); r.Detail() != c.wantDetail {
				t.Fatal(r)
			}
		})
	}
	s.t = t
	if n := s.changeCount(); n != 0 {
		t.Fatalf("%d changes recorded after rejected calls, want 0", n)
	}
	// 其他设置可以今天生效，营业日结束时间可以明天生效。
	s.change(s.owner, "business_hours", map[string]any{"open": "10:00", "close": "21:00"}, day(0), http.StatusOK)
	s.change(s.owner, "business_day_end", "02:00", day(1), http.StatusOK)
}

func TestPermissionDeniedOnBothChannels(t *testing.T) {
	s := open(t)
	manager := s.hire("张店长", "002", "manager", "店长") // 有操作日志，没有门店设置
	stylist := s.hire("小王", "003", "stylist", "发型师") // 两项都没有
	change := map[string]any{"key": "business_day_end", "value": "02:00", "effective_from": day(1)}
	cases := []struct {
		name   string
		caller ops.Caller
		op     string
		args   any
	}{
		{"change without settings.manage", manager, "change_setting", change},
		{"log without audit_log.view", stylist, "list_setting_changes", map[string]any{}},
	}
	for _, ch := range s.Channels() {
		for _, c := range cases {
			t.Run(ch.Name+"/"+c.name, func(t *testing.T) {
				if r := ch.Call(t, c.caller, c.op, c.args); r.Status != http.StatusForbidden || r.Detail() != "permission denied" {
					t.Fatalf("got %d %v %v, want 403", r.Status, r.Body, r.Err)
				}
			})
		}
	}
	if n := s.changeCount(); n != 0 {
		t.Fatalf("%d changes recorded after denied calls, want 0", n)
	}
}

func TestAICannotChangeSettingsDirectly(t *testing.T) {
	s := open(t)
	r := s.AI(t, s.owner, "change_setting", map[string]any{"key": "business_day_end", "value": "02:00", "effective_from": day(1)})
	optest.RequireDraftCreated(t, r, s.changeCount() == 0)
}

func TestChangesAndSnapshotsCannotBeAlteredOrDeleted(t *testing.T) {
	s := open(t)
	s.change(s.owner, "business_day_end", "02:00", day(1), http.StatusOK)
	s.inTenant(func(ctx context.Context, q *dbgen.Queries) error {
		_, err := settings.TakeSnapshot(ctx, q, s.Res.TenantID, s.Res.StoreID, time.Now())
		return err
	})
	for _, stmt := range []string{
		"UPDATE setting_changes SET value = '\"03:00\"'",
		"DELETE FROM setting_changes",
		"UPDATE settings_snapshots SET rules = '{}'",
		"DELETE FROM settings_snapshots",
	} {
		t.Run(stmt, func(t *testing.T) {
			_, err := dbtest.AppTx(t, s.Pool, s.Res.TenantID).Exec(context.Background(), stmt)
			if err == nil || !strings.Contains(err.Error(), "permission denied") {
				t.Fatalf("err = %v, want permission denied", err)
			}
		})
	}
}

func TestSnapshotOfAnotherStoreIsNotFound(t *testing.T) {
	s := open(t)
	var other uuid.UUID
	var snap settings.Snapshot
	s.inTenant(func(ctx context.Context, q *dbgen.Queries) error {
		st, err := q.CreateStore(ctx, dbgen.CreateStoreParams{TenantID: s.Res.TenantID, Name: "二店"})
		if err != nil {
			return err
		}
		other = st.ID
		snap, err = settings.TakeSnapshot(ctx, q, s.Res.TenantID, other, time.Now())
		return err
	})
	s.inTenant(func(ctx context.Context, q *dbgen.Queries) error {
		if _, err := settings.LoadSnapshot(ctx, q, s.Res.StoreID, snap.ID); !errors.Is(err, ops.ErrNotFound) {
			t.Fatalf("loading another store's snapshot: err = %v, want not found", err)
		}
		return nil
	})
}

func TestConcurrentChangesToOneSettingKeepTheTrail(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	tx := dbtest.AppTx(t, s.Pool, s.Res.TenantID)
	// 一次修改正在进行：已锁住这项设置、写下修改，尚未提交。
	q := dbgen.New(tx)
	if err := q.LockSettingKey(ctx, dbgen.LockSettingKeyParams{StoreID: s.Res.StoreID, Key: "business_day_end"}); err != nil {
		t.Fatal(err)
	}
	first := dbgen.AddSettingChangeParams{
		TenantID: s.Res.TenantID, StoreID: s.Res.StoreID, Key: "business_day_end",
		Value: []byte(`"02:00"`), OldValue: []byte(`"00:00"`), OldIsDefault: true,
		EffectiveFrom: pgtype.Date{Time: settings.Date(time.Now()).AddDate(0, 0, 1), Valid: true}, ChangedBy: s.owner.StaffID,
	}
	if _, err := q.AddSettingChange(ctx, first); err != nil {
		t.Fatal(err)
	}

	done := make(chan optest.Result, 1)
	go func() {
		done <- s.HTTP(t, &s.owner, "change_setting", map[string]any{"key": "business_day_end", "value": "03:00", "effective_from": day(1)})
	}()
	optest.AssertWaiting(t, s.Pool, done, 1)
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if r := <-done; r.Status != http.StatusOK || r.Body["old_value"] != "02:00" || r.Body["old_is_default"] != false {
		t.Fatalf("second change = %d %v, want its old value to be the first change's 02:00", r.Status, r.Body)
	}
}

func TestChoiceAndIntegerValidation(t *testing.T) {
	s := open(t)
	for _, tc := range []struct {
		key        string
		value      any
		wantDetail string
	}{
		{settings.KeyMemberPriceRule, "anything", "会员价取价的做法无效"}, {settings.KeyMemberPriceRule, 1, "会员价取价须选择一种做法"},
		{settings.KeyPointsPerRechargeYuan, -1, "充值积分须为 0 到 100000 的整数"}, {settings.KeyPointsPerRechargeYuan, 100001, "充值积分须为 0 到 100000 的整数"},
		{settings.KeyPointsPerRechargeYuan, 1.5, "充值积分须为 0 到 100000 的整数"}, {settings.KeyPointsPerRechargeYuan, "10", "充值积分须为 0 到 100000 的整数"},
	} {
		if r := s.change(s.owner, tc.key, tc.value, day(0), 409); r.Detail() != tc.wantDetail {
			t.Fatal(r)
		}
	}
	if s.changeCount() != 0 {
		t.Fatal("invalid settings persisted")
	}
}

func TestChoiceAndIntegerRulesAndSnapshot(t *testing.T) {
	s := open(t)
	s.inTenant(func(ctx context.Context, q *dbgen.Queries) error {
		r, err := settings.Effective(ctx, q, s.Res.StoreID, settings.Date(time.Now()))
		if err != nil {
			return err
		}
		if r.MemberPriceRule() != "member_first" || r.PointsPerRechargeYuan() != 0 {
			t.Fatal("wrong defaults")
		}
		return nil
	})
	s.change(s.owner, settings.KeyMemberPriceRule, "lowest", day(0), 200)
	s.change(s.owner, settings.KeyPointsPerRechargeYuan, 100000, day(0), 200)
	var snapshot settings.Snapshot
	s.inTenant(func(ctx context.Context, q *dbgen.Queries) error {
		var err error
		snapshot, err = settings.TakeSnapshot(ctx, q, s.Res.TenantID, s.Res.StoreID, time.Now())
		return err
	})
	s.change(s.owner, settings.KeyMemberPriceRule, "member_first", day(0), 200)
	s.change(s.owner, settings.KeyPointsPerRechargeYuan, 1, day(0), 200)
	s.inTenant(func(ctx context.Context, q *dbgen.Queries) error {
		r, err := settings.LoadSnapshot(ctx, q, s.Res.StoreID, snapshot.ID)
		if err != nil {
			return err
		}
		if r.MemberPriceRule() != "lowest" || r.PointsPerRechargeYuan() != 100000 {
			t.Fatal("snapshot changed")
		}
		r, err = settings.Effective(ctx, q, s.Res.StoreID, settings.Date(time.Now()))
		if err != nil {
			return err
		}
		if r.MemberPriceRule() != "member_first" || r.PointsPerRechargeYuan() != 1 {
			t.Fatal("readers ignored setting")
		}
		return nil
	})
	for _, ch := range s.Channels() {
		r := ch.Call(t, s.owner, "get_settings", map[string]any{})
		choice := setting(t, r, settings.KeyMemberPriceRule)
		integer := setting(t, r, settings.KeyPointsPerRechargeYuan)
		if choice["kind"] != "choice" || len(choice["options"].([]any)) != 2 || choice["value"] != "member_first" || integer["kind"] != "integer" || integer["value"] != float64(1) || integer["min"] != float64(0) || integer["max"] != float64(100000) {
			t.Fatal(choice, integer)
		}
	}
}

func TestSettingsOfAnotherStoreDoNotApply(t *testing.T) {
	s := open(t)
	day := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	s.inTenant(func(ctx context.Context, q *dbgen.Queries) error {
		st, err := q.CreateStore(ctx, dbgen.CreateStoreParams{TenantID: s.Res.TenantID, Name: "二店"})
		if err != nil {
			return err
		}
		_, err = q.AddSettingChange(ctx, dbgen.AddSettingChangeParams{
			TenantID: s.Res.TenantID, StoreID: st.ID, Key: settings.KeyBusinessDayEnd, Value: []byte(`"04:00"`), OldValue: []byte(`"00:00"`), OldIsDefault: true,
			EffectiveFrom: pgtype.Date{Time: day.AddDate(0, 0, -1), Valid: true}, ChangedBy: s.Res.OwnerID,
		})
		if err != nil {
			return err
		}
		other, err := settings.Effective(ctx, q, st.ID, day)
		if err != nil || other.BusinessDayEnd() != "04:00" {
			t.Fatalf("other store's own setting = %q, %v", other.BusinessDayEnd(), err)
		}
		own, err := settings.Effective(ctx, q, s.Res.StoreID, day)
		if err != nil || own.BusinessDayEnd() != "00:00" {
			t.Fatalf("own store picked up another store's setting: %q, %v", own.BusinessDayEnd(), err)
		}
		// 03:00 按二店的 04:00 算属于前一天，按本店默认的 00:00 算属于当天。
		at := time.Date(2026, 1, 3, 3, 0, 0, 0, settings.Location)
		days, err := settings.BusinessDates(ctx, q, s.Res.StoreID, []time.Time{at})
		if err != nil || !days[0].Equal(time.Date(2026, 1, 3, 0, 0, 0, 0, time.UTC)) {
			t.Fatalf("own store business date = %v, %v", days, err)
		}
		return nil
	})
}

func TestTextSettingValidationAndReadBack(t *testing.T) {
	s := open(t)
	today := day(0)
	for _, tc := range []struct {
		value  any
		detail string
	}{
		{123, "小票抬头须为单行文字"},
		{strings.Repeat("字", 61), "小票抬头最多 60 个字"},
		{"第一行\n第二行", "小票抬头不能包含换行"},
	} {
		r := s.HTTP(t, &s.owner, "change_setting", map[string]any{"key": settings.KeyReceiptHeader, "value": tc.value, "effective_from": today})
		if r.Status != http.StatusConflict || r.Body["detail"] != tc.detail {
			t.Fatalf("value %v: %d %v", tc.value, r.Status, r.Body)
		}
	}
	header := strings.Repeat("头", 60)
	if r := s.change(s.owner, settings.KeyReceiptHeader, header, today, http.StatusOK); r.Status != http.StatusOK {
		t.Fatal(r)
	}
	for _, ch := range s.Channels() {
		got := setting(t, ch.Call(t, s.owner, "get_settings", map[string]any{"date": today}), settings.KeyReceiptHeader)
		if got["value"] != header || got["is_default"] != false {
			t.Fatalf("%s receipt_header = %v", ch.Name, got)
		}
	}
	if r := s.change(s.owner, settings.KeyReceiptHeader, "", today, http.StatusOK); r.Status != http.StatusOK {
		t.Fatal(r)
	}
	got := setting(t, s.HTTP(t, &s.owner, "get_settings", map[string]any{"date": today}), settings.KeyReceiptHeader)
	if got["value"] != "" || got["is_default"] != false {
		t.Fatal(got)
	}
	if r := s.change(s.owner, settings.KeyReceiptHeader, nil, today, http.StatusOK); r.Status != http.StatusOK {
		t.Fatal(r)
	}
	got = setting(t, s.HTTP(t, &s.owner, "get_settings", map[string]any{"date": today}), settings.KeyReceiptHeader)
	if got["value"] != "" || got["is_default"] != true {
		t.Fatal(got)
	}
}

// TestEveryCatalogueSettingHasKnownGroup 检查目录里每项设置都有设置页的已知分组。
func TestEveryCatalogueSettingHasKnownGroup(t *testing.T) {
	known := map[settings.SettingGroup]bool{
		settings.GroupBusiness:    true,
		settings.GroupBooking:     true,
		settings.GroupRotation:    true,
		settings.GroupCashier:     true,
		settings.GroupAftersale:   true,
		settings.GroupPerformance: true,
		settings.GroupReceipt:     true,
		settings.GroupAI:          true,
	}
	for _, d := range settings.Catalogue {
		if !known[d.Group] {
			t.Errorf("%s: group %q is not a known setting group", d.Key, d.Group)
		}
	}
}

// TestGetSettingsReturnsGroupsInDisplayOrder 检查 get_settings 返回分组和每项设置的 group。
func TestGetSettingsReturnsGroupsInDisplayOrder(t *testing.T) {
	s := open(t)
	want := []map[string]any{
		{"key": "business", "label": "营业"},
		{"key": "booking", "label": "预约"},
		{"key": "rotation", "label": "轮牌"},
		{"key": "cashier", "label": "收银与卡"},
		{"key": "aftersale", "label": "售后"},
		{"key": "performance", "label": "业绩与提成"},
		{"key": "receipt", "label": "小票"},
		{"key": "ai", "label": "AI"},
	}
	for _, ch := range s.Channels() {
		t.Run(ch.Name, func(t *testing.T) {
			r := ch.Call(t, s.owner, "get_settings", map[string]any{})
			if r.Status != http.StatusOK {
				t.Fatalf("get_settings: %d %v %v", r.Status, r.Body, r.Err)
			}
			got := r.Body["groups"].([]any)
			if len(got) != len(want) {
				t.Fatalf("groups = %v, want %d groups", got, len(want))
			}
			for i, w := range want {
				g := got[i].(map[string]any)
				if g["key"] != w["key"] || g["label"] != w["label"] {
					t.Errorf("group %d = %v, want %v", i, g, w)
				}
			}
			if group := setting(t, r, settings.KeyAIDailyDigestAt)["group"]; group != "ai" {
				t.Fatalf("ai_daily_digest_at group = %v, want ai", group)
			}
			if group := setting(t, r, "collection_channel_cash")["group"]; group != "cashier" {
				t.Fatalf("collection_channel_cash group = %v, want cashier", group)
			}
		})
	}
}

// TestDeclareRejectsInvalidGroup 检查 Declare 拒绝没有分组或分组未知的设置。
func TestDeclareRejectsInvalidGroup(t *testing.T) {
	for _, tc := range []struct {
		name  string
		group settings.SettingGroup
		want  string
	}{
		{"missing", "", `settings: setting declare_invalid_group has invalid group ""`},
		{"unknown", "no_such_group", `settings: setting declare_invalid_group has invalid group "no_such_group"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			defer func() {
				if got := recover(); got != tc.want {
					t.Fatalf("Declare panicked with %v, want %s", got, tc.want)
				}
			}()
			settings.Declare(settings.Def{Key: "declare_invalid_group", Group: tc.group})
		})
	}
}
