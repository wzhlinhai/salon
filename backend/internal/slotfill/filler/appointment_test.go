package filler_test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/settings"
)

// at 是今天起第 days 天门店时区的 hh:mm。
func (s *fillShop) at(days, hh, mm int) time.Time {
	day := settings.Date(s.Now()).AddDate(0, 0, days)
	return time.Date(day.Year(), day.Month(), day.Day(), hh, mm, 0, 0, settings.Location)
}

// book 以老板身份给顾客约一个员工，返回预约编号。
func (s *fillShop) book(customer, staff uuid.UUID, start time.Time) uuid.UUID {
	s.t.Helper()
	return s.id(s.Call(s.t, s.Owner, "create_appointment", map[string]any{"customer_id": customer, "staff_id": staff, "starts_at": start}, 200).Body)
}

// fillAppt 以 token 本人在 AI 通道调 fill_appointment。
func (s *fillShop) fillAppt(token string, slots map[string]any) map[string]any {
	s.t.Helper()
	r := s.AI(s.t, s.MustCaller(token), "fill_appointment", slots)
	if r.Status != http.StatusOK {
		s.t.Fatalf("fill_appointment = %d %v %v", r.Status, r.Body, r.Err)
	}
	return r.Body
}

func ref(text string) map[string]any { return map[string]any{"text": text} }

func drafted(t *testing.T, body map[string]any, operation string) map[string]any {
	t.Helper()
	if body["status"] != "drafted" {
		t.Fatalf("status = %v: %v", body["status"], body)
	}
	draft := body["draft"].(map[string]any)
	if draft["operation"] != operation || draft["status"] != "pending" {
		t.Fatal(draft)
	}
	return draft
}

func TestFillAppointmentDraftsInOneCall(t *testing.T) {
	s := newFillShop(t)
	start := s.at(1, 15, 0)
	// 顾客按别名、项目和员工按名字：一次起草，不先查。
	body := s.fillAppt(s.Owner, map[string]any{"customer": ref("大波浪"), "items": []any{ref("剪发")}, "staff": ref("阿峰"), "starts_at": start, "utterance": "明天三点给大波浪约阿峰剪发"})
	draft := drafted(t, body, "create_appointment")
	params := draft["params"].(map[string]any)
	if params["customer_id"] != s.zhang.String() || params["staff_id"] != s.feng.String() ||
		params["items"].([]any)[0].(map[string]any)["item_id"] != s.cut.String() || params["ends_at"] != nil {
		t.Fatal(params)
	}
	if got, _ := time.Parse(time.RFC3339, params["starts_at"].(string)); !got.Equal(start) {
		t.Fatal(params)
	}
	if want := "预约：张先生，" + start.Format("1月2日 15:04") + "，阿峰，剪发"; draft["summary"] != want {
		t.Fatalf("summary = %v, want %v", draft["summary"], want)
	}
	day := settings.Date(start).Format(settings.DateLayout)
	if got := s.Call(t, s.Owner, "list_appointments", map[string]any{"from": day, "to": day}, 200).Body["entries"].([]any); len(got) != 0 {
		t.Fatalf("fill_appointment booked directly: %v", got)
	}
	// 新客按姓名手机号起草，确认时由 create_appointment 建档；AI 看到的手机号打码。
	body = s.fillAppt(s.Owner, map[string]any{"new_customer": map[string]any{"name": "刘女士", "phone": "13600000004"}, "staff": ref("阿峰"), "starts_at": s.at(1, 17, 0)})
	params = drafted(t, body, "create_appointment")["params"].(map[string]any)
	if params["customer_name"] != "刘女士" || params["customer_phone"] != "136****0004" || params["customer_id"] != nil {
		t.Fatal(params)
	}
}

func TestFillAppointmentSameNameCustomerGivesCardAndSubmitDrafts(t *testing.T) {
	s := newFillShop(t)
	body := s.fillAppt(s.Owner, map[string]any{"customer": ref("王姐"), "staff": ref("阿峰"), "starts_at": s.at(1, 15, 0)})
	if body["status"] != "choose" || body["draft"] != nil {
		t.Fatal(body)
	}
	card := body["choices"].(map[string]any)
	if card["op"] != "fill_appointment" || len(card["fields"].([]any)) != 1 {
		t.Fatal(card)
	}
	booked := card["payload"].(map[string]any)
	if booked["staff"].(map[string]any)["id"] != s.feng.String() {
		t.Fatalf("resolved staff not written back: %v", booked)
	}
	done := s.Call(t, s.Owner, "submit_fill", s.pick(body, "customer", s.wangB.String()), 200).Body
	if params := drafted(t, done, "create_appointment")["params"].(map[string]any); params["customer_id"] != s.wangB.String() {
		t.Fatal(params)
	}
	// 旧式直接提交槽位一律拒绝。
	for _, bad := range []map[string]any{
		{"op": "fill_appointment", "slots": map[string]any{}},
		{"op": "fill_order", "booking": booked},
		{"op": "fill_appointment", "booking": booked, "slots": map[string]any{}},
	} {
		if r := s.HTTPWithToken(t, s.Owner, "submit_fill", bad); r.Status != http.StatusUnprocessableEntity || r.Detail() != "validation failed" {
			t.Fatalf("%v = %v", bad, r)
		}
	}
}

func TestFillAppointmentMissingAsksOnce(t *testing.T) {
	s := newFillShop(t)
	body := s.fillAppt(s.Owner, map[string]any{"items": []any{ref("烫染")}})
	if body["status"] != "missing" || body["draft"] != nil {
		t.Fatal(body)
	}
	ask := body["ask"].(string)
	for _, want := range []string{"给哪位顾客约", "「烫染」", "约哪位员工", "约几点"} {
		if !strings.Contains(ask, want) {
			t.Fatalf("ask %q lacks %q", ask, want)
		}
	}
	// 员工在卡片上点过（submit_fill），没说约哪位就在卡片上列出在职员工点选。
	next := s.Call(t, s.Owner, "submit_fill", s.chooseStaff(s.Owner, 15), 200).Body
	if next["status"] != "choose" {
		t.Fatal(next)
	}
	field := next["choices"].(map[string]any)["fields"].([]any)[0].(map[string]any)
	if field["path"] != "staff" || field["question"] != "约哪位员工？" || len(field["candidates"].([]any)) < 2 {
		t.Fatal(field)
	}
}

// 员工那段时间被占：返回 conflict 和一句话照问，不起草；相切的时段和改约时自己原来那条不算。
func TestFillAppointmentConflict(t *testing.T) {
	s := newFillShop(t)
	s.book(s.wangA, s.feng, s.at(1, 15, 0))
	body := s.fillAppt(s.Owner, map[string]any{"customer": ref("张先生"), "staff": ref("阿峰"), "starts_at": s.at(1, 15, 30)})
	want := "阿峰 " + s.at(1, 15, 0).Format("1月2日 15:04") + "–16:00 已有预约"
	if body["status"] != "conflict" || body["detail"] != want || body["ask"] != want+"，换个时间还是换人？" || body["draft"] != nil {
		t.Fatal(body)
	}
	pending := s.Call(t, s.Owner, "list_drafts", map[string]any{"status": "pending"}, 200).Body["drafts"].([]any)
	if len(pending) != 0 {
		t.Fatal(pending)
	}
	s.Call(t, s.Owner, "create_block", map[string]any{"staff_id": s.li, "starts_at": s.at(1, 15, 0), "ends_at": s.at(1, 17, 0)}, 200)
	body = s.fillAppt(s.Owner, map[string]any{"customer": ref("张先生"), "staff": ref("小李"), "starts_at": s.at(1, 16, 0)})
	if body["status"] != "conflict" || !strings.HasSuffix(body["detail"].(string), "已有私约占位") {
		t.Fatal(body)
	}
	// 相切可以约。
	drafted(t, s.fillAppt(s.Owner, map[string]any{"customer": ref("张先生"), "staff": ref("阿峰"), "starts_at": s.at(1, 16, 0)}), "create_appointment")
}

// 员工正在服务到店顾客：约到这段时间也是 conflict，说预计几点结束。
func TestFillAppointmentWalkinConflict(t *testing.T) {
	s := newFillShop(t)
	order := s.Call(t, s.Owner, "open_order", map[string]any{
		"customer_id": s.wangA, "gender": "female", "designated": true,
		"items": []any{map[string]any{"item_id": s.cut, "staff": []any{map[string]any{"slot": 1, "staff_id": s.feng}}}},
	}, 200).Body
	for _, q := range []string{"UPDATE orders SET opened_at=$1 WHERE id=$2", "UPDATE order_items SET added_at=$1 WHERE order_id=$2"} {
		if _, err := s.Pool.Exec(t.Context(), q, s.Now(), order["id"]); err != nil {
			t.Fatal(err)
		}
	}
	body := s.fillAppt(s.Owner, map[string]any{"customer": ref("张先生"), "staff": ref("阿峰"), "starts_at": s.Now().Add(10 * time.Minute)})
	if body["status"] != "conflict" || !strings.HasPrefix(body["detail"].(string), "阿峰那时在服务到店顾客，预计 ") || body["draft"] != nil {
		t.Fatal(body)
	}
	// 同一位顾客自己的挂单不算。
	drafted(t, s.fillAppt(s.Owner, map[string]any{"customer": map[string]any{"text": "王姐", "id": s.wangA}, "staff": ref("阿峰"), "starts_at": s.Now().Add(10 * time.Minute)}), "create_appointment")
}

func TestFillAppointmentReschedule(t *testing.T) {
	s := newFillShop(t)
	first := s.book(s.zhang, s.feng, s.at(1, 15, 0))
	// 取消了的不算能改的预约。
	cancelled := s.book(s.zhang, s.li, s.at(4, 10, 0))
	s.Call(t, s.Owner, "cancel_appointment", map[string]any{"id": cancelled, "reason": "顾客取消"}, 200)
	// 只有一个还没到的预约：直接起草改约；挪半小时和自己原来那条重叠不算冲突。
	body := s.fillAppt(s.Owner, map[string]any{"appointment": ref("张先生明天那个"), "customer": ref("张先生"), "starts_at": s.at(1, 15, 30)})
	draft := drafted(t, body, "reschedule_appointment")
	params := draft["params"].(map[string]any)
	if params["id"] != first.String() || params["staff_id"] != nil {
		t.Fatal(params)
	}
	if want := "改约：张先生 " + s.at(1, 15, 0).Format("1月2日 15:04") + " 改到 " + s.at(1, 15, 30).Format("1月2日 15:04") + "（阿峰）"; draft["summary"] != want {
		t.Fatalf("summary = %v, want %v", draft["summary"], want)
	}
	// 两个：出卡片选哪一个；说了原来那天就直接定。
	second := s.book(s.zhang, s.li, s.at(2, 10, 0))
	body = s.fillAppt(s.Owner, map[string]any{"appointment": ref("张先生的预约"), "customer": ref("张先生"), "staff": ref("小李"), "starts_at": s.at(2, 10, 30)})
	if body["status"] != "choose" {
		t.Fatal(body)
	}
	field := body["choices"].(map[string]any)["fields"].([]any)[0].(map[string]any)
	cands := field["candidates"].([]any)
	if field["path"] != "appointment" || len(cands) != 2 || cands[0].(map[string]any)["label"] != s.at(1, 15, 0).Format("1月2日 15:04")+" 阿峰" {
		t.Fatal(field)
	}
	done := s.Call(t, s.Owner, "submit_fill", s.pick(body, "appointment", second.String()), 200).Body
	if params := drafted(t, done, "reschedule_appointment")["params"].(map[string]any); params["id"] != second.String() || params["staff_id"] != s.li.String() {
		t.Fatal(params)
	}
	on := settings.Date(s.at(2, 0, 0)).Format(settings.DateLayout)
	body = s.fillAppt(s.Owner, map[string]any{"appointment": map[string]any{"text": "后天那个", "on": on}, "customer": ref("张先生"), "starts_at": s.at(2, 11, 0)})
	if params := drafted(t, body, "reschedule_appointment")["params"].(map[string]any); params["id"] != second.String() {
		t.Fatal(params)
	}
	// 改到被占的时段：conflict。
	s.book(s.wangA, s.feng, s.at(3, 15, 0))
	body = s.fillAppt(s.Owner, map[string]any{"appointment": map[string]any{"text": "明天那个", "id": first}, "starts_at": s.at(3, 15, 0)})
	if body["status"] != "conflict" || !strings.HasPrefix(body["detail"].(string), "阿峰 ") {
		t.Fatal(body)
	}
	// 什么都没说改成什么：问一句。
	body = s.fillAppt(s.Owner, map[string]any{"appointment": map[string]any{"text": "明天那个", "id": first}})
	if body["status"] != "missing" || body["ask"] != "改到什么时候？" {
		t.Fatal(body)
	}
	// 改约不能带项目、备注、新客。
	if r := s.AI(t, s.MustCaller(s.Owner), "fill_appointment", map[string]any{"appointment": ref("明天那个"), "customer": ref("张先生"), "items": []any{ref("剪发")}, "starts_at": s.at(1, 16, 0)}); r.Status != http.StatusUnprocessableEntity || !strings.Contains(r.Detail(), "改约只能改时间和员工") {
		t.Fatal(r)
	}
}

// 填了时间或员工、但和原预约逐项相同：不起草没变化的改约，问改到什么时候；有一项真的变了就照常起草。
func TestFillAppointmentRescheduleWithoutChangeAsks(t *testing.T) {
	s := newFillShop(t)
	start := s.at(1, 15, 0)
	first := s.book(s.zhang, s.feng, start)
	row := s.Call(t, s.Owner, "get_appointment", map[string]any{"id": first}, 200).Body
	end, err := time.Parse(time.RFC3339, row["ends_at"].(string))
	if err != nil {
		t.Fatal(err)
	}
	with := func(slots map[string]any) map[string]any {
		slots["appointment"], slots["customer"] = ref("张先生明天那个"), ref("张先生")
		return s.fillAppt(s.Owner, slots)
	}
	asks := func(name string, body map[string]any) {
		t.Helper()
		if body["status"] != "missing" || body["ask"] != "改到什么时候？" || body["draft"] != nil {
			t.Fatalf("%s: %v", name, body)
		}
	}
	asks("同一员工", with(map[string]any{"staff": ref("阿峰")}))
	asks("同一开始时刻", with(map[string]any{"starts_at": start}))
	asks("同一结束时刻", with(map[string]any{"ends_at": end}))
	asks("三项都照抄", with(map[string]any{"staff": ref("阿峰"), "starts_at": start, "ends_at": end}))
	for name, slots := range map[string]map[string]any{
		"只换员工":        {"staff": ref("小李")},
		"换员工、照抄时间":    {"staff": ref("小李"), "starts_at": start, "ends_at": end},
		"只换时间":        {"starts_at": start.Add(time.Hour)},
		"同一员工加新时间":    {"staff": ref("阿峰"), "starts_at": start.Add(time.Hour)},
		"只延长时长":       {"ends_at": end.Add(30 * time.Minute)},
		"照抄开始时刻、延长时长": {"starts_at": start, "ends_at": end.Add(30 * time.Minute)},
	} {
		t.Run(name, func(t *testing.T) { drafted(t, with(slots), "reschedule_appointment") })
	}
	// 卡片上选定预约之后才知道有没有变化：选到本来就是小李的那个，同样问时间。
	second := s.book(s.zhang, s.li, s.at(2, 10, 0))
	card := with(map[string]any{"staff": ref("小李")})
	if card["status"] != "choose" {
		t.Fatal(card)
	}
	asks("卡片点选后", s.Call(t, s.Owner, "submit_fill", s.pick(card, "appointment", second.String()), 200).Body)
}

// 发型师只看得到、只能改自己的预约：别人的预约不出现在候选里，按编号也不认。
func TestFillAppointmentRescheduleOnlyOwnForStylist(t *testing.T) {
	s := newFillShop(t)
	stylist, token := s.Hire("阿美", "008", "amei", s.Role("发型师"))
	other := s.book(s.zhang, s.feng, s.at(1, 15, 0))
	body := s.fillAppt(token, map[string]any{"appointment": ref("张先生明天那个"), "customer": ref("张先生"), "starts_at": s.at(1, 16, 0)})
	if body["status"] != "missing" || !strings.Contains(body["ask"].(string), "没找到张先生还没到的预约") {
		t.Fatal(body)
	}
	if r := s.AI(t, s.MustCaller(token), "fill_appointment", map[string]any{"appointment": map[string]any{"text": "那个", "id": other}, "starts_at": s.at(1, 16, 0)}); r.Status != http.StatusUnprocessableEntity || !strings.Contains(r.Detail(), "appointment.id 不是本店能改约的预约") {
		t.Fatal(r)
	}
	// 卡片上补选约哪位时，发型师只能约自己。
	next := s.Call(t, token, "submit_fill", s.chooseStaff(token, 17), 200).Body
	cands := next["choices"].(map[string]any)["fields"].([]any)[0].(map[string]any)["candidates"].([]any)
	if len(cands) != 1 || cands[0].(map[string]any)["id"] != stylist.String() {
		t.Fatal(cands)
	}
	own := s.book(s.zhang, stylist, s.at(2, 15, 0))
	body = s.fillAppt(token, map[string]any{"appointment": ref("张先生那个"), "customer": ref("张先生"), "starts_at": s.at(2, 16, 0)})
	if params := drafted(t, body, "reschedule_appointment")["params"].(map[string]any); params["id"] != own.String() {
		t.Fatal(params)
	}
}

// 员工对话里 create_appointment、reschedule_appointment 被 fill_appointment 代替；人工页面照常可以约。
func TestAppointmentDraftsReplacedInChatOnly(t *testing.T) {
	s := newFillShop(t)
	caller := s.MustCaller(s.Owner)
	for _, name := range []string{"create_appointment", "reschedule_appointment"} {
		if _, err := s.Registry.CallChatTool(t.Context(), caller, name, []byte(`{}`)); err == nil || !strings.Contains(err.Error(), "改用 fill_appointment") {
			t.Fatalf("%s err = %v", name, err)
		}
	}
	for _, tool := range s.Registry.ChatTools(caller) {
		if tool.Name == "create_appointment" || tool.Name == "reschedule_appointment" {
			t.Fatalf("chat tools carry %s", tool.Name)
		}
	}
	s.book(s.zhang, s.feng, s.at(1, 15, 0))
}

// on 是营业日：营业日到凌晨 2 点结束的店，后天凌晨 0:30 的预约算明天。
func TestFillAppointmentOnIsBusinessDay(t *testing.T) {
	s := newFillShop(t)
	tomorrow := settings.Date(s.at(1, 12, 0)).Format(settings.DateLayout)
	s.Call(t, s.Owner, "change_setting", map[string]any{"key": "business_day_end", "value": "02:00", "effective_from": tomorrow}, 200)
	late := s.book(s.zhang, s.feng, s.at(1, 10, 0))
	if _, err := s.Pool.Exec(t.Context(), "UPDATE appointments SET starts_at=$1, ends_at=$2 WHERE id=$3", s.at(2, 0, 30), s.at(2, 1, 0), late); err != nil {
		t.Fatal(err)
	}
	s.book(s.zhang, s.li, s.at(2, 15, 0))
	body := s.fillAppt(s.Owner, map[string]any{"appointment": map[string]any{"text": "明天夜里那个", "on": tomorrow}, "customer": ref("张先生"), "starts_at": s.at(1, 20, 0)})
	if params := drafted(t, body, "reschedule_appointment")["params"].(map[string]any); params["id"] != late.String() {
		t.Fatal(params)
	}
}

// 晚过关门的预约带上加班标记，摘要写明；没过关门的不带。
func TestFillAppointmentMarksOvertime(t *testing.T) {
	s := newFillShop(t)
	late := s.at(1, 21, 30)
	draft := drafted(t, s.fillAppt(s.Owner, map[string]any{"customer": ref("张先生"), "staff": ref("阿峰"), "starts_at": late, "ends_at": s.at(1, 23, 0)}), "create_appointment")
	if draft["params"].(map[string]any)["overtime"] != true || !strings.HasSuffix(draft["summary"].(string), "，加班") {
		t.Fatal(draft)
	}
	booked := s.book(s.zhang, s.feng, s.at(1, 15, 0))
	move := func(start time.Time) map[string]any {
		return drafted(t, s.fillAppt(s.Owner, map[string]any{"appointment": map[string]any{"text": "那个", "id": booked}, "starts_at": start}), "reschedule_appointment")
	}
	if draft := move(s.at(1, 22, 0)); draft["params"].(map[string]any)["overtime"] != true || !strings.HasSuffix(draft["summary"].(string), "，加班") {
		t.Fatal(draft)
	}
	if draft := move(s.at(1, 16, 0)); draft["params"].(map[string]any)["overtime"] != nil || strings.Contains(draft["summary"].(string), "加班") {
		t.Fatal(draft)
	}
}

// 按编号改约只认本店顾客待确认、已确认的预约：取消了的、私约占位都是工具错误。
func TestFillAppointmentRescheduleByIDOnlyChangeable(t *testing.T) {
	s := newFillShop(t)
	cancelled := s.book(s.zhang, s.feng, s.at(1, 10, 0))
	s.Call(t, s.Owner, "cancel_appointment", map[string]any{"id": cancelled, "reason": "顾客取消"}, 200)
	block := s.id(s.Call(t, s.Owner, "create_block", map[string]any{"staff_id": s.li, "starts_at": s.at(1, 15, 0), "ends_at": s.at(1, 16, 0)}, 200).Body)
	for _, id := range []uuid.UUID{cancelled, block, uuid.New()} {
		r := s.AI(t, s.MustCaller(s.Owner), "fill_appointment", map[string]any{"appointment": map[string]any{"text": "那个", "id": id}, "starts_at": s.at(1, 17, 0)})
		if r.Status != http.StatusUnprocessableEntity || !strings.Contains(r.Err.Error(), "不是本店能改约的预约") {
			t.Fatalf("%s: %v %v", id, r.Status, r.Err)
		}
	}
}

// 改约到顾客自己正在做的挂单时段不算冲突。
func TestFillAppointmentRescheduleIgnoresOwnWalkin(t *testing.T) {
	s := newFillShop(t)
	appt := s.book(s.wangA, s.feng, s.Now().Add(time.Hour))
	order := s.Call(t, s.Owner, "open_order", map[string]any{
		"customer_id": s.wangA, "gender": "female", "designated": true,
		"items": []any{map[string]any{"item_id": s.cut, "staff": []any{map[string]any{"slot": 1, "staff_id": s.feng}}}},
	}, 200).Body
	for _, q := range []string{"UPDATE orders SET opened_at=$1 WHERE id=$2", "UPDATE order_items SET added_at=$1 WHERE order_id=$2"} {
		if _, err := s.Pool.Exec(t.Context(), q, s.Now(), order["id"]); err != nil {
			t.Fatal(err)
		}
	}
	body := s.fillAppt(s.Owner, map[string]any{"appointment": map[string]any{"text": "王姐今天那个", "id": appt}, "starts_at": s.Now().Add(10 * time.Minute)})
	if params := drafted(t, body, "reschedule_appointment")["params"].(map[string]any); params["id"] != appt.String() {
		t.Fatal(params)
	}
}

// 发型师替别人约：不预查别人的日程，回给模型的话里不带别人哪段被占。
func TestFillAppointmentStylistNotToldOthersSchedule(t *testing.T) {
	s := newFillShop(t)
	_, token := s.Hire("阿美", "008", "amei", s.Role("发型师"))
	s.book(s.wangA, s.feng, s.at(1, 15, 0))
	r := s.AI(t, s.MustCaller(token), "fill_appointment", map[string]any{"customer": ref("张先生"), "staff": ref("阿峰"), "starts_at": s.at(1, 15, 0)})
	text := fmt.Sprint(r.Status, r.Body, r.Err)
	if r.Body["status"] == "conflict" || strings.Contains(text, "15:00–16:00") || strings.Contains(text, "已有预约") {
		t.Fatal(text)
	}
}

// 新建预约时 customer 和 new_customer 指同一个人按新客办；改约、取消照旧拒绝。
func TestFillAppointmentCustomerRepeatingNewCustomer(t *testing.T) {
	s := newFillShop(t)
	slots := map[string]any{"customer": ref("刘女士"), "new_customer": map[string]any{"name": "刘女士"}, "staff": ref("阿峰"), "starts_at": s.at(1, 17, 0)}
	params := drafted(t, s.fillAppt(s.Owner, slots), "create_appointment")["params"].(map[string]any)
	if params["customer_name"] != "刘女士" || params["customer_id"] != nil {
		t.Fatal(params)
	}
	for _, action := range []string{"reschedule", "cancel"} {
		slots["action"] = action
		r := s.AI(t, s.MustCaller(s.Owner), "fill_appointment", slots)
		if r.Status != http.StatusUnprocessableEntity || !strings.Contains(r.Err.Error(), "只填一个") {
			t.Fatalf("%s: %v", action, r)
		}
	}
	delete(slots, "action")
	slots["customer"] = ref("张先生")
	r := s.AI(t, s.MustCaller(s.Owner), "fill_appointment", slots)
	if r.Status != http.StatusUnprocessableEntity || !strings.Contains(r.Err.Error(), "只填一个") {
		t.Fatal(r)
	}
}
