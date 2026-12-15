package redpackets

import (
	"context"

	"github.com/wzhlinhai/salon/backend/internal/customers"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/staff"
)

func previewIssueRedPacket(ctx context.Context, env ops.Env, in *IssueRedPacketInput) (any, error) {
	_, expires, err := checkIssue(ctx, env, in)
	if err != nil {
		return nil, err
	}
	name, err := customers.PreviewName(ctx, env, in.CustomerID)
	if err != nil {
		return nil, err
	}
	face := ops.Yuan(in.FaceValue.Format())
	if in.Kind == "gift" {
		return ops.NewPreview("送给"+name+"一个面额 "+face+" 的红包",
			ops.Row("红包面额", face),
			ops.Row("收款", "不收款（赠送）"),
			ops.Row("有效期至", expires.Format("2006-01-02")),
		), nil
	}
	price := ops.Yuan(in.Price.Format())
	names, err := staff.PeekSalesStaff(ctx, env, in.SalesStaffIDs)
	if err != nil {
		return nil, err
	}
	rows := []ops.PreviewRow{
		ops.Row("红包面额", face),
		ops.Row("售价（实收）", price),
		ops.Row("有效期至", expires.Format("2006-01-02")),
	}
	if len(names) > 0 {
		rows = append(rows, ops.Row("业绩归属", joinNames(names)))
	}
	return ops.NewPreview("卖给"+name+"一个面额 "+face+" 的红包，售价 "+price, rows...), nil
}

func joinNames(names []string) string {
	out := ""
	for i, n := range names {
		if i > 0 {
			out += "、"
		}
		out += n
	}
	return out
}

func previewRevokeRedPacket(ctx context.Context, env ops.Env, in *RevokeRedPacketInput) (any, error) {
	reason, err := checkRevokeReason(in.Reason)
	if err != nil {
		return nil, err
	}
	row, err := env.Q.GetRedPacket(ctx, dbgen.GetRedPacketParams{StoreID: env.Caller.StoreID, ID: in.RedPacketID})
	if err != nil {
		return nil, ops.RowError(err)
	}
	if err := checkRevocable(ctx, env, row); err != nil {
		return nil, err
	}
	name, err := customers.PreviewName(ctx, env, row.CustomerID)
	if err != nil {
		return nil, err
	}
	face := ops.Yuan(row.FaceValue.Format())
	return ops.NewPreview("撤回"+name+"的一个面额 "+face+" 的未用红包",
		ops.Row("红包状态", ops.Move("未用", "已撤回")),
		ops.Row("红包面额", face),
		ops.Row("原因", reason),
	), nil
}
