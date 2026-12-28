package storeai

import (
	"context"
	"encoding/json"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/storeskills"
)

// ProposeStoreSkillToolName 是员工对话里供 AI 沉淀门店 SOP 建议卡的工具名；
// 它只把建议卡写入 pending 待审批队列，绝不直接生效，必须由老板显式批准。
const ProposeStoreSkillToolName = "propose_store_skill"

var proposeStoreSkillTool = ops.Tool{
	Name: ProposeStoreSkillToolName,
	Description: "把对话中沉淀出的门店通用做法提交为一条「待老板审批的 SOP 技能建议卡」。" +
		"提交后状态为 pending，不会自动生效，必须由老板在后台批准后才生效；严禁在任何字段中写入顾客姓名、别名或手机号/尾号。",
	Parameters: map[string]any{
		"type": "object",
		"properties": map[string]any{
			"slug":        map[string]any{"type": "string", "description": "英文小写加下划线标识（2-64 位，不能与内置技能重名）"},
			"title":       map[string]any{"type": "string", "description": "简短标题（1-80 字，不含顾客隐私）"},
			"summary":     map[string]any{"type": "string", "description": "一句话用途，用于审批生效后的技能目录（1-120 字）"},
			"runs":        map[string]any{"type": "array", "items": map[string]any{"type": "string", "enum": []string{"chat", "staff", "store"}}, "minItems": 1},
			"body":        map[string]any{"type": "string", "description": "可复用的门店 SOP 正文（1-1500 字，严禁含顾客姓名/别名/手机号/尾号）"},
			"source_note": map[string]any{"type": "string", "description": "可选来源背景说明（最多 200 字，不含顾客隐私）"},
		},
		"required": []string{"slug", "title", "summary", "runs", "body"},
	},
}

type skillProposalTool struct {
	tx       func(ctx context.Context, fn func(q *dbgen.Queries) error) error
	tenantID uuid.UUID
	storeID  uuid.UUID
	staffID  uuid.UUID
	now      time.Time
}

func (t skillProposalTool) call(ctx context.Context, args string) (json.RawMessage, error) {
	var in struct {
		Slug       string   `json:"slug"`
		Title      string   `json:"title"`
		Summary    string   `json:"summary"`
		Runs       []string `json:"runs"`
		Body       string   `json:"body"`
		SourceNote string   `json:"source_note"`
	}
	if err := json.Unmarshal(ops.RepairJSONSyntax([]byte(args)), &in); err != nil {
		// rule-untested: 模型 JSON 参数由工具循环保证合法，解析失败退回规则提示
		return nil, ops.Rule("技能建议卡参数格式不正确")
	}
	var proposal storeskills.Proposal
	if err := t.tx(ctx, func(q *dbgen.Queries) error {
		var err error
		proposal, err = storeskills.ProposeFromAI(ctx, q, t.now, t.tenantID, t.storeID, t.staffID, storeskills.Draft{
			Slug:       in.Slug,
			Title:      in.Title,
			Summary:    in.Summary,
			Runs:       in.Runs,
			Body:       in.Body,
			SourceNote: in.SourceNote,
		})
		return err
	}); err != nil {
		return nil, err
	}
	out, err := json.Marshal(map[string]any{
		"id":      proposal.ID,
		"slug":    proposal.Slug,
		"status":  proposal.Status,
		"message": "已提交门店 SOP 技能建议卡（待老板审批，当前未生效；需老板批准后才进入生效技能集）",
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}
