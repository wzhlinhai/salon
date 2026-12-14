package customers

import (
	"context"
	"strconv"

	"github.com/wzhlinhai/salon/backend/internal/ops"
)

func displayName(name *string) string {
	if name == nil || *name == "" {
		return "未识别顾客"
	}
	return *name
}

func countsText(keep, moved int32) string {
	return ops.Move(strconv.Itoa(int(keep))+" 条", strconv.Itoa(int(keep+moved))+" 条")
}

// previewMerge 复用合并的同一人检查和 byIDs 的范围检查（只读不锁），列出两位顾客和各类记录并入后的条数。
func previewMerge(ctx context.Context, env ops.Env, in *MergeCustomersInput) (any, error) {
	if err := checkMergeIDs(in); err != nil {
		return nil, err
	}
	rows, err := peekByIDs(ctx, env, in.MergedID, in.KeepID)
	if err != nil {
		return nil, err
	}
	if err := checkMergeAliases(ctx, env, in); err != nil {
		return nil, err
	}
	merged, keep := rows[0], rows[1]
	fromKeep, err := env.Q.CustomerMergeFootprint(ctx, keep.ID)
	if err != nil {
		return nil, err
	}
	fromMerged, err := env.Q.CustomerMergeFootprint(ctx, merged.ID)
	if err != nil {
		return nil, err
	}
	keepName, mergedName := displayName(keep.Name), displayName(merged.Name)
	return ops.NewPreview("把顾客 "+mergedName+" 合并进 "+keepName+"，合并后不能撤销",
		ops.Row("并入方", mergedName+"：正常 → 已合并"),
		ops.Row("保留方", keepName),
		ops.Row("订单", countsText(fromKeep.Orders, fromMerged.Orders)),
		ops.Row("卡", countsText(fromKeep.Cards, fromMerged.Cards)),
		ops.Row("欠款", countsText(fromKeep.Debts, fromMerged.Debts)),
		ops.Row("红包", countsText(fromKeep.RedPackets, fromMerged.RedPackets)),
		ops.Row("预约", countsText(fromKeep.Appointments, fromMerged.Appointments)),
		ops.Row("安全标签", countsText(fromKeep.SafetyLabels, fromMerged.SafetyLabels)),
		ops.Row("小程序登录", countsText(fromKeep.Logins, fromMerged.Logins))), nil
}
