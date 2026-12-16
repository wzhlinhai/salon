package customers

import (
	"context"

	"github.com/wzhlinhai/salon/backend/internal/ops"
)

func displayName(name *string) string {
	if name == nil || *name == "" {
		return "未识别顾客"
	}
	return *name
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
	countRow := func(label string, k, m int32) ops.PreviewRow {
		return ops.Row(label, ops.CountMove(int(k), int(k+m), "条"))
	}
	return ops.NewPreview("把顾客 "+mergedName+" 合并进 "+keepName+"，合并后不能撤销",
		ops.Row("并入方", mergedName+"：正常 → 已合并"),
		ops.Row("保留方", keepName),
		countRow("订单", fromKeep.Orders, fromMerged.Orders),
		countRow("卡", fromKeep.Cards, fromMerged.Cards),
		countRow("欠款", fromKeep.Debts, fromMerged.Debts),
		countRow("红包", fromKeep.RedPackets, fromMerged.RedPackets),
		countRow("预约", fromKeep.Appointments, fromMerged.Appointments),
		countRow("安全标签", fromKeep.SafetyLabels, fromMerged.SafetyLabels),
		countRow("小程序登录", fromKeep.Logins, fromMerged.Logins)), nil
}
