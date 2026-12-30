package customers

import (
	"context"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/alias"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/perm"
)

// MergeCustomersInput 是保留及并入的两位顾客。
type MergeCustomersInput struct {
	KeepID   uuid.UUID `json:"keep_id"`
	MergedID uuid.UUID `json:"merged_id"`
}

// MergeCustomersResult 是合并后的两份档案。
type MergeCustomersResult struct {
	Keep   Customer `json:"keep"`
	Merged Customer `json:"merged"`
}

type customerReference struct {
	table, column string
	move          func(context.Context, *dbgen.Queries, uuid.UUID, uuid.UUID) error
}

// customerReferences 是合并时必须改挂的外键清单；新增单、卡等外键时在这里追加。
var customerReferences = []customerReference{
	{"orders", "customer_id", func(ctx context.Context, q *dbgen.Queries, from, to uuid.UUID) error {
		return q.MergeCustomerOrders(ctx, dbgen.MergeCustomerOrdersParams{MergedID: from, KeepID: to})
	}},
	{"debts", "customer_id", func(ctx context.Context, q *dbgen.Queries, from, to uuid.UUID) error {
		return q.MergeCustomerDebts(ctx, dbgen.MergeCustomerDebtsParams{MergedID: from, KeepID: to})
	}},
	{"cards", "customer_id", func(ctx context.Context, q *dbgen.Queries, from, to uuid.UUID) error {
		// 与 transfer_card_balance 一样按卡 ID 加锁，避免合并与转余额交错死锁。
		if _, err := q.LockMergedCustomerCards(ctx, from); err != nil {
			return err
		}
		return q.MergeCustomerCards(ctx, dbgen.MergeCustomerCardsParams{MergedID: from, KeepID: to})
	}},
	{"red_packets", "customer_id", func(ctx context.Context, q *dbgen.Queries, from, to uuid.UUID) error {
		// 合并按顾客→单→欠款→卡→红包加锁，与结账的卡→红包一致；不回锁顾客。
		if _, err := q.LockMergedCustomerRedPackets(ctx, from); err != nil {
			return err
		}
		return q.MergeCustomerRedPackets(ctx, dbgen.MergeCustomerRedPacketsParams{MergedID: from, KeepID: to})
	}},
	{"customer_safety_labels", "customer_id", func(ctx context.Context, q *dbgen.Queries, from, to uuid.UUID) error {
		return q.MergeCustomerSafetyLabels(ctx, dbgen.MergeCustomerSafetyLabelsParams{MergedID: from, KeepID: to})
	}},
	{"appointments", "customer_id", func(ctx context.Context, q *dbgen.Queries, from, to uuid.UUID) error {
		return q.MergeCustomerAppointments(ctx, dbgen.MergeCustomerAppointmentsParams{MergedID: from, KeepID: to})
	}},
	{"aliases", "customer_id", func(ctx context.Context, q *dbgen.Queries, from, to uuid.UUID) error {
		return q.MergeCustomerAliases(ctx, dbgen.MergeCustomerAliasesParams{MergedID: &from, KeepID: &to})
	}},
	{"customer_logins", "customer_id", func(ctx context.Context, q *dbgen.Queries, from, to uuid.UUID) error {
		return q.MergeCustomerLogins(ctx, dbgen.MergeCustomerLoginsParams{MergedID: from, KeepID: to})
	}},
}

// checkMergeIDs 拒绝把一位顾客合并到他自己。
func checkMergeIDs(in *MergeCustomersInput) error {
	if in.KeepID == in.MergedID {
		return ops.Rule("不能合并同一位顾客")
	}
	return nil
}

// checkMergeAliases 预览与执行共用；执行时两位顾客都已锁住，改别名也先锁对应顾客。
func checkMergeAliases(ctx context.Context, env ops.Env, in *MergeCustomersInput) error {
	over, err := env.Q.MergedCustomerAliasesExceedLimit(ctx, dbgen.MergedCustomerAliasesExceedLimitParams{
		CustomerIds: []uuid.UUID{in.KeepID, in.MergedID}, MaxAliases: alias.MaxPerEntity,
	})
	if err != nil {
		return err
	}
	if over {
		return ops.Rule("合并后别名超过 10 个，请先整理别名")
	}
	return nil
}

// absorb 把并入方的资料空缺补给保留方，并改挂它名下的全部记录；两位顾客都已由调用方锁住。
func absorb(ctx context.Context, env ops.Env, merged, keep *dbgen.Customer) error {
	if keep.Name == nil || *keep.Name == "" {
		keep.Name = merged.Name
	}
	// 按手机号预约会持有号码锁直到写完预约。即使保留方已有号码，
	// 也等并入方号码上的写入先完成，再统一改挂，不能反过来在号码锁内等顾客行锁。
	if merged.Phone != nil {
		if err := env.Q.LockCustomerPhone(ctx, *merged.Phone); err != nil {
			return err
		}
		if keep.Phone == nil {
			keep.Phone = merged.Phone
			merged.Phone = nil
		}
	}
	if keep.Gender == nil {
		keep.Gender = merged.Gender
	}
	if keep.SourceID == nil {
		keep.SourceID = merged.SourceID
	}
	if keep.ResponsibleStaffID == nil {
		keep.ResponsibleStaffID = merged.ResponsibleStaffID
	}
	if keep.Note == nil || *keep.Note == "" {
		keep.Note = merged.Note
	}
	if keep.HairTexture == nil || *keep.HairTexture == "" {
		keep.HairTexture = merged.HairTexture
	}
	if keep.Preferences == nil || *keep.Preferences == "" {
		keep.Preferences = merged.Preferences
	}
	if keep.Dislikes == nil || *keep.Dislikes == "" {
		keep.Dislikes = merged.Dislikes
	}
	merged.MergedInto = &keep.ID
	for _, ref := range customerReferences {
		if err := ref.move(ctx, env.Q, merged.ID, keep.ID); err != nil {
			return err
		}
	}
	return nil
}

func registerMerge(r *ops.Registry) {
	ops.Register(r, ops.Operation[MergeCustomersInput, MergeCustomersResult]{
		Name: "merge_customers", Summary: "不可撤销地合并重复顾客及其关联记录", Kind: ops.Write,
		Permission: perm.CustomerMerge, AI: ops.AIDraft, HighRisk: true, Preview: previewMerge,
		Compaction: ops.CompactionMeta{Entity: "customer", MergeDropKeys: []string{"merged_id", "source_customer_id", "merge_customer_id"}},
		Handle: func(ctx context.Context, env ops.Env, in *MergeCustomersInput) (*MergeCustomersResult, error) {
			if err := checkMergeIDs(in); err != nil {
				return nil, err
			}
			items, err := change(ctx, env, "merge_customers", byIDs(in.MergedID, in.KeepID), func(rows []dbgen.Customer) error {
				if err := checkMergeAliases(ctx, env, in); err != nil {
					return err
				}
				merged, keep := &rows[0], &rows[1]
				return absorb(ctx, env, merged, keep)
			})
			if err != nil {
				return nil, err
			}
			return &MergeCustomersResult{Keep: *items[1], Merged: *items[0]}, nil
		},
	})
}
