package storeai

import (
	"context"
	"maps"
	"slices"

	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
)

// recordSkillLoads 记下一条员工对话回答里成功加载过的技能，和回答在同一个事务里写（#716：技能统计查询搬到 storeobs，写入仍在回答提交的事务里）。
func recordSkillLoads(ctx context.Context, q *dbgen.Queries, message dbgen.AiConversationMessage, skills map[string]int) error {
	for _, name := range slices.Sorted(maps.Keys(skills)) {
		err := q.InsertAISkillLoad(ctx, dbgen.InsertAISkillLoadParams{
			TenantID: message.TenantID, StoreID: message.StoreID, MessageID: message.ID, Skill: name, Loads: int32(skills[name]),
		})
		if err != nil {
			return err
		}
	}
	return nil
}
