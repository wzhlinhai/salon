package drafts_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/dbtest"
	"github.com/wzhlinhai/salon/backend/internal/optest"
	"github.com/wzhlinhai/salon/backend/internal/settings"
)

// seedDraft 直接放一行草稿，状态、创建时刻和到期时刻由调用者定，供列表的状态和分页测试用。
type seedDraft struct {
	initiator uuid.UUID
	status    string
	createdAt time.Time
	expiresAt time.Time
}

func seedDrafts(t *testing.T, s *optest.Shop, rows []seedDraft) []uuid.UUID {
	t.Helper()
	tx := dbtest.AppTx(t, s.Pool, s.Res.TenantID)
	ids := make([]uuid.UUID, len(rows))
	for i, r := range rows {
		if err := tx.QueryRow(context.Background(), `
			INSERT INTO ai_drafts (tenant_id,store_id,initiator,operation,utterance,params,original_params,summary,status,business_date,expires_at,created_at)
			VALUES ($1,$2,$3,'create_customer','口述','{"name":"原名"}','{"name":"原名"}','种子草稿',$7,$4,$5,$6) RETURNING id`,
			s.Res.TenantID, s.Res.StoreID, r.initiator, settings.Date(s.Now()), r.expiresAt, r.createdAt, r.status).Scan(&ids[i]); err != nil {
			dbtest.Rollback(t, tx)
			t.Fatal(err)
		}
	}
	dbtest.Commit(t, tx)
	return ids
}

func draftIDs(t *testing.T, body map[string]any) []string {
	t.Helper()
	out := []string{}
	for _, raw := range body["drafts"].([]any) {
		out = append(out, raw.(map[string]any)["id"].(string))
	}
	return out
}

// TestListDraftsStatus 证明 list_drafts 默认和 status=pending 只给未过期的待确认草稿，status=decided 给其余全部（含持久化仍是 pending 但已到期的），最新的在前。
func TestListDraftsStatus(t *testing.T) {
	s := optest.OpenShop(t)
	now := time.Date(2026, 11, 27, 12, 0, 0, 0, time.FixedZone("CST", 8*3600))
	s.SetNow(now)
	owner := s.Res.OwnerID
	future, past := now.Add(time.Hour), now.Add(-time.Hour)
	ids := seedDrafts(t, s, []seedDraft{
		{owner, "confirmed", now.Add(-6 * time.Minute), future},
		{owner, "rejected", now.Add(-5 * time.Minute), future},
		{owner, "expired", now.Add(-4 * time.Minute), past},
		{owner, "pending", now.Add(-3 * time.Minute), past},
		{owner, "confirmed_modified", now.Add(-2 * time.Minute), future},
		{owner, "pending", now.Add(-time.Minute), future},
		{owner, "pending", now.Add(-30 * time.Second), future},
	})
	pending := []string{ids[5].String(), ids[6].String()}
	decided := []string{ids[4].String(), ids[3].String(), ids[2].String(), ids[1].String(), ids[0].String()}
	for _, ch := range s.Channels() {
		for _, args := range []map[string]any{{}, {"status": "pending"}} {
			if got := draftIDs(t, ch.Call(t, s.MustCaller(s.Owner), "list_drafts", args).Body); !slices.Equal(got, pending) {
				t.Fatalf("%s pending %v = %v, want %v", ch.Name, args, got, pending)
			}
		}
		list := ch.Call(t, s.MustCaller(s.Owner), "list_drafts", map[string]any{"status": "decided"})
		if got := draftIDs(t, list.Body); !slices.Equal(got, decided) {
			t.Fatalf("%s decided = %v, want %v", ch.Name, got, decided)
		}
		// 持久化仍是 pending 但已到期的，视图里是 expired。
		if status := list.Body["drafts"].([]any)[1].(map[string]any)["status"]; status != "expired" {
			t.Fatalf("%s overdue pending status = %v", ch.Name, status)
		}
	}
	rejected(t, s.HTTPWithToken(t, s.Owner, "list_drafts", map[string]any{"status": "all"}), 422, "validation failed")
}

// TestListDraftsDecidedPaging 证明已处理的草稿最新的在前、每页凑满 50 条调用者看得到的（看不到的不占名额，整批看不到就接着往前取），
// before_id 翻页不重不漏，最后一页不满 50 条；before_id 不存在返回空页。
func TestListDraftsDecidedPaging(t *testing.T) {
	s := optest.OpenShop(t)
	now := time.Date(2026, 11, 27, 12, 0, 0, 0, time.FixedZone("CST", 8*3600))
	s.SetNow(now)
	role := call(t, s, s.Owner, "create_role", map[string]any{"name": "无权", "permissions": []any{}}).Body["id"].(string)
	powerless, token := s.Hire("无权员工", "002", "powerless", uuid.MustParse(role))
	// 最新的 130 条是老板起草的、无权员工看不到（比一批的 100 条还多）；更早的 170 条里每三条有一条看不到。
	var rows []seedDraft
	for i := 0; i < 300; i++ {
		initiator := powerless
		if i >= 170 || i%3 == 2 {
			initiator = s.Res.OwnerID
		}
		status := "rejected"
		if i%2 == 0 {
			status = "confirmed"
		}
		rows = append(rows, seedDraft{initiator, status, now.Add(time.Duration(i-400) * time.Minute), now.Add(time.Hour)})
	}
	ids := seedDrafts(t, s, rows)
	var want []string
	for i := len(rows) - 1; i >= 0; i-- {
		if rows[i].initiator == powerless {
			want = append(want, ids[i].String())
		}
	}
	if len(want) != 114 {
		t.Fatalf("test data: %d visible drafts", len(want))
	}
	for _, ch := range s.Channels() {
		var got []string
		var sizes []int
		args := map[string]any{"status": "decided"}
		for page := 0; page < 5; page++ {
			list := ch.Call(t, s.MustCaller(token), "list_drafts", args)
			if list.Status != 200 {
				t.Fatalf("%s page %d: %v", ch.Name, page, list.Body)
			}
			pageIDs := draftIDs(t, list.Body)
			sizes = append(sizes, len(pageIDs))
			got = append(got, pageIDs...)
			if len(pageIDs) < 50 {
				break
			}
			args = map[string]any{"status": "decided", "before_id": pageIDs[len(pageIDs)-1]}
		}
		if !slices.Equal(sizes, []int{50, 50, 14}) {
			t.Fatalf("%s page sizes = %v", ch.Name, sizes)
		}
		if !slices.Equal(got, want) {
			t.Fatalf("%s paged drafts differ from newest-first visible drafts:\n got  %v\n want %v", ch.Name, got, want)
		}
		empty := ch.Call(t, s.MustCaller(token), "list_drafts", map[string]any{"status": "decided", "before_id": uuid.NewString()})
		if empty.Status != 200 || len(draftIDs(t, empty.Body)) != 0 {
			t.Fatalf("%s unknown before_id: %d %v", ch.Name, empty.Status, empty.Body)
		}
	}
}

// TestDraftCanConfirmDualConfirm 证明门店开了双人确认时，发起人自己的高风险草稿（单张和草稿组）can_confirm 为 false，
// 另一位有权限的人为 true；关闭时发起人为 true；非高风险草稿不受影响。get_draft 和 list_drafts 同口径。
func TestDraftCanConfirmDualConfirm(t *testing.T) {
	s, packet := riskShop(t)
	_, second := s.Hire("确认人", "005", "can-confirm-second", s.Role("老板"))
	single := revokeDraft(t, s, packet)
	group := s.draft(t, s.Owner, customerStep("甲"), map[string]any{"operation": "revoke_red_packet", "params": map[string]any{"red_packet_id": packet["id"], "reason": "发错了"}})
	plain := create(t, s.Shop, s.Owner)
	check := func(label string, token string, want map[string]bool) {
		t.Helper()
		for _, ch := range s.Channels() {
			list := map[any]any{}
			for _, raw := range ch.Call(t, s.MustCaller(token), "list_drafts", map[string]any{}).Body["drafts"].([]any) {
				item := raw.(map[string]any)
				list[item["id"]] = item["can_confirm"]
			}
			for name, d := range map[string]map[string]any{"single": single, "group": group, "plain": plain} {
				got := ch.Call(t, s.MustCaller(token), "get_draft", id(d)).Body["can_confirm"]
				if got != want[name] || list[d["id"]] != want[name] {
					t.Fatalf("%s %s %s can_confirm: get_draft %v, list_drafts %v, want %v", ch.Name, label, name, got, list[d["id"]], want[name])
				}
			}
		}
	}
	setDual := func(value string) {
		call(t, s.Shop, s.Owner, "change_setting", map[string]any{"key": "draft_dual_confirm", "value": value, "effective_from": settings.Date(s.Now()).Format(settings.DateLayout)})
	}
	check("dual off, initiator", s.Owner, map[string]bool{"single": true, "group": true, "plain": true})
	setDual("on")
	check("dual on, initiator", s.Owner, map[string]bool{"single": false, "group": false, "plain": true})
	check("dual on, other confirmer", second, map[string]bool{"single": true, "group": true, "plain": true})
	rejected(t, s.HTTPWithToken(t, s.Owner, "confirm_draft", confirmArgs(group)), 409, "高风险草稿必须由另一人确认")
	setDual("off")
	check("dual off again, initiator", s.Owner, map[string]bool{"single": true, "group": true, "plain": true})
}
