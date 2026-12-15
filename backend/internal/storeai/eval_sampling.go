package storeai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/aiconversations"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/privacy"
	"github.com/wzhlinhai/salon/backend/internal/settings"
)

// 线上抽样评测用例（工单 #637）：每个营业日结束后，从那天「有料」的员工对话轮次和运行会话里抽几条，经外发同一条去标识（ai.Deidentify）后
// 存进 ai_eval_samples 当待审用例，不自动进评测集。有没有料直接用夜间提炼的判定（chatRecordHasSubstance、runRecordHasSubstance）。
// 不调模型；对业务数据只读，只写 ai_eval_samples、ai_eval_sample_days；去标识用只在内存里的代号账本（sampleCodeBook），不碰线上的 ai_customer_codes。
// 随每小时一次的告警检查（runAIAlerts）跑，不另设定时器；一个营业日只抽一次（ai_eval_sample_days），服务停了几天的日子会补抽，最多补到调用过程的保留期。
const (
	// EvalSampleDailyMax 是每家门店每个营业日最多抽几条。定 6 是因为审核是人和子代理的工作量：一天 6 条、一周 40 条上下，
	// 一批审得完；评测用例文件上限 80 条（现有 72 条），太多会很快撑满，宁可少而新。
	EvalSampleDailyMax = 6

	// 存下的文字长度上限（字符数）：问题、实际回答、每次工具调用的参数和结果摘要。审核要看的是做了什么，不是整段原文。
	evalSampleQuestionRunes = 1500
	evalSampleAnswerRunes   = 1500
	evalSampleArgsRunes     = 800
	evalSampleResultRunes   = 600
	evalSampleMaxCalls      = 30
)

// 来源种类和信号类型（存进 ai_eval_samples 的取值）。
const (
	SampleSourceChatTurn = "chat_turn"
	SampleSourceRun      = "run"

	SampleSignalToolError     = "tool_error"
	SampleSignalDraftRejected = "draft_rejected"
	SampleSignalStaffWords    = "staff_words"
)

// sampleSignals 是三类信号，也是轮流挑的顺序：最稀少、最能说明问题的在前。
var sampleSignals = []string{SampleSignalToolError, SampleSignalDraftRejected, SampleSignalStaffWords}

// sampleTx 是在门店租户事务里执行的函数（同 RunInput.Tx）。
type sampleTx func(ctx context.Context, fn func(q *dbgen.Queries) error) error

// sampleCandidate 是一条有料的来源：owner 是它所属的对话或运行会话（同一营业日同一个 owner 只取一条）。
type sampleCandidate struct {
	kind     string
	sourceID uuid.UUID
	owner    uuid.UUID
	at       time.Time
	signal   string
	staffID  *uuid.UUID
	messages []ai.Message
}

// chatSignal 返回一轮员工对话的信号类型，没有料返回空串：有料与否用夜间提炼的判定；有料的里面，工具报错 > 草稿被拒 > 员工说了话。
func chatSignal(messages []ai.Message) string {
	if !chatRecordHasSubstance(messages) {
		return ""
	}
	if slices.ContainsFunc(messages, func(m ai.Message) bool { return m.Role == ai.RoleTool && m.Failed }) {
		return SampleSignalToolError
	}
	if slices.ContainsFunc(messages, func(m ai.Message) bool {
		return m.Role == ai.RoleUser && strings.HasPrefix(m.Content, aiconversations.EventPrefix) && strings.Contains(m.Content, draftRejectedMark)
	}) {
		return SampleSignalDraftRejected
	}
	return SampleSignalStaffWords
}

// runSignal 返回一次运行的信号类型，没有料返回空串：工具报错 > 草稿被拒（运行里没有员工本人的话）。
func runSignal(messages []ai.Message) string {
	if !runRecordHasSubstance(messages) {
		return ""
	}
	if slices.ContainsFunc(messages, func(m ai.Message) bool { return m.Role == ai.RoleTool && m.Failed }) {
		return SampleSignalToolError
	}
	return SampleSignalDraftRejected
}

func signalRank(signal string) int { return slices.Index(sampleSignals, signal) }

// pickSamples 从候选里挑至多 limit 条：同一个 owner（对话或运行会话）只留信号最稀少的一条（同级取最早的）；
// 然后三类信号轮流取，每类内按时间从早到晚，某一类取完就只从别的类取。结果只取决于候选，不随机。
func pickSamples(candidates []sampleCandidate, limit int) []sampleCandidate {
	best := map[uuid.UUID]sampleCandidate{}
	for _, c := range candidates {
		if cur, ok := best[c.owner]; !ok || signalRank(c.signal) < signalRank(cur.signal) || signalRank(c.signal) == signalRank(cur.signal) && c.at.Before(cur.at) {
			best[c.owner] = c
		}
	}
	buckets := map[string][]sampleCandidate{}
	for _, c := range best {
		buckets[c.signal] = append(buckets[c.signal], c)
	}
	for _, list := range buckets {
		slices.SortFunc(list, func(a, b sampleCandidate) int {
			if c := a.at.Compare(b.at); c != 0 {
				return c
			}
			return strings.Compare(a.sourceID.String(), b.sourceID.String())
		})
	}
	var out []sampleCandidate
	for len(out) < limit {
		took := false
		for _, signal := range sampleSignals {
			if len(out) == limit || len(buckets[signal]) == 0 {
				continue
			}
			out = append(out, buckets[signal][0])
			buckets[signal] = buckets[signal][1:]
			took = true
		}
		if !took {
			break
		}
	}
	return out
}

// sampleDay 是一个待抽样的营业日和它的时间窗口 [from, to)。
type sampleDay struct {
	day      time.Time
	from, to time.Time
}

// SampleEvalCases 给一家门店补抽所有已结束、还没抽过的营业日（最早到调用过程的保留期），返回这次新存了几条待审用例。
// 每个营业日在自己的事务里存完并记下已抽过，中途出错的日子下次再来，已存的来源不会重复（门店内来源唯一）。
func SampleEvalCases(ctx context.Context, tx sampleTx, tenantID, storeID uuid.UUID, now time.Time) (int, error) {
	var pending []sampleDay
	var owners []uuid.UUID
	var staffNames []string
	err := tx(ctx, func(q *dbgen.Queries) error {
		if _, err := q.GetStore(ctx, storeID); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return nil // 这个租户看不到的门店：什么都不抽
			}
			return err
		}
		// 每小时都来：先用一次查询看最近一个日历日的营业日是不是已经抽过（中间也没有缺口），是就立即返回，不去读设置历史。
		window := settings.Date(now).AddDate(0, 0, -(int(ChatTraceRetention/(24*time.Hour)) + 1))
		marked, err := q.ListEvalSampleDays(ctx, dbgen.ListEvalSampleDaysParams{StoreID: storeID, Since: pgtype.Date{Time: window, Valid: true}})
		if err != nil {
			return err
		}
		if upToDate(marked, settings.Date(now).AddDate(0, 0, -1)) {
			return nil
		}
		today, err := settings.BusinessDate(ctx, q, storeID, now)
		if err != nil {
			return err
		}
		days := int(ChatTraceRetention / (24 * time.Hour))
		// 要算 today-days-1 到 today-1 共 days+1 个营业日的结束点：每天的窗口从前一天的结束点起。
		all := make([]time.Time, 0, days+1)
		for i := days + 1; i >= 1; i-- {
			all = append(all, today.AddDate(0, 0, -i))
		}
		deadlines, err := settings.BusinessDayDeadlines(ctx, q, storeID, all)
		if err != nil {
			return err
		}
		done, err := q.ListEvalSampleDays(ctx, dbgen.ListEvalSampleDaysParams{StoreID: storeID, Since: pgtype.Date{Time: all[1], Valid: true}})
		if err != nil {
			return err
		}
		sampled := map[string]bool{}
		for _, d := range done {
			sampled[d.Time.Format(time.DateOnly)] = true
		}
		for i := 1; i < len(all); i++ {
			if deadlines[i].After(now) || sampled[all[i].Format(time.DateOnly)] {
				continue
			}
			pending = append(pending, sampleDay{day: all[i], from: deadlines[i-1], to: deadlines[i]})
		}
		if len(marked) == 0 && len(pending) > 1 {
			pending = pending[len(pending)-1:] // 第一次上线不补抽旧数据：门店从没抽过，只抽最近一个已结束的营业日
		}
		if len(pending) == 0 {
			return nil
		}
		if owners, err = q.ListOwnerIDs(ctx, storeID); err != nil {
			return err
		}
		staffNames, err = q.ListStaffNames(ctx, storeID)
		if err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	// 一天出错不卡后面：照抽别的日子，错误汇总返回；出错的那天没有记已抽过，下次再来。
	total := 0
	var errs []error
	for _, day := range pending {
		n, err := sampleOneDay(ctx, tx, tenantID, storeID, day, now, owners, staffNames)
		if err != nil {
			errs = append(errs, fmt.Errorf("sample eval cases for %s: %w", day.day.Format(time.DateOnly), err))
			continue
		}
		total += n
	}
	return total, errors.Join(errs...)
}

// upToDate 说明已抽过的营业日是否一直排到 latest（含）而且中间没有缺口：最早的一天到 latest 每天都有。
func upToDate(marked []pgtype.Date, latest time.Time) bool {
	have := map[string]bool{}
	first := latest
	for _, d := range marked {
		have[d.Time.Format(time.DateOnly)] = true
		if d.Time.Before(first) {
			first = d.Time
		}
	}
	if !have[latest.Format(time.DateOnly)] {
		return false
	}
	for day := first; day.Before(latest); day = day.AddDate(0, 0, 1) {
		if !have[day.Format(time.DateOnly)] {
			return false
		}
	}
	return true
}

// sampleOneDay 抽一个营业日：在一个事务里先拿 (门店, 营业日) 的咨询锁，再读窗口内有料的来源、挑、去标识、存、记下这一天抽过。
// 数当天已有条数和插入同在这个事务里，两路同时抽也不会超每日上限；出错整天回滚，下次再来。
func sampleOneDay(ctx context.Context, tx sampleTx, tenantID, storeID uuid.UUID, day sampleDay, now time.Time, owners []uuid.UUID, staffNames []string) (int, error) {
	inserted := 0
	err := tx(ctx, func(q *dbgen.Queries) error {
		inserted = 0
		date := pgtype.Date{Time: day.day, Valid: true}
		if err := q.LockEvalSampleDay(ctx, dbgen.LockEvalSampleDayParams{StoreID: storeID, Day: date}); err != nil {
			return err
		}
		candidates, err := loadSampleCandidates(ctx, q, storeID, day)
		if err != nil {
			return err
		}
		ids := make([]uuid.UUID, len(candidates))
		for i, c := range candidates {
			ids[i] = c.sourceID
		}
		already, err := q.ListSampledSources(ctx, dbgen.ListSampledSourcesParams{StoreID: storeID, SourceIds: ids})
		if err != nil {
			return err
		}
		taken := map[string]bool{}
		for _, a := range already {
			taken[a.SourceKind+"/"+a.SourceID.String()] = true
		}
		candidates = slices.DeleteFunc(candidates, func(c sampleCandidate) bool { return taken[c.kind+"/"+c.sourceID.String()] })
		have, err := q.CountEvalSamplesOn(ctx, dbgen.CountEvalSamplesOnParams{StoreID: storeID, SampledOn: date})
		if err != nil {
			return err
		}
		room := max(EvalSampleDailyMax-int(have), 0)
		for _, c := range pickSamples(candidates, room) {
			row, err := buildEvalSample(ctx, q, tenantID, storeID, day, now, c, owners, staffNames)
			if err != nil {
				return err
			}
			n, err := q.InsertEvalSample(ctx, row)
			if err != nil {
				return err
			}
			inserted += int(n)
		}
		return q.InsertEvalSampleDay(ctx, dbgen.InsertEvalSampleDayParams{TenantID: tenantID, StoreID: storeID, Day: date})
	})
	return inserted, err
}

// loadSampleCandidates 读窗口内本店有料的员工对话轮次和运行会话，信号类型已判好。「本轮」「窗口内」的截取和夜间提炼一样。
func loadSampleCandidates(ctx context.Context, q *dbgen.Queries, storeID uuid.UUID, day sampleDay) ([]sampleCandidate, error) {
	var out []sampleCandidate
	traces, err := q.ListSampleChatTraces(ctx, dbgen.ListSampleChatTracesParams{StoreID: storeID, FromAt: timestamp(day.from), ToAt: timestamp(day.to)})
	if err != nil {
		return nil, err
	}
	for _, t := range traces {
		var messages []ai.Message
		if json.Unmarshal(t.Messages, &messages) != nil {
			continue
		}
		messages = chatThisRound(messages)
		if signal := chatSignal(messages); signal != "" {
			staff := t.StaffID
			out = append(out, sampleCandidate{kind: SampleSourceChatTurn, sourceID: t.ID, owner: t.ConversationID, at: t.CreatedAt.Time, signal: signal, staffID: &staff, messages: messages})
		}
	}
	sessions, err := q.ListSampleRunSessions(ctx, dbgen.ListSampleRunSessionsParams{StoreID: storeID, FromAt: timestamp(day.from), ToAt: timestamp(day.to)})
	if err != nil {
		return nil, err
	}
	for _, s := range sessions {
		var messages []ai.Message
		if json.Unmarshal(s.Messages, &messages) != nil {
			continue
		}
		messages = runThisWindow(messages, int(s.RunsEnded))
		if signal := runSignal(messages); signal != "" {
			out = append(out, sampleCandidate{kind: SampleSourceRun, sourceID: runSourceID(s.ID, day.day), owner: s.ID, at: s.UpdatedAt.Time, signal: signal, messages: messages})
		}
	}
	return out, nil
}

// runSourceID 是运行会话在某个营业日的来源编号：会话编号加营业日稳定派生。运行会话可以跨天复用，
// 一个会话在不同营业日各有各的窗口内容，所以每天一个来源；同一会话同一天始终是同一个编号，不会重复抽。
func runSourceID(session uuid.UUID, day time.Time) uuid.UUID {
	return uuid.NewSHA1(session, []byte("eval-sample-run:"+day.Format(time.DateOnly)))
}

// sampleCall 是待审用例里一次实际的工具调用：名字、参数、结果摘要（都已去标识并截短）和是否出错。
type sampleCall struct {
	Tool      string `json:"tool"`
	Arguments string `json:"arguments"`
	Result    string `json:"result"`
	Failed    bool   `json:"failed,omitempty"`
}

// buildEvalSample 把一条候选去标识并整理成一行待存的待审用例。
func buildEvalSample(ctx context.Context, q *dbgen.Queries, tenantID, storeID uuid.UUID, day sampleDay, now time.Time, c sampleCandidate, owners []uuid.UUID, staffNames []string) (dbgen.InsertEvalSampleParams, error) {
	book := &sampleCodeBook{q: q, storeID: storeID}
	hidden, err := deidentifyForSample(ctx, staffNameBook{inner: book, names: staffNames}, withoutSystem(c.messages))
	if err != nil {
		return dbgen.InsertEvalSampleParams{}, fmt.Errorf("de-identify %s %s: %w", c.kind, c.sourceID, err)
	}
	question, calls, answer := summarizeSample(c.kind, hidden)
	rawCalls, err := json.Marshal(calls)
	if err != nil {
		return dbgen.InsertEvalSampleParams{}, err
	}
	var role *string
	if c.staffID != nil && slices.Contains(owners, *c.staffID) {
		owner := "owner"
		role = &owner
	}
	return dbgen.InsertEvalSampleParams{
		TenantID: tenantID, StoreID: storeID, SourceKind: c.kind, SourceID: c.sourceID, Signal: c.signal,
		SampledOn: pgtype.Date{Time: day.day, Valid: true}, Question: question, Role: role,
		ActualCalls: rawCalls, ActualAnswer: answer, CreatedAt: timestamp(now),
	}, nil
}

func withoutSystem(messages []ai.Message) []ai.Message {
	return slices.DeleteFunc(slices.Clone(messages), func(m ai.Message) bool { return m.Role == ai.RoleSystem })
}

// deidentifyForSample 让消息走一遍外发去标识（ai.Deidentify）：用一个只记录请求的模型接在它里面，拿到的就是要发给外部模型的那份。
// 所有消息都去标识，包括员工自己说的话（外发时它原样发，存成用例就不行）。
func deidentifyForSample(ctx context.Context, book ai.CodeBook, messages []ai.Message) ([]ai.Message, error) {
	capture := &captureModel{}
	if _, err := ai.Deidentify(capture, book, nil).Chat(ctx, messages, nil); err != nil {
		return nil, err
	}
	return capture.got, nil
}

// sampleCodeBook 是抽样用的内存代号账本（ai.CodeBook）：只在这一条样本里按出现顺序给顾客编代号（顾客A、顾客B……），
// 不写 ai_customer_codes、不加锁——线上账本是员工对话和运行会话的状态，抽样不能往里添代号。姓名每次从顾客档案读。
type sampleCodeBook struct {
	q        *dbgen.Queries
	storeID  uuid.UUID
	assigned []ai.CustomerCode
}

func (b *sampleCodeBook) Resolve(ctx context.Context, ids []uuid.UUID, text string) ([]ai.CustomerCode, error) {
	have := map[uuid.UUID]bool{}
	for _, c := range b.assigned {
		have[c.ID] = true
	}
	if len(ids) > 0 {
		rows, err := b.q.ListCustomerNamesByIDs(ctx, dbgen.ListCustomerNamesByIDsParams{StoreID: b.storeID, Ids: ids})
		if err != nil {
			return nil, err
		}
		known := map[uuid.UUID]string{}
		for _, row := range rows {
			if row.Name != nil {
				known[row.ID] = *row.Name
			} else {
				known[row.ID] = ""
			}
		}
		for _, id := range ids { // 按请求里出现的顺序，不是顾客的编号忽略
			if name, ok := known[id]; ok && !have[id] {
				have[id] = true
				b.assigned = append(b.assigned, ai.CustomerCode{ID: id, Code: ai.CustomerCodeFor(len(b.assigned) + 1), Name: name})
			}
		}
	}
	named, err := b.q.ListCustomersNamedInText(ctx, dbgen.ListCustomersNamedInTextParams{StoreID: b.storeID, Body: text})
	if err != nil {
		return nil, err
	}
	for _, row := range named {
		if !have[row.ID] && row.Name != nil && ai.NameInText(text, *row.Name) {
			have[row.ID] = true
			b.assigned = append(b.assigned, ai.CustomerCode{ID: row.ID, Code: ai.CustomerCodeFor(len(b.assigned) + 1), Name: *row.Name})
		}
	}
	staff, err := b.staffNameSet(ctx)
	if err != nil {
		return nil, err
	}
	aliased, err := b.q.ListCustomersAliasedInText(ctx, dbgen.ListCustomersAliasedInTextParams{StoreID: b.storeID, Body: text})
	if err != nil {
		return nil, err
	}
	for _, row := range aliased {
		if !have[row.CustomerID] && !staff[strings.ToLower(strings.TrimSpace(row.Alias))] && ai.NameInText(text, row.Alias) {
			have[row.CustomerID] = true
			b.assigned = append(b.assigned, ai.CustomerCode{ID: row.CustomerID, Code: ai.CustomerCodeFor(len(b.assigned) + 1)})
		}
	}
	if len(b.assigned) == 0 {
		return nil, nil
	}
	known := make([]uuid.UUID, len(b.assigned))
	for i, c := range b.assigned {
		known[i] = c.ID
	}
	names, err := b.q.ListCustomerNamesByIDs(ctx, dbgen.ListCustomerNamesByIDsParams{StoreID: b.storeID, Ids: known})
	if err != nil {
		return nil, err
	}
	namesByID := map[uuid.UUID]string{}
	for _, row := range names {
		if row.Name != nil {
			namesByID[row.ID] = *row.Name
		} else {
			namesByID[row.ID] = ""
		}
	}
	aliasRows, err := b.q.ListCustomerAliasesByIDs(ctx, dbgen.ListCustomerAliasesByIDsParams{StoreID: b.storeID, Ids: known})
	if err != nil {
		return nil, err
	}
	aliasesByID := map[uuid.UUID][]string{}
	for _, row := range aliasRows {
		if staff[strings.ToLower(strings.TrimSpace(row.Alias))] {
			continue
		}
		aliasesByID[row.CustomerID] = append(aliasesByID[row.CustomerID], row.Alias)
	}
	for i := range b.assigned {
		c := &b.assigned[i]
		if name, ok := namesByID[c.ID]; ok {
			c.Name = name
		}
		c.Aliases = aliasesByID[c.ID]
	}
	return slices.Clone(b.assigned), nil
}

// staffNameSet 是本店员工的姓名和别名（小写、去首尾空白）的集合；顾客别名与员工别名相同时不单独给顾客代号。
func (b *sampleCodeBook) staffNameSet(ctx context.Context) (map[string]bool, error) {
	names, err := b.q.ListStaffNames(ctx, b.storeID)
	if err != nil {
		return nil, err
	}
	out := make(map[string]bool, len(names))
	for _, name := range names {
		out[strings.ToLower(strings.TrimSpace(name))] = true
	}
	return out, nil
}

// captureModel 记下收到的请求，不回答。
type captureModel struct{ got []ai.Message }

func (m *captureModel) Chat(_ context.Context, messages []ai.Message, _ []ops.Tool) (ai.Message, error) {
	m.got = slices.Clone(messages)
	return ai.Message{Role: ai.RoleAssistant}, nil
}

// staffNameBook 在顾客代号账本之外，把本店员工的姓名也换成代号（员工甲：「员工」加字母，和顾客的代号不会混）。
// 外发时员工姓名不换（模型要用它称呼员工）；存成评测用例不能带真名，所以这里补上，替换仍由 ai.Deidentify 做。
type staffNameBook struct {
	inner ai.CodeBook
	names []string
}

// StaffNames 实现 ai.StaffNameBook：让自由文本人名识别放行本店员工的姓名和别名。
func (b staffNameBook) StaffNames(context.Context) ([]string, error) {
	return slices.Clone(b.names), nil
}

func (b staffNameBook) Resolve(ctx context.Context, ids []uuid.UUID, text string) ([]ai.CustomerCode, error) {
	codes, err := b.inner.Resolve(ctx, ids, text)
	if err != nil {
		return nil, err
	}
	for i, name := range b.names {
		if ai.NameInText(text, name) {
			codes = append(codes, ai.CustomerCode{ID: uuid.Nil, Code: "员工" + strings.TrimPrefix(ai.CustomerCodeFor(i+1), ai.CodePrefix), Name: name})
		}
	}
	return codes, nil
}

// summarizeSample 从去标识后的消息里取问题、实际工具调用和最终回答，全部截短，再把残留的手机号打码
// （去标识只给非 assistant 的消息打码，模型自己写的回答和工具参数里的号码也要处理）。
func summarizeSample(kind string, messages []ai.Message) (question string, calls []sampleCall, answer string) {
	mask := func(text string, limit int) string { return truncateRunes(privacy.MaskPhonesInText(text), limit) }
	switch kind {
	case SampleSourceRun:
		var batches []string
		for _, m := range messages {
			if eventBatchMessage(m) {
				batches = append(batches, m.Content)
			}
		}
		question = strings.Join(batches, "\n")
	default:
		for i := len(messages) - 1; i >= 0 && question == ""; i-- {
			if staffSpoke(messages[i]) {
				question = messages[i].Content
			}
		}
	}
	if strings.TrimSpace(question) == "" {
		if i := slices.IndexFunc(messages, func(m ai.Message) bool { return m.Role == ai.RoleUser }); i >= 0 {
			question = messages[i].Content
		}
	}
	if strings.TrimSpace(question) == "" {
		question = "（这一轮没有输入文字）"
	}
	index := map[string]int{}
	for _, m := range messages {
		switch m.Role {
		case ai.RoleAssistant:
			for _, call := range m.ToolCalls {
				if len(calls) < evalSampleMaxCalls {
					index[call.ID] = len(calls)
					calls = append(calls, sampleCall{Tool: call.Name, Arguments: mask(call.Arguments, evalSampleArgsRunes)})
				}
			}
			if strings.TrimSpace(m.Content) != "" {
				answer = m.Content
			}
		case ai.RoleTool:
			if i, ok := index[m.ToolCallID]; ok {
				calls[i].Result = mask(m.Content, evalSampleResultRunes)
				calls[i].Failed = m.Failed
			}
		}
	}
	if calls == nil {
		calls = []sampleCall{}
	}
	return mask(question, evalSampleQuestionRunes), calls, mask(answer, evalSampleAnswerRunes)
}

// sampleEvalCasesSafely 是告警检查顺手做的抽样：出错只记日志、不让告警检查失败（抽样是辅助，不能挡住告警），下一小时再试。
func (r *Runner) sampleEvalCasesSafely(ctx context.Context, in RunInput) {
	if n, err := SampleEvalCases(ctx, in.Tx, in.TenantID, in.StoreID, in.Now); err != nil {
		r.logger().Warn("eval sampling failed", "store", in.StoreID, "err", err)
	} else if n > 0 {
		r.logger().Info("eval samples stored", "store", in.StoreID, "count", n)
	}
}
