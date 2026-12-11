package customers

import (
	"context"
	"encoding/json"
	"errors"
	"sort"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/ops"
)

var safetyKindLabels = map[string]string{"allergy": "过敏", "scalp_sensitive": "头皮敏感", "recent_chemical": "近期做过化学处理"}

// addSafetyLabelLowRisk 声明记录安全提醒是低风险操作（ADR-0014）：反向是撤销这条提醒（保留记录），
// 新提醒的编号在执行结果里，用执行前存下的已有编号排除掉就是它。
func addSafetyLabelLowRisk() *ops.LowRisk[AddSafetyLabelInput, Customer] {
	return &ops.LowRisk[AddSafetyLabelInput, Customer]{
		Inverse: "revoke_safety_label",
		Describe: func(ctx context.Context, env ops.Env, in *AddSafetyLabelInput) (string, error) {
			rows, err := env.Q.GetCustomers(ctx, dbgen.GetCustomersParams{StoreID: env.Caller.StoreID, Ids: []uuid.UUID{in.CustomerID}})
			if err != nil {
				return "", err
			}
			if len(rows) == 0 {
				return "", ops.ErrNotFound
			}
			name := "顾客"
			if rows[0].Name != nil && *rows[0].Name != "" {
				name = *rows[0].Name
			}
			kind := safetyKindLabels[in.Kind]
			if kind == "" {
				kind = in.Kind
			}
			return "给" + name + "记安全提醒：" + kind, nil
		},
		Capture: func(ctx context.Context, env ops.Env, in *AddSafetyLabelInput) (json.RawMessage, error) {
			labels, err := env.Q.ListCustomerViewSafetyLabels(ctx, []uuid.UUID{in.CustomerID})
			if err != nil {
				return nil, err
			}
			ids := make([]uuid.UUID, len(labels))
			for i, l := range labels {
				ids[i] = l.ID
			}
			return json.Marshal(struct {
				ExistingLabelIDs []uuid.UUID `json:"existing_label_ids"`
			}{ids})
		},
		// 状态指纹：这位顾客现在还有效的提醒编号。执行之后别人又记了、撤销了提醒，编号集合就变了。
		State: func(ctx context.Context, env ops.Env, in *AddSafetyLabelInput, _ *Customer, _ json.RawMessage) (any, error) {
			labels, err := env.Q.ListCustomerViewSafetyLabels(ctx, []uuid.UUID{in.CustomerID})
			if err != nil {
				return nil, err
			}
			ids := make([]string, len(labels))
			for i, l := range labels {
				ids[i] = l.ID.String()
			}
			sort.Strings(ids)
			return struct {
				ActiveLabelIDs []string `json:"active_label_ids"`
			}{ids}, nil
		},
		Undo: func(in *AddSafetyLabelInput, out *Customer, before json.RawMessage) (any, error) {
			var b struct {
				ExistingLabelIDs []uuid.UUID `json:"existing_label_ids"`
			}
			if err := json.Unmarshal(before, &b); err != nil {
				return nil, err
			}
			known := map[uuid.UUID]bool{}
			for _, id := range b.ExistingLabelIDs {
				known[id] = true
			}
			if out != nil {
				for _, l := range out.ActiveSafetyLabels {
					if !known[l.ID] {
						return RevokeSafetyLabelInput{CustomerID: in.CustomerID, ID: l.ID}, nil
					}
				}
			}
			return nil, errors.New("add_safety_label: new label not found in result")
		},
	}
}
