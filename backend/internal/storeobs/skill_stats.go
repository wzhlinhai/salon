package storeobs

import (
	"context"
	"encoding/json"
	"maps"
	"regexp"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/settings"
)

// defaultSkillStatsDays 是技能使用统计不给 days 时看最近几个营业日（含今天）。
const defaultSkillStatsDays = 30

// registerSkillStats 声明技能使用统计：只读、只给老板、不向 AI 开放（月度复盘用，不驱动 AI 行为）。
func registerSkillStats(r *ops.Registry) {
	ops.Register(r, ops.Operation[AISkillStatsInput, AISkillStats]{
		Name: "ai_skill_stats", Summary: "最近一段营业日里每份 AI 技能被加载的次数、加载过它的运行数，和这些运行的结局（正常结束、失败、草稿被确认、被拒绝、过期、仍待处理），另给没加载任何技能的运行作对照；老板看，月度复盘用", Kind: ops.Read,
		Permission: ops.LoggedIn, AI: ops.AINone, Handle: aiSkillStats,
	})
}

// AISkillStatsInput 选统计的时间段。
type AISkillStatsInput struct {
	Days int32 `json:"days,omitempty" minimum:"0" maximum:"366" doc:"看最近几个营业日（含今天），默认 30"`
}

// AISkillOutcomes 是一批运行的结局个数；一次运行只算一个结局：起草了草稿的按草稿算（有待处理的算待处理，否则有被拒绝的算被拒绝，否则有过期的算过期，否则算被确认），没起草的按失败与否算。
type AISkillOutcomes struct {
	Finished       int64 `json:"finished" doc:"正常结束，没起草草稿"`
	Failed         int64 `json:"failed" doc:"失败（运行失败或撞期限；员工对话里存了失败说明的回答），没起草草稿"`
	DraftConfirmed int64 `json:"draft_confirmed" doc:"起草的草稿都已确认"`
	DraftRejected  int64 `json:"draft_rejected" doc:"起草的草稿里有被拒绝的，没有待处理的"`
	DraftExpired   int64 `json:"draft_expired" doc:"起草的草稿里有过期的，没有待处理和被拒绝的"`
	DraftPending   int64 `json:"draft_pending" doc:"起草的草稿里还有待处理的"`
}

// AISkillStat 是一份技能在时间段内的使用：加载次数、加载过它的运行数（同一次运行加载几次只算一个运行）和这些运行的结局。
type AISkillStat struct {
	Skill    string          `json:"skill"`
	Loads    int64           `json:"loads"`
	Runs     int64           `json:"runs"`
	Outcomes AISkillOutcomes `json:"outcomes"`
}

// AISkillBaseline 是时间段内没加载任何技能的运行，给每份技能的结局作对照。
type AISkillBaseline struct {
	Runs     int64           `json:"runs"`
	Outcomes AISkillOutcomes `json:"outcomes"`
}

// AISkillStats 是技能使用统计。运行包括门店运行、员工运行（一个会话，按最近更新时间归入时间段，结局取会话最近一次运行的结束原因）
// 和员工对话里 AI 的回答（一条回答一次运行，按回答时间归入时间段）；没有存下加载记录的老回答算「没加载技能」。
type AISkillStats struct {
	From      string          `json:"from" doc:"时间段第一个营业日，YYYY-MM-DD"`
	To        string          `json:"to" doc:"时间段最后一个营业日（今天），YYYY-MM-DD"`
	TotalRuns int64           `json:"total_runs" doc:"时间段内的运行总数"`
	Skills    []AISkillStat   `json:"skills" doc:"每份现有技能一行（没人加载也列），加上已被删掉但时间段内还被加载过的技能，按名字排序"`
	NoSkill   AISkillBaseline `json:"no_skill"`
}

// skillRun 是统计里的一次运行：加载过的技能（名字到次数）、是否失败、起草的草稿编号。
type skillRun struct {
	skills map[string]int
	failed bool
	drafts []uuid.UUID
}

// draftResultID 取起草工具结果开头的草稿编号：结果是草稿的 JSON，第一个字段是 id。
var draftResultID = regexp.MustCompile(`^\{"id":"([0-9a-fA-F-]{36})"`)

// recordSkillLoads 记下一条员工对话回答里成功加载过的技能，和回答在同一个事务里写。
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

func aiSkillStats(ctx context.Context, env ops.Env, in *AISkillStatsInput) (*AISkillStats, error) {
	if !env.Caller.Owner {
		return nil, ops.ErrForbidden
	}
	storeID := env.Caller.StoreID
	days := int(in.Days)
	if days == 0 {
		days = defaultSkillStatsDays
	}
	today, err := settings.BusinessDate(ctx, env.Q, storeID, env.Now)
	if err != nil {
		return nil, err
	}
	first := today.AddDate(0, 0, 1-days)
	// 营业日 D 从 D-1 的结束时刻起：第一天的起点是它前一天的结束时刻，终点是今天的结束时刻。
	deadlines, err := settings.BusinessDayDeadlines(ctx, env.Q, storeID, []time.Time{first.AddDate(0, 0, -1), today})
	if err != nil {
		return nil, err
	}
	starts, ends := timestamp(deadlines[0]), timestamp(deadlines[1])
	runs, err := sessionSkillRuns(ctx, env.Q, storeID, starts, ends)
	if err != nil {
		return nil, err
	}
	chatRuns, err := chatSkillRuns(ctx, env.Q, storeID, starts, ends)
	if err != nil {
		return nil, err
	}
	runs = append(runs, chatRuns...)
	statuses, err := draftStatuses(ctx, env.Q, storeID, runs)
	if err != nil {
		return nil, err
	}
	out := &AISkillStats{From: first.Format(settings.DateLayout), To: today.Format(settings.DateLayout), TotalRuns: int64(len(runs))}
	bySkill := map[string]*AISkillStat{}
	for _, skill := range ai.Skills() {
		bySkill[skill.Name] = &AISkillStat{Skill: skill.Name}
	}
	for _, run := range runs {
		if len(run.skills) == 0 {
			out.NoSkill.Runs++
			out.NoSkill.Outcomes.count(run, statuses)
			continue
		}
		for name, loads := range run.skills {
			stat := bySkill[name]
			if stat == nil {
				stat = &AISkillStat{Skill: name}
				bySkill[name] = stat
			}
			stat.Loads += int64(loads)
			stat.Runs++
			stat.Outcomes.count(run, statuses)
		}
	}
	out.Skills = make([]AISkillStat, 0, len(bySkill))
	for _, name := range slices.Sorted(maps.Keys(bySkill)) {
		out.Skills = append(out.Skills, *bySkill[name])
	}
	return out, nil
}

// count 把一次运行按它的结局算进个数。
func (o *AISkillOutcomes) count(run skillRun, statuses map[uuid.UUID]string) {
	found := map[string]bool{}
	for _, id := range run.drafts {
		if status, ok := statuses[id]; ok {
			found[status] = true
		}
	}
	switch {
	case found["pending"]:
		o.DraftPending++
	case found["rejected"]:
		o.DraftRejected++
	case found["expired"]:
		o.DraftExpired++
	case len(found) > 0:
		o.DraftConfirmed++
	case run.failed:
		o.Failed++
	default:
		o.Finished++
	}
}

// sessionSkillRuns 取时间段内门店运行和员工运行（收件箱会话）的技能加载：调用在会话消息里，失败的调用（技能不存在或不适用）不算加载。
func sessionSkillRuns(ctx context.Context, q *dbgen.Queries, storeID uuid.UUID, starts, ends pgtype.Timestamptz) ([]skillRun, error) {
	rows, err := q.ListAISkillRuns(ctx, dbgen.ListAISkillRunsParams{StoreID: storeID, Starts: starts, Ends: ends})
	if err != nil {
		return nil, err
	}
	runs := make([]skillRun, len(rows))
	for i, row := range rows {
		var calls []ai.ToolCall
		var failedCalls, results []string
		if err := json.Unmarshal(row.SkillCalls, &calls); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(row.FailedCalls, &failedCalls); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(row.DraftResults, &results); err != nil {
			return nil, err
		}
		run := skillRun{skills: map[string]int{}, failed: row.EndReason != nil && (*row.EndReason == "failed" || *row.EndReason == "deadline")}
		for _, call := range calls {
			if name := ai.SkillArgument(call.Arguments); name != "" && !slices.Contains(failedCalls, call.ID) {
				run.skills[name]++
			}
		}
		for _, result := range results {
			if match := draftResultID.FindStringSubmatch(result); match != nil {
				if id, err := uuid.Parse(match[1]); err == nil {
					run.drafts = append(run.drafts, id)
				}
			}
		}
		runs[i] = run
	}
	return runs, nil
}

// chatSkillRuns 取时间段内员工对话里 AI 的回答：一条回答一次运行，技能加载记在 ai_skill_loads，草稿在回答的 draft_ids 里。
func chatSkillRuns(ctx context.Context, q *dbgen.Queries, storeID uuid.UUID, starts, ends pgtype.Timestamptz) ([]skillRun, error) {
	answers, err := q.ListAIChatAnswers(ctx, dbgen.ListAIChatAnswersParams{StoreID: storeID, Starts: starts, Ends: ends})
	if err != nil {
		return nil, err
	}
	ids := make([]uuid.UUID, len(answers))
	index := make(map[uuid.UUID]int, len(answers))
	runs := make([]skillRun, len(answers))
	for i, answer := range answers {
		ids[i], index[answer.ID] = answer.ID, i
		runs[i] = skillRun{skills: map[string]int{}, failed: answer.Failed, drafts: answer.DraftIds}
	}
	loads, err := q.ListAISkillLoadsByMessages(ctx, dbgen.ListAISkillLoadsByMessagesParams{StoreID: storeID, MessageIds: ids})
	if err != nil {
		return nil, err
	}
	for _, load := range loads {
		runs[index[load.MessageID]].skills[load.Skill] += int(load.Loads)
	}
	return runs, nil
}

// draftStatuses 一次查询取这些运行起草的全部草稿的当前状态；确认后又被改过的（confirmed_modified）也算确认。
func draftStatuses(ctx context.Context, q *dbgen.Queries, storeID uuid.UUID, runs []skillRun) (map[uuid.UUID]string, error) {
	var ids []uuid.UUID
	for _, run := range runs {
		ids = append(ids, run.drafts...)
	}
	rows, err := q.ListDraftStatusesByIDs(ctx, dbgen.ListDraftStatusesByIDsParams{StoreID: storeID, Ids: ids})
	if err != nil {
		return nil, err
	}
	statuses := make(map[uuid.UUID]string, len(rows))
	for _, row := range rows {
		statuses[row.ID] = row.Status
	}
	return statuses, nil
}
