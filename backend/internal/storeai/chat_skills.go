package storeai

import (
	"context"
	"slices"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/storeskills"
)

// ListAISkillsInput 是技能列表的参数，没有可填的。
type ListAISkillsInput struct{}

// AISkill 是员工能在 AI 对话里选的一份技能。
type AISkill struct {
	Name    string `json:"name" doc:"发话时填进 skill 的名字"`
	Title   string `json:"title"`
	Summary string `json:"summary"`
	Store   bool   `json:"store" doc:"是不是本店自己的门店流程"`
}

// AISkillList 是能选的技能：系统自带的在前，本店的门店流程在后。
type AISkillList struct {
	Skills []AISkill `json:"skills"`
}

// chatSkills 是员工对话能用的技能，和系统提示里的技能目录是同一批：系统自带的在前，本店已批准的门店流程在后；store 是后者开始的位置。
func chatSkills(ctx context.Context, env ops.Env) (skills []ai.Skill, store int, err error) {
	approved, err := storeskills.LoadApproved(ctx, env.Q, env.Caller.StoreID)
	if err != nil {
		return nil, 0, err
	}
	skills = ai.SkillsFor(ai.RunKindChat)
	store = len(skills)
	for _, skill := range approved {
		if slices.Contains(skill.Runs, ai.RunKindChat) {
			skills = append(skills, skill)
		}
	}
	return skills, store, nil
}

func listAISkills(ctx context.Context, env ops.Env, _ *ListAISkillsInput) (*AISkillList, error) {
	skills, store, err := chatSkills(ctx, env)
	if err != nil {
		return nil, err
	}
	out := &AISkillList{Skills: []AISkill{}}
	for i, skill := range skills {
		out.Skills = append(out.Skills, AISkill{Name: skill.Name, Title: skill.Title, Summary: skill.Summary, Store: i >= store})
	}
	return out, nil
}

func chatSkill(ctx context.Context, env ops.Env, name string) (ai.Skill, error) {
	skills, _, err := chatSkills(ctx, env)
	if err != nil {
		return ai.Skill{}, err
	}
	i := slices.IndexFunc(skills, func(s ai.Skill) bool { return s.Name == name })
	if i < 0 {
		return ai.Skill{}, ops.Rule("这个技能已经停用，请重新选")
	}
	return skills[i], nil
}
