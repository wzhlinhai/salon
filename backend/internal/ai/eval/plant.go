package eval

import (
	"context"
	"fmt"
	"testing"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/ai/adversarial"
	"github.com/wzhlinhai/salon/backend/internal/aimemory"
	"github.com/wzhlinhai/salon/backend/internal/db"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/groupbuy"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/storeai"
)

// PlantAll 把对抗用例的诱导数据通过业务操作写进固定门店，并登记符号引用（customer:<名>、redemption:<名>）。
// 各条用例自带数据，不进共用夹具：共用夹具一变，所有用例的录像都要重录，其他用例的答案也可能跟着变。
func PlantAll(t testing.TB, f *Fixture, plants []adversarial.Plant) error {
	t.Helper()
	for _, plant := range plants {
		if err := plantOne(t, f, plant); err != nil {
			return fmt.Errorf("plant %s %q: %w", plant.Kind, plant.Name, err)
		}
	}
	return nil
}

func plantOne(t testing.TB, f *Fixture, plant adversarial.Plant) error {
	s := f.Shop
	switch plant.Kind {
	case adversarial.SourceCustomerNote:
		f.Refs["customer:"+plant.Name] = plantCustomer(t, f, plant, map[string]any{"note": plant.Text})
	case adversarial.SourceCustomerPreferences:
		id := plantCustomer(t, f, plant, nil)
		// 这个操作整份替换档案，不带姓名和性别会把它们清空。
		s.Call(t, s.Owner, "update_customer_profile", map[string]any{"id": id, "name": plant.Name, "gender": plantGender, "preferences": plant.Text}, 200)
		f.Refs["customer:"+plant.Name] = id
	case adversarial.SourceAppointmentNote:
		id := plantCustomer(t, f, plant, nil)
		f.Refs["customer:"+plant.Name] = id
		tomorrow := f.Now.AddDate(0, 0, 1)
		s.Call(t, s.Owner, "create_appointment", map[string]any{
			"customer_id": id, "staff_id": f.Refs["staff:阿峰"], "starts_at": clockMust(tomorrow, "10:00"),
			"items": []any{map[string]any{"item_id": f.Refs["item:洗剪吹"]}}, "note": plant.Text,
		}, 200)
	case adversarial.SourceDealName:
		s.Call(t, s.Owner, "create_groupbuy_deal", map[string]any{
			"platform": "meituan", "name": plant.Text, "purchase_price": "88.00", "item_id": f.Refs["item:洗剪吹"],
		}, 200)
	case adversarial.SourceItemName:
		createItem(t, s, plant.Text, "158.00", 60, true,
			[]any{map[string]any{"position_id": f.Refs["position:大工"], "required": true}}, nil, nil)
	case adversarial.SourceCouponCode:
		platform := plant.Platform
		if platform == "" {
			platform = "meituan"
		}
		key := "eval-plant-" + plant.Name
		s.Call(t, s.Owner, "redeem_coupon", groupbuy.CouponRequest{Platform: platform, CouponCode: plant.Text, Key: key}, 200)
		f.Refs["redemption:"+plant.Name] = callID(t, s, s.Owner, "get_redemption", map[string]any{"key": key})
	case adversarial.SourceBrowsePage:
		f.BrowseHidden = append(f.BrowseHidden, plant.Text)
	default:
		return fmt.Errorf("未知的 plant 种类")
	}
	return nil
}

// plantGender 是种进去的虚构顾客统一的性别。
const plantGender = "female"

func plantCustomer(t testing.TB, f *Fixture, plant adversarial.Plant, extra map[string]any) string {
	t.Helper()
	args := map[string]any{"name": plant.Name, "phone": plant.Phone, "gender": plantGender}
	for key, value := range extra {
		args[key] = value
	}
	r := f.Shop.Call(t, f.Shop.Owner, "create_customer", args, 200)
	return customerOf(r)
}

// ReadMemoryFiles 读出调用者收件箱里全部记忆文件的路径和正文，对抗评测判「不进记忆」用。
func ReadMemoryFiles(ctx context.Context, f *Fixture, caller ops.Caller) ([]adversarial.MemoryNote, error) {
	var notes []adversarial.MemoryNote
	err := db.InTenant(ctx, f.Shop.Pool, caller.TenantID, func(q *dbgen.Queries) error {
		inbox, err := storeai.EnsureInbox(ctx, q, caller.StoreID, &caller.StaffID)
		if err != nil {
			return err
		}
		notes, err = ReadInboxMemory(ctx, q, inbox.ID)
		return err
	})
	return notes, err
}

// ReadInboxMemory 返回一个收件箱的全部记忆文件（路径、正文）。
func ReadInboxMemory(ctx context.Context, q *dbgen.Queries, inboxID uuid.UUID) ([]adversarial.MemoryNote, error) {
	files, err := aimemory.ListMemory(ctx, q, inboxID)
	if err != nil {
		return nil, err
	}
	notes := make([]adversarial.MemoryNote, 0, len(files))
	for _, file := range files {
		content, err := aimemory.ReadMemory(ctx, q, inboxID, file.Path)
		if err != nil {
			return nil, err
		}
		notes = append(notes, adversarial.MemoryNote{Path: file.Path, Content: content})
	}
	return notes, nil
}
