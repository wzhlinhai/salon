package staff_test

import (
	"context"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/db"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/dbtest"
	"github.com/wzhlinhai/salon/backend/internal/optest"
	"github.com/wzhlinhai/salon/backend/internal/perm"
)

type shop struct {
	*optest.Shop
	t *testing.T
}

func open(t *testing.T) *shop { return &shop{Shop: optest.OpenShop(t), t: t} }

// call 用登录凭证通过 HTTP 调用；want 不为 0 时检查状态码。
func (s *shop) call(token, op string, args any, want int) optest.Result {
	s.t.Helper()
	return s.Call(s.t, token, op, args, want)
}

// ai 以登录凭证对应的员工本人身份调用 AI 工具。
func (s *shop) ai(token, op string, args any) optest.Result {
	s.t.Helper()
	caller, ok := s.CallerFor(s.t, token)
	if !ok {
		return optest.Result{Status: http.StatusUnauthorized}
	}
	return s.AI(s.t, caller, op, args)
}

func permissions(r optest.Result) map[string]map[string]any {
	out := map[string]map[string]any{}
	for _, p := range r.Body["permissions"].([]any) {
		m := p.(map[string]any)
		out[m["permission"].(string)] = m
	}
	return out
}

func TestOwnerLogsInWithAllPermissions(t *testing.T) {
	s := open(t)
	me := s.call(s.Owner, "get_me", map[string]any{}, http.StatusOK)
	if me.Body["is_owner"] != true {
		t.Fatalf("is_owner = %v, want true", me.Body["is_owner"])
	}
	if got := len(permissions(me)); got != len(perm.Catalogue) {
		t.Fatalf("owner has %d permissions, want all %d", got, len(perm.Catalogue))
	}
}

func TestLoginRejectsWrongPasswordAndUnknownAccount(t *testing.T) {
	s := open(t)
	for _, c := range []struct{ account, password string }{{"boss", "wrong-password"}, {"nobody", optest.OwnerPassword}} {
		if code, _ := s.Login(t, c.account, c.password); code != http.StatusUnauthorized {
			t.Errorf("login %s/%s = %d, want 401", c.account, c.password, code)
		}
	}
}

func TestPasswordsAreStoredOnlyAsHashes(t *testing.T) {
	s := open(t)
	s.Hire("小李", "002", "xiaoli")
	rows, err := s.Pool.Query(context.Background(), "SELECT login_account, password_hash FROM staff WHERE login_account IS NOT NULL")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		var account, hash string
		if err := rows.Scan(&account, &hash); err != nil {
			t.Fatal(err)
		}
		n++
		if !strings.HasPrefix(hash, "$argon2id$") || strings.Contains(hash, "password") {
			t.Errorf("%s: stored %q, want an argon2id hash only", account, hash)
		}
	}
	if n != 2 {
		t.Fatalf("checked %d accounts, want 2", n)
	}
}

func TestDeactivatedStaffCannotLoginButKeepsName(t *testing.T) {
	s := open(t)
	id, token := s.Hire("小李", "002", "xiaoli", s.Role("发型师"))
	s.call(token, "get_me", map[string]any{}, http.StatusOK)

	s.call(s.Owner, "deactivate_staff", map[string]any{"staff_id": id}, http.StatusOK)

	// 已签发的凭证立即失效，也不能再登录。
	s.call(token, "get_me", map[string]any{}, http.StatusUnauthorized)
	if code, _ := s.Login(t, "xiaoli", "password-xiaoli"); code != http.StatusUnauthorized {
		t.Fatalf("deactivated login = %d, want 401", code)
	}

	// 员工记录保留，历史单据仍能显示姓名。
	list := s.call(s.Owner, "list_staff", map[string]any{}, http.StatusOK)
	var found map[string]any
	for _, st := range list.Body["staff"].([]any) {
		if m := st.(map[string]any); m["id"] == id.String() {
			found = m
		}
	}
	if found == nil || found["name"] != "小李" || found["active"] != false || found["deactivated_at"] == nil {
		t.Fatalf("deactivated staff in list = %v, want name kept and inactive", found)
	}

	// 恢复后可以再登录。
	s.call(s.Owner, "reactivate_staff", map[string]any{"staff_id": id}, http.StatusOK)
	s.call(token, "get_me", map[string]any{}, http.StatusUnauthorized)
	s.call(s.MustLogin("xiaoli", "password-xiaoli"), "get_me", map[string]any{}, http.StatusOK)
}

func TestStaffRowsCannotBeDeleted(t *testing.T) {
	s := open(t)
	id, _ := s.Hire("小李", "002", "xiaoli")
	_, err := dbtest.AppTx(t, s.Pool, s.Res.TenantID).Exec(context.Background(), "DELETE FROM staff WHERE id = $1", id)
	if err == nil || !strings.Contains(err.Error(), "permission denied") {
		t.Fatalf("delete staff: err = %v, want permission denied", err)
	}
}

func TestDefaultRolesMatchADR(t *testing.T) {
	s := open(t)
	roles := s.call(s.Owner, "list_roles", map[string]any{}, http.StatusOK).Body["roles"].([]any)
	if len(roles) != 1+len(perm.DefaultRoles) {
		t.Fatalf("got %d roles, want owner + %d defaults", len(roles), len(perm.DefaultRoles))
	}
	var order []string
	byName := map[string]map[string]any{}
	for _, r := range roles {
		order = append(order, r.(map[string]any)["name"].(string))
		m := r.(map[string]any)
		byName[m["name"].(string)] = m
	}
	if got := strings.Join(order, ","); got != "老板,店长,发型师,助理,前台" {
		t.Errorf("role order = %s, want 老板,店长,发型师,助理,前台", got)
	}
	if byName["老板"]["is_owner"] != true {
		t.Fatalf("老板 role = %v, want is_owner", byName["老板"])
	}
	// 老板角色没有权限行，但 list_roles 要把全部权限列出来，AI 才知道老板带 payroll.manage 等权限。
	if got := permissions(optest.Result{Body: byName["老板"]}); len(got) != len(perm.Catalogue) || got["payroll.manage"] == nil {
		t.Errorf("老板 permissions = %d 项，want %d 项且含 payroll.manage", len(got), len(perm.Catalogue))
	}
	for _, d := range perm.DefaultRoles {
		got := permissions(optest.Result{Body: byName[d.Name]})
		if len(got) != len(d.Grants) {
			t.Errorf("%s: %d permissions, want %d", d.Name, len(got), len(d.Grants))
		}
	}
	stylist := permissions(optest.Result{Body: byName["发型师"]})
	if e := stylist["order.edit"]; e["scope"] != "self" || e["window_days"] != 0.0 {
		t.Errorf("发型师 order.edit = %v, want self, same day", e)
	}
	if _, ok := stylist["order.void"]; ok {
		t.Errorf("发型师 should not have order.void")
	}
}

func TestInsufficientPermissionRejectedOnBothChannels(t *testing.T) {
	s := open(t)
	_, stylist := s.Hire("小李", "002", "xiaoli", s.Role("发型师"))
	for _, op := range []string{"list_staff", "create_role"} {
		args := map[string]any{}
		if op == "create_role" {
			args = map[string]any{"name": "x", "permissions": []any{}}
		}
		if r := s.call(stylist, op, args, 0); r.Status != http.StatusForbidden || r.Detail() != "permission denied" {
			t.Errorf("http %s = %d, want 403", op, r.Status)
		}
	}
	if r := s.ai(stylist, "list_staff", map[string]any{}); r.Status != http.StatusForbidden || r.Detail() != "permission denied" {
		t.Errorf("ai list_staff = %d, want 403", r.Status)
	}
	// 发型师看得到自己的权限，用于决定显示哪些页面。
	me := permissions(s.call(stylist, "get_me", map[string]any{}, http.StatusOK))
	if _, ok := me["staff.manage"]; ok {
		t.Errorf("发型师 get_me lists staff.manage")
	}
	if _, ok := me["order.create"]; !ok {
		t.Errorf("发型师 get_me missing order.create")
	}
}

func TestMultipleRolesUnionWithWidestLimits(t *testing.T) {
	s := open(t)
	mk := func(name string, scope string, days int) uuid.UUID {
		r := s.call(s.Owner, "create_role", map[string]any{"name": name, "permissions": []any{
			map[string]any{"permission": "order.edit", "scope": scope, "window_days": days},
		}}, http.StatusOK)
		return uuid.MustParse(r.Body["id"].(string))
	}
	a := mk("A", "self", 3)
	b := mk("B", "store", 1)
	_, token := s.Hire("小李", "002", "xiaoli", a, b, s.Role("前台"))

	me := permissions(s.call(token, "get_me", map[string]any{}, http.StatusOK))
	if e := me["order.edit"]; e["scope"] != "store" || e["window_days"] != 3.0 {
		t.Fatalf("order.edit = %v, want store scope and 3 days", e)
	}
	if _, ok := me["payment.collect"]; !ok {
		t.Fatalf("missing payment.collect from 前台 role: %v", me)
	}
}

func TestLastActiveOwnerCannotBeRemoved(t *testing.T) {
	s := open(t)
	owner := s.Res.OwnerID
	if r := s.call(s.Owner, "set_staff_roles", map[string]any{"staff_id": owner, "role_ids": []any{}}, http.StatusConflict); r.Detail() != "至少要保留一名在职老板" {
		t.Fatal(r)
	}
	if r := s.call(s.Owner, "deactivate_staff", map[string]any{"staff_id": owner}, http.StatusConflict); r.Detail() != "至少要保留一名在职老板" {
		t.Fatal(r)
	}

	// 有两名老板时可以互相删除，但删到最后一名为止。
	second, _ := s.Hire("李老板", "002", "boss2", s.Role("老板"))
	s.call(s.Owner, "set_staff_roles", map[string]any{"staff_id": second, "role_ids": []any{}}, http.StatusOK)
	if r := s.call(s.Owner, "set_staff_roles", map[string]any{"staff_id": owner, "role_ids": []any{}}, http.StatusConflict); r.Detail() != "至少要保留一名在职老板" {
		t.Fatal(r)
	}
}

// 两名老板同时互相删除时，必须有一个被拒绝。测试自己扮演先到的那一方：
// 锁住老板角色、删掉老板 A，在提交前让另一个请求去删老板 B。另一个请求必须等锁，
// 并在 A 的删除提交后看到只剩 B，从而被拒绝。没有锁的话，两边都会成功，门店没有老板。
func TestConcurrentOwnerRemovalKeepsOneOwner(t *testing.T) {
	s := open(t)
	second, _ := s.Hire("李老板", "002", "boss2", s.Role("老板"))
	ctx := context.Background()
	tx := dbtest.AppTx(t, s.Pool, s.Res.TenantID)
	q := dbgen.New(tx)
	if _, err := q.LockOwnerRole(ctx, s.Res.StoreID); err != nil {
		t.Fatal(err)
	}
	if err := q.DeleteStaffRoles(ctx, dbgen.DeleteStaffRolesParams{StaffID: s.Res.OwnerID}); err != nil {
		t.Fatal(err)
	}

	done := make(chan optest.Result, 1)
	go func() {
		done <- s.HTTPWithToken(t, s.Owner, "set_staff_roles",
			map[string]any{"staff_id": second, "role_ids": []any{}})
	}()
	optest.AssertWaiting(t, s.Pool, done, 1)
	// 老板 A 的凭证此时还有效（删除尚未提交）。提交后，等待中的请求继续执行。
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if r := <-done; r.Status != http.StatusConflict || r.Detail() != "至少要保留一名在职老板" {
		t.Fatalf("second removal succeeded; want it rejected so one owner remains")
	}

	var owners int64
	err := db.InTenant(ctx, s.Pool, s.Res.TenantID, func(q *dbgen.Queries) error {
		var err error
		owners, err = q.CountActiveOwners(ctx, s.Res.StoreID)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if owners != 1 {
		t.Fatalf("%d active owners, want 1", owners)
	}
}

func TestOnlyOwnerGrantsOrRemovesOwnerRole(t *testing.T) {
	s := open(t)
	_, manager := s.Hire("张店长", "002", "manager", s.Role("店长"))
	other, _ := s.Hire("小李", "003", "xiaoli")
	if r := s.call(manager, "set_staff_roles", map[string]any{"staff_id": other, "role_ids": []any{s.Role("老板")}}, http.StatusForbidden); r.Detail() != "permission denied" {
		t.Fatal(r)
	}
	if r := s.call(manager, "set_staff_roles", map[string]any{"staff_id": s.Res.OwnerID, "role_ids": []any{}}, http.StatusForbidden); r.Detail() != "permission denied" {
		t.Fatal(r)
	}
	// 店长可以分配不超过自己的角色。
	s.call(manager, "set_staff_roles", map[string]any{"staff_id": other, "role_ids": []any{s.Role("发型师")}}, http.StatusOK)
}

func TestCannotGrantBeyondOwnPermissions(t *testing.T) {
	s := open(t)
	// 店长默认没有角色权限管理；建一个"店长 + 角色权限管理"的角色给他。
	roles := s.call(s.Owner, "list_roles", map[string]any{}, http.StatusOK).Body["roles"].([]any)
	var managerPerms []any
	for _, r := range roles {
		if m := r.(map[string]any); m["name"] == "店长" {
			managerPerms = m["permissions"].([]any)
		}
	}
	managerPerms = append(managerPerms, map[string]any{"permission": "role.manage"})
	r := s.call(s.Owner, "create_role", map[string]any{"name": "店长加角色管理", "permissions": managerPerms}, http.StatusOK)
	_, manager := s.Hire("张店长", "002", "manager", uuid.MustParse(r.Body["id"].(string)))

	editWithin := map[string]any{"permission": "order.edit", "scope": "store", "window_days": 7}
	editBeyond := map[string]any{"permission": "order.edit", "scope": "store", "window_days": 30}
	settings := map[string]any{"permission": "settings.manage"}

	if r := s.call(manager, "create_role", map[string]any{"name": "越权1", "permissions": []any{settings}}, http.StatusForbidden); r.Detail() != "permission denied" {
		t.Fatal(r)
	}
	if r := s.call(manager, "create_role", map[string]any{"name": "越权2", "permissions": []any{editBeyond}}, http.StatusForbidden); r.Detail() != "permission denied" {
		t.Fatal(r)
	}
	s.call(manager, "create_role", map[string]any{"name": "可以", "permissions": []any{editWithin}}, http.StatusOK)

	// 不能把超过自己的角色分配给别人，也不能管理权限比自己大的员工。
	settingsRole := s.call(s.Owner, "create_role", map[string]any{"name": "设置", "permissions": []any{settings}}, http.StatusOK)
	other, _ := s.Hire("小李", "003", "xiaoli")
	if r := s.call(manager, "set_staff_roles", map[string]any{"staff_id": other, "role_ids": []any{settingsRole.Body["id"]}}, http.StatusForbidden); r.Detail() != "permission denied" {
		t.Fatal(r)
	}
	if r := s.call(manager, "set_staff_login", map[string]any{"staff_id": s.Res.OwnerID, "login_account": "boss", "password": "taken-over"}, http.StatusForbidden); r.Detail() != "permission denied" {
		t.Fatal(r)
	}
	if r := s.call(manager, "deactivate_staff", map[string]any{"staff_id": s.Res.OwnerID}, http.StatusForbidden); r.Detail() != "permission denied" {
		t.Fatal(r)
	}
	if r := s.call(manager, "update_role", map[string]any{"role_id": settingsRole.Body["id"], "name": "设置", "permissions": []any{}}, http.StatusForbidden); r.Detail() != "permission denied" {
		t.Fatal(r)
	}

	// 老板角色谁都不能改。
	if r := s.call(s.Owner, "update_role", map[string]any{"role_id": s.Role("老板"), "name": "老板", "permissions": []any{}}, http.StatusConflict); r.Detail() != "老板角色拥有全部权限，不能修改或删除" {
		t.Fatal(r)
	}
}

func TestRevokedPermissionTakesEffectOnNextRequest(t *testing.T) {
	s := open(t)
	id, manager := s.Hire("张店长", "002", "manager", s.Role("店长"))
	s.call(manager, "list_staff", map[string]any{}, http.StatusOK)
	if r := s.ai(manager, "list_staff", map[string]any{}); r.Status != http.StatusOK {
		t.Fatalf("ai list_staff before revoke = %d", r.Status)
	}

	s.call(s.Owner, "set_staff_roles", map[string]any{"staff_id": id, "role_ids": []any{s.Role("发型师")}}, http.StatusOK)

	if r := s.call(manager, "list_staff", map[string]any{}, http.StatusForbidden); r.Detail() != "permission denied" {
		t.Fatal(r)
	}
	if r := s.ai(manager, "list_staff", map[string]any{}); r.Status != http.StatusForbidden || r.Detail() != "permission denied" {
		t.Fatalf("ai list_staff after revoke = %d, want 403", r.Status)
	}
}

func TestChangeMyPassword(t *testing.T) {
	s := open(t)
	_, token := s.Hire("小李", "002", "xiaoli")
	if r := s.call(token, "change_my_password", map[string]any{"old_password": "wrong", "new_password": "new-password"}, http.StatusConflict); r.Detail() != "原密码不正确" {
		t.Fatal(r)
	}
	s.call(token, "change_my_password", map[string]any{"old_password": "password-xiaoli", "new_password": "new-password"}, http.StatusOK)
	s.call(token, "get_me", map[string]any{}, http.StatusUnauthorized)
	s.call(s.MustLogin("xiaoli", "new-password"), "get_me", map[string]any{}, http.StatusOK)
}

func TestDuplicateNumberAndAccountRejected(t *testing.T) {
	s := open(t)
	if r := s.call(s.Owner, "create_staff", map[string]any{"name": "重号", "number": "001", "role_ids": []any{}}, http.StatusConflict); r.Detail() != "员工编号已存在" {
		t.Fatal(r)
	}
	id, _ := s.Hire("小李", "002", "xiaoli")
	if r := s.call(s.Owner, "set_staff_login", map[string]any{"staff_id": id, "login_account": "boss", "password": "password-x"}, http.StatusConflict); r.Detail() != "登录账号已被使用" {
		t.Fatal(r)
	}
}

func TestLevelsAndPositions(t *testing.T) {
	s := open(t)
	lvl := s.call(s.Owner, "create_level", map[string]any{"name": "首席"}, http.StatusOK)
	pos := s.call(s.Owner, "create_position", map[string]any{"name": "大工"}, http.StatusOK)
	r := s.call(s.Owner, "create_staff", map[string]any{
		"name": "小李", "number": "002", "level_id": lvl.Body["id"], "position_id": pos.Body["id"], "role_ids": []any{},
	}, http.StatusOK)
	if r.Body["level"].(map[string]any)["name"] != "首席" || r.Body["position"].(map[string]any)["name"] != "大工" {
		t.Fatalf("staff = %v, want level 首席 and position 大工", r.Body)
	}
	if r := s.call(s.Owner, "create_staff", map[string]any{
		"name": "小王", "number": "003", "level_id": uuid.New(), "role_ids": []any{},
	}, http.StatusConflict); r.Detail() != "没有这个级别，或者它已停用" {
		t.Fatal(r)
	}
}

func TestCannotChangeRolesOfStaffWithMorePermissions(t *testing.T) {
	s := open(t)
	roles := s.call(s.Owner, "list_roles", map[string]any{}, http.StatusOK).Body["roles"].([]any)
	var managerPerms []any
	for _, r := range roles {
		if m := r.(map[string]any); m["name"] == "店长" {
			managerPerms = m["permissions"].([]any)
		}
	}
	senior := s.call(s.Owner, "create_role", map[string]any{"name": "高级店长",
		"permissions": append(managerPerms, map[string]any{"permission": "role.manage"})}, http.StatusOK)
	superior, _ := s.Hire("赵总", "002", "zhao", uuid.MustParse(senior.Body["id"].(string)))
	_, manager := s.Hire("张店长", "003", "manager", s.Role("店长"))

	// 店长能授予"前台"，但对方权限比自己大，不能改对方的角色。
	if r := s.call(manager, "set_staff_roles", map[string]any{"staff_id": superior, "role_ids": []any{s.Role("前台")}}, http.StatusForbidden); r.Detail() != "permission denied" {
		t.Fatal(r)
	}
	if r := s.call(manager, "set_staff_roles", map[string]any{"staff_id": superior,
		"role_ids": []any{senior.Body["id"], s.Role("前台")}}, http.StatusForbidden); r.Detail() != "permission denied" {
		t.Fatal(r)
	}
}

func TestInactiveLevelCannotBeAssignedButCanBeKept(t *testing.T) {
	s := open(t)
	lvl := s.call(s.Owner, "create_level", map[string]any{"name": "首席"}, http.StatusOK)
	id := s.call(s.Owner, "create_staff", map[string]any{
		"name": "小李", "number": "002", "level_id": lvl.Body["id"], "role_ids": []any{},
	}, http.StatusOK).Body["id"]
	s.call(s.Owner, "update_level", map[string]any{"id": lvl.Body["id"], "name": "首席", "active": false}, http.StatusOK)

	// 已有的停用级别可以保留，改别的字段不受影响。
	s.call(s.Owner, "update_staff", map[string]any{"staff_id": id, "name": "小李改名", "number": "002", "level_id": lvl.Body["id"]}, http.StatusOK)
	// 不能再分配给其他员工。
	if r := s.call(s.Owner, "create_staff", map[string]any{
		"name": "小王", "number": "003", "level_id": lvl.Body["id"], "role_ids": []any{},
	}, http.StatusConflict); r.Detail() != "没有这个级别，或者它已停用" {
		t.Fatal(r)
	}
}

func TestRoleListsRequirePermission(t *testing.T) {
	s := open(t)
	_, stylist := s.Hire("小李", "002", "xiaoli", s.Role("发型师"))
	_, manager := s.Hire("张店长", "003", "manager", s.Role("店长"))
	cases := []struct {
		token, op string
		want      int
	}{
		{stylist, "list_roles", http.StatusForbidden},
		{stylist, "list_role_options", http.StatusForbidden},
		{manager, "list_roles", http.StatusForbidden},
		{manager, "list_role_options", http.StatusOK},
		{s.Owner, "list_roles", http.StatusOK},
		{s.Owner, "list_role_options", http.StatusOK},
	}
	for _, c := range cases {
		if r := s.call(c.token, c.op, map[string]any{}, 0); r.Status != c.want || c.want == http.StatusForbidden && r.Detail() != "permission denied" {
			t.Errorf("%s by token %.8s… = %d, want %d", c.op, c.token, r.Status, c.want)
		}
		if r := s.ai(c.token, c.op, map[string]any{}); r.Status != c.want || c.want == http.StatusForbidden && r.Detail() != "permission denied" {
			t.Errorf("ai %s = %d, want %d", c.op, r.Status, c.want)
		}
	}
	opts := s.call(manager, "list_role_options", map[string]any{}, http.StatusOK).Body["roles"].([]any)
	if _, has := opts[0].(map[string]any)["permissions"]; has {
		t.Fatalf("list_role_options exposes permissions: %v", opts[0])
	}
}

// 员工和角色的草稿类写操作在 AI 路径上只创建待确认草稿，不开放的操作对 AI 不存在。
// 即使发起人是老板也一样，业务数据不变。
func TestAICannotExecuteStaffAndRoleWrites(t *testing.T) {
	s := open(t)
	id, _ := s.Hire("小李", "002", "xiaoli")
	// 起草会试跑：在职员工起草不出「恢复在职」，所以备一位已离职的。
	left, _ := s.Hire("小王", "003", "xiaowang")
	s.call(s.Owner, "deactivate_staff", map[string]any{"staff_id": left}, http.StatusOK)
	cases := []struct {
		op   string
		args map[string]any
		want int
	}{
		{"create_staff", map[string]any{"name": "AI", "number": "099", "role_ids": []any{}}, http.StatusConflict},
		{"update_staff", map[string]any{"staff_id": id, "name": "AI 改名", "number": "002"}, http.StatusConflict},
		{"deactivate_staff", map[string]any{"staff_id": id}, http.StatusConflict},
		{"reactivate_staff", map[string]any{"staff_id": left}, http.StatusConflict},
		{"set_staff_roles", map[string]any{"staff_id": id, "role_ids": []any{s.Role("店长")}}, http.StatusConflict},
		{"create_level", map[string]any{"name": "AI 级别"}, http.StatusConflict},
		{"set_staff_login", map[string]any{"staff_id": id, "login_account": "ai-account", "password": "ai-password"}, http.StatusNotFound},
		{"create_role", map[string]any{"name": "AI 角色", "permissions": []any{}}, http.StatusNotFound},
		{"update_role", map[string]any{"role_id": s.Role("前台"), "name": "AI", "permissions": []any{}}, http.StatusNotFound},
		{"delete_role", map[string]any{"role_id": s.Role("前台")}, http.StatusNotFound},
		{"change_my_password", map[string]any{"old_password": optest.OwnerPassword, "new_password": "ai-password"}, http.StatusNotFound},
	}
	before := s.call(s.Owner, "list_staff", map[string]any{}, http.StatusOK).Body
	rolesBefore := s.call(s.Owner, "list_roles", map[string]any{}, http.StatusOK).Body
	auditBefore := s.call(s.Owner, "list_audit_log", map[string]any{}, http.StatusOK).Body
	for _, c := range cases {
		r := s.ai(s.Owner, c.op, c.args)
		if c.want == http.StatusConflict {
			unchanged := reflect.DeepEqual(before, s.call(s.Owner, "list_staff", map[string]any{}, http.StatusOK).Body) &&
				reflect.DeepEqual(rolesBefore, s.call(s.Owner, "list_roles", map[string]any{}, http.StatusOK).Body) &&
				reflect.DeepEqual(auditBefore, s.call(s.Owner, "list_audit_log", map[string]any{}, http.StatusOK).Body)
			optest.RequireDraftCreated(t, r, unchanged)
		} else if r.Status != c.want {
			t.Errorf("ai %s = %d (%v), want %d", c.op, r.Status, r.Err, c.want)
		}
	}
	after := s.call(s.Owner, "list_staff", map[string]any{}, http.StatusOK).Body
	rolesAfter := s.call(s.Owner, "list_roles", map[string]any{}, http.StatusOK).Body
	auditAfter := s.call(s.Owner, "list_audit_log", map[string]any{}, http.StatusOK).Body
	if !reflect.DeepEqual(before, after) || !reflect.DeepEqual(rolesBefore, rolesAfter) || !reflect.DeepEqual(auditBefore, auditAfter) {
		t.Fatalf("AI calls changed data")
	}
	s.MustLogin("boss", optest.OwnerPassword)
}

// TestAIDraftsGrantingFullPhoneRole 证明 AI 起草「给员工分配店长」（店长含 customer.full_phone）能起草成功：
// 单张草稿的试跑按人工通道跑，不会因为 AI 通道没有完整手机号权限就拒掉人工确认能通过的操作。
func TestAIDraftsGrantingFullPhoneRole(t *testing.T) {
	s := open(t)
	id, _ := s.Hire("小李", "002", "xiaoli")
	r := s.ai(s.Owner, "set_staff_roles", map[string]any{"staff_id": id, "role_ids": []any{s.Role("店长")}})
	optest.RequireDraftCreated(t, r, true)
}

func TestStaffOptionsAvailableWithoutStaffManagement(t *testing.T) {
	s := open(t)
	inactive, _ := s.Hire("已离职", "002", "inactive")
	stylistID, token := s.Hire("发型师", "003", "stylist", s.Role("发型师"))
	s.call(s.Owner, "deactivate_staff", map[string]any{"staff_id": inactive}, http.StatusOK)
	caller, ok := s.CallerFor(t, token)
	if !ok {
		t.Fatal("发型师登录失败")
	}
	if caller.Has(perm.StaffManage) {
		t.Fatal("发型师不应有员工管理权限")
	}
	for _, ch := range s.Channels() {
		t.Run(ch.Name, func(t *testing.T) {
			r := ch.Call(t, caller, "list_staff_options", map[string]any{})
			if r.Status != http.StatusOK {
				t.Fatalf("list_staff_options = %d: %v", r.Status, r.Body)
			}
			rows := r.Body["staff"].([]any)
			if len(rows) != 3 {
				t.Fatalf("staff = %v, want 3", rows)
			}
			expected := map[string]map[string]any{
				s.Res.OwnerID.String(): {"id": s.Res.OwnerID.String(), "name": "王老板", "active": true},
				stylistID.String():     {"id": stylistID.String(), "name": "发型师", "active": true},
				inactive.String():      {"id": inactive.String(), "name": "已离职", "active": false},
			}
			for _, row := range rows {
				m := row.(map[string]any)
				if !reflect.DeepEqual(m, expected[m["id"].(string)]) {
					t.Fatalf("unexpected fields or values: %v", m)
				}
			}
			if rows[2].(map[string]any)["id"] != inactive.String() {
				t.Fatalf("inactive staff must be last: %v", rows)
			}
		})
	}
}
