package ai

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/privacy"
)

const (
	// fidelitySectionHeader 是摘要末尾由代码提取的有效关键句柄区块标题；跨轮压缩时会先剥离旧区块再按最新状态重建。
	fidelitySectionHeader = "## 有效关键句柄（代码校验）"
	// maxFidelityHandles 是单份摘要最多保留的有效句柄条数，防多轮压缩无限膨胀。
	maxFidelityHandles = 12
	// maxFidelityRunes 是代码提取句柄区块的字数上限，保证总摘要预算不会被句柄区挤爆。
	maxFidelityRunes = 1000
	// redactedCustomerPlaceholder 与 SummaryPrivacyRule 保持一致。
	redactedCustomerPlaceholder = "某位顾客"
)

var (
	fidelityAmountPattern = regexp.MustCompile(`^-?\d+(?:\.\d{1,2})?$`)
	fidelityDatePattern   = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)
	fidelityStatusPattern = regexp.MustCompile(`^[a-z][a-z0-9_]{0,23}$`)
	fidelityUUIDPattern   = regexp.MustCompile(`(?i)\b[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\b`)
	fidelityLinePattern   = regexp.MustCompile(`^- ([a-z_]+): ([0-9a-fA-F-]{36})(?:（([^）]+)）)?$`)
)

// compactFact 是一条受严格白名单约束的活跃业务句柄（仅含校验过的实体种类、UUID、状态、最新金额与营业日；绝不含姓名、手机号或自由文本）。
type compactFact struct {
	Kind         string
	ID           string
	Status       string
	Amount       string
	BusinessDate string
	Active       bool
	Order        int
}

type factKey struct {
	kind string
	id   string
}

var allowedHandleKinds = map[string]bool{
	"order":       true,
	"appointment": true,
	"draft":       true,
	"card":        true,
	"aftersale":   true,
	"debt":        true,
	"red_packet":  true,
	"collection":  true,
	"action":      true,
	"customer":    true,
}

var handleFieldToKind = map[string]string{
	"order_id":             "order",
	"target_order_id":      "order",
	"keep_order_id":        "order",
	"appointment_id":       "appointment",
	"draft_id":             "draft",
	"card_id":              "card",
	"aftersale_id":         "aftersale",
	"debt_id":              "debt",
	"red_packet_id":        "red_packet",
	"collection_id":        "collection",
	"action_id":            "action",
	"customer_id":          "customer",
	"keep_customer_id":     "customer",
	"retained_customer_id": "customer",
}

var nestedObjectToKind = map[string]string{
	"order":       "order",
	"appointment": "appointment",
	"draft":       "draft",
	"card":        "card",
	"aftersale":   "aftersale",
	"debt":        "debt",
	"red_packet":  "red_packet",
	"collection":  "collection",
	"action":      "action",
	"customer":    "customer",
}

var toolResultPrimaryKind = map[string]string{
	"open_order":              "order",
	"get_order":               "order",
	"add_order_item":          "order",
	"remove_order_item":       "order",
	"restore_order_item":      "order",
	"reprice_order_item":      "order",
	"checkout_orders":         "order",
	"void_order":              "order",
	"merge_orders":            "order",
	"create_appointment":      "appointment",
	"reschedule_appointment":  "appointment",
	"confirm_appointment":     "appointment",
	"complete_appointment":    "appointment",
	"cancel_appointment":      "appointment",
	"cancel_my_appointment":   "appointment",
	"create_draft":            "draft",
	"compose_draft":           "draft",
	"update_draft_params":     "draft",
	"confirm_draft":           "draft",
	"reject_draft":            "draft",
	"get_draft":               "draft",
	"open_card":               "card",
	"get_card":                "card",
	"recharge_card":           "card",
	"adjust_card":             "card",
	"refund_card":             "card",
	"create_aftersale":        "aftersale",
	"approve_aftersale":       "aftersale",
	"reject_aftersale":        "aftersale",
	"get_aftersale":           "aftersale",
	"issue_red_packet":        "red_packet",
	"revoke_red_packet":       "red_packet",
	"get_collection":          "collection",
	"cancel_collection":       "collection",
	"refund_collection":       "collection",
	"undo_ai_action":          "action",
	"create_customer":         "customer",
	"get_customer":            "customer",
	"update_customer_profile": "customer",
}

// terminalStatuses 表示该句柄已作废、取消、拒绝、合并、退卡或撤回：绝不能继续留在摘要句柄区里。
var terminalStatuses = map[string]bool{
	"voided":     true,
	"merged":     true,
	"cancelled":  true,
	"canceled":   true,
	"rejected":   true,
	"expired":    true,
	"refunded":   true,
	"revoked":    true,
	"undone":     true,
	"no_show":    true,
	"failed":     true,
	"superseded": true,
}

// invalidatingTools 调用成功后会把参数中指定句柄标记为失效并从活跃句柄区清除。
var invalidatingTools = map[string]struct {
	kind string
	keys []string
}{
	"void_order":            {kind: "order", keys: []string{"order_id", "id"}},
	"cancel_appointment":    {kind: "appointment", keys: []string{"appointment_id", "id"}},
	"cancel_my_appointment": {kind: "appointment", keys: []string{"appointment_id", "id"}},
	"cancel_block":          {kind: "appointment", keys: []string{"block_id", "appointment_id", "id"}},
	"reject_draft":          {kind: "draft", keys: []string{"draft_id", "id"}},
	"refund_card":           {kind: "card", keys: []string{"card_id", "id"}},
	"revoke_red_packet":     {kind: "red_packet", keys: []string{"red_packet_id", "id"}},
	"cancel_collection":     {kind: "collection", keys: []string{"collection_id", "id"}},
	"reject_aftersale":      {kind: "aftersale", keys: []string{"aftersale_id", "id"}},
	"undo_ai_action":        {kind: "action", keys: []string{"action_id", "id"}},
}

// amountMutatingTools 会改变目标实体的金额：结果若未给出新金额，则必须清空缓存旧金额，绝不回填旧金额。
var amountMutatingTools = map[string]struct {
	kind string
	keys []string
}{
	"reprice_order_item":  {kind: "order", keys: []string{"order_id"}},
	"add_order_item":      {kind: "order", keys: []string{"order_id"}},
	"remove_order_item":   {kind: "order", keys: []string{"order_id"}},
	"restore_order_item":  {kind: "order", keys: []string{"order_id"}},
	"checkout_orders":     {kind: "order", keys: []string{"order_id", "order_ids"}},
	"update_draft_params": {kind: "draft", keys: []string{"draft_id", "id"}},
	"recharge_card":       {kind: "card", keys: []string{"card_id", "id"}},
	"adjust_card":         {kind: "card", keys: []string{"card_id", "id"}},
}

// amountKeysByPriority 按权威性从高到低挑选同一实体的最新有效金额。
var amountKeysByPriority = []string{
	"payable",
	"paid_amount",
	"total",
	"amount",
	"price",
	"balance",
}

var textCancelCues = []string{
	"已取消", "已撤单", "已作废", "已拒绝", "已过期", "已合并", "已退卡", "已撤回", "已撤销",
	"被拒绝", "取消了", "撤单了", "作废了", "退掉了",
}

var textAmountChangeCues = []string{
	"已改价", "已改金额", "金额已改", "价格已改", "已调价", "改价为", "改成了", "调价为", "优惠后",
}

var textHypotheticalCues = []string{
	"?", "？", "如果", "假如", "要是", "请问", "问下", "问一下", "会不会", "能不能", "是否", "吗",
}

// splitFidelityBlock 把上一份摘要拆成模型撰写的自然语言部分和代码生成的句柄区块，避免跨轮压缩把旧句柄抄进正文导致膨胀。
func splitFidelityBlock(previous string) (prose string, facts []compactFact) {
	if previous == "" {
		return "", nil
	}
	var headerStart int
	if idx := strings.Index(previous, "\n"+fidelitySectionHeader); idx >= 0 {
		headerStart = idx + 1
	} else if strings.HasPrefix(previous, fidelitySectionHeader) {
		headerStart = 0
	} else {
		return previous, nil
	}
	prose = strings.TrimSpace(previous[:headerStart])
	block := previous[headerStart:]
	order := 0
	for _, line := range strings.Split(block, "\n") {
		line = strings.TrimSpace(line)
		m := fidelityLinePattern.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		kind, rawID, meta := m[1], m[2], m[3]
		id, ok := parseValidUUID(rawID)
		if !ok || !allowedHandleKinds[kind] {
			continue
		}
		order++
		f := compactFact{Kind: kind, ID: id, Active: true, Order: order}
		if meta != "" {
			for _, part := range strings.Split(meta, "，") {
				part = strings.TrimSpace(part)
				switch {
				case strings.HasPrefix(part, "状态: "):
					st := strings.TrimSpace(strings.TrimPrefix(part, "状态: "))
					if isSafeStatus(st) && !terminalStatuses[st] {
						f.Status = st
					}
				case strings.HasPrefix(part, "金额: "):
					amt := strings.TrimSpace(strings.TrimPrefix(part, "金额: "))
					if fidelityAmountPattern.MatchString(amt) {
						f.Amount = amt
					}
				case strings.HasPrefix(part, "日期: "):
					d := strings.TrimSpace(strings.TrimPrefix(part, "日期: "))
					if fidelityDatePattern.MatchString(d) {
						f.BusinessDate = d
					}
				}
			}
		}
		facts = append(facts, f)
	}
	return prose, facts
}

type fidelityTracker struct {
	facts         map[factKey]*compactFact
	seq           int
	reconcileOnly bool
}

func newFidelityTracker(seed []compactFact) *fidelityTracker {
	tr := &fidelityTracker{facts: make(map[factKey]*compactFact, len(seed))}
	for _, f := range seed {
		if !allowedHandleKinds[f.Kind] || !f.Active || terminalStatuses[f.Status] {
			continue
		}
		id, ok := parseValidUUID(f.ID)
		if !ok {
			continue
		}
		tr.seq++
		copied := f
		copied.ID = id
		copied.Order = tr.seq
		tr.facts[factKey{kind: f.Kind, id: id}] = &copied
	}
	return tr
}

func (tr *fidelityTracker) upsert(kind, rawID, status, amount, businessDate string) {
	if !allowedHandleKinds[kind] {
		return
	}
	id, ok := parseValidUUID(rawID)
	if !ok {
		return
	}
	st := strings.ToLower(strings.TrimSpace(status))
	if st != "" && !isSafeStatus(st) {
		st = ""
	}
	key := factKey{kind: kind, id: id}
	if terminalStatuses[st] {
		tr.deactivate(kind, id)
		return
	}
	tr.seq++
	existing, exists := tr.facts[key]
	if !exists {
		if tr.reconcileOnly {
			return
		}
		existing = &compactFact{Kind: kind, ID: id}
		tr.facts[key] = existing
	}
	existing.Active = true
	existing.Order = tr.seq
	if st != "" {
		existing.Status = st
	}
	if amt, ok := cleanAmount(amount); ok {
		existing.Amount = amt
	}
	if d, ok := cleanBusinessDate(businessDate); ok {
		existing.BusinessDate = d
	}
}

func (tr *fidelityTracker) deactivate(kind, rawID string) {
	id, ok := parseValidUUID(rawID)
	if !ok {
		return
	}
	if kind != "" {
		if f, exists := tr.facts[factKey{kind: kind, id: id}]; exists {
			f.Active = false
			f.Amount = ""
		}
		return
	}
	for k, f := range tr.facts {
		if k.id == id {
			f.Active = false
			f.Amount = ""
		}
	}
}

func (tr *fidelityTracker) clearAmount(kind, rawID string) {
	id, ok := parseValidUUID(rawID)
	if !ok {
		return
	}
	if kind != "" {
		if f, exists := tr.facts[factKey{kind: kind, id: id}]; exists {
			f.Amount = ""
		}
		return
	}
	for k, f := range tr.facts {
		if k.id == id {
			f.Amount = ""
		}
	}
}

func (tr *fidelityTracker) activeFacts() []compactFact {
	var active []compactFact
	for _, f := range tr.facts {
		if f.Active {
			active = append(active, *f)
		}
	}
	// 超出上限时优先保留最近活跃的句柄，再按先后顺序稳定输出。
	sort.Slice(active, func(i, j int) bool {
		if active[i].Order != active[j].Order {
			return active[i].Order > active[j].Order
		}
		if active[i].Kind != active[j].Kind {
			return active[i].Kind < active[j].Kind
		}
		return active[i].ID < active[j].ID
	})
	if len(active) > maxFidelityHandles {
		active = active[:maxFidelityHandles]
	}
	sort.Slice(active, func(i, j int) bool {
		if active[i].Order != active[j].Order {
			return active[i].Order < active[j].Order
		}
		if active[i].Kind != active[j].Kind {
			return active[i].Kind < active[j].Kind
		}
		return active[i].ID < active[j].ID
	})
	return active
}

type recordedToolCall struct {
	name string
	args map[string]any
}

// buildCompactFidelity 按时间顺序从历史消息中提取并维护仍活跃的业务句柄，并结合保留段（kept）淘汰跨切点已取消/作废/合并/改价的旧值，强制去除顾客姓名与手机号。
func buildCompactFidelity(prevFacts []compactFact, older, kept []Message, customerNames []string) string {
	tr := newFidelityTracker(prevFacts)
	callsByID := map[string]recordedToolCall{}

	process := func(msgs []Message) {
		for _, m := range msgs {
			switch m.Role {
			case RoleAssistant:
				for _, call := range m.ToolCalls {
					var args map[string]any
					_ = json.Unmarshal([]byte(call.Arguments), &args)
					callsByID[call.ID] = recordedToolCall{name: call.Name, args: args}
				}
				applyTextStateUpdates(tr, m.Content)
			case RoleTool:
				if m.Failed {
					continue
				}
				call := callsByID[m.ToolCallID]
				applyToolResult(tr, call, m.Content)
			case RoleUser:
				applyTextStateUpdates(tr, m.Content)
			}
		}
	}
	process(older)
	if len(kept) > 0 && len(tr.facts) > 0 {
		// 仅对已在 older/prevFacts 里记录的句柄做状态同步与淘汰，不把保留段新出现的句柄重复抄进摘要。
		tr.reconcileOnly = true
		process(kept)
		tr.reconcileOnly = false
	}

	active := tr.activeFacts()
	if len(active) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString(fidelitySectionHeader)
	for _, f := range active {
		line := formatFidelityLine(f)
		if utf8.RuneCountInString(b.String())+1+utf8.RuneCountInString(line) > maxFidelityRunes {
			break
		}
		b.WriteByte('\n')
		b.WriteString(line)
	}
	block := b.String()
	if block == fidelitySectionHeader {
		return ""
	}
	return sanitizeSummaryPII(block, customerNames)
}

func formatFidelityLine(f compactFact) string {
	var parts []string
	if f.Status != "" {
		parts = append(parts, "状态: "+f.Status)
	}
	if f.Amount != "" {
		parts = append(parts, "金额: "+f.Amount)
	}
	if f.BusinessDate != "" {
		parts = append(parts, "日期: "+f.BusinessDate)
	}
	if len(parts) == 0 {
		return fmt.Sprintf("- %s: %s", f.Kind, f.ID)
	}
	return fmt.Sprintf("- %s: %s（%s）", f.Kind, f.ID, strings.Join(parts, "，"))
}

func applyToolResult(tr *fidelityTracker, call recordedToolCall, raw string) {
	// 1) 先处理明确作废/取消/拒绝/退卡/撤回类工具，把目标句柄标为失效。
	if inv, ok := invalidatingTools[call.name]; ok {
		for _, k := range inv.keys {
			for _, id := range stringSliceFromMap(call.args, k) {
				tr.deactivate(inv.kind, id)
			}
		}
	}
	// 2) 合并类工具：淘汰被并入的旧单/旧顾客。
	if call.name == "merge_orders" {
		keep := firstUUIDFromMap(call.args, "target_order_id", "keep_order_id")
		for _, k := range []string{"source_order_ids", "merged_order_ids", "order_ids"} {
			for _, id := range stringSliceFromMap(call.args, k) {
				if id != keep {
					tr.deactivate("order", id)
				}
			}
		}
		if keep != "" {
			tr.clearAmount("order", keep)
		}
	}
	if call.name == "merge_customers" {
		for _, k := range []string{"source_customer_id", "merge_customer_id"} {
			for _, id := range stringSliceFromMap(call.args, k) {
				tr.deactivate("customer", id)
			}
		}
	}
	// 3) 金额变更类工具：先清空对应实体旧金额，避免工具返回未带总额时继续沿用过时旧金额。
	if mut, ok := amountMutatingTools[call.name]; ok {
		for _, k := range mut.keys {
			for _, id := range stringSliceFromMap(call.args, k) {
				tr.clearAmount(mut.kind, id)
			}
		}
	}

	var parsed any
	if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
		applyTextStateUpdates(tr, raw)
		return
	}
	primaryKind := toolResultPrimaryKind[call.name]
	extractHandlesFromJSON(tr, parsed, primaryKind, 0)
	// 若是作废工具本身在结果里带回了原 ID（即使没有显式 status 字段），再次确保处于失效状态。
	if inv, ok := invalidatingTools[call.name]; ok {
		for _, k := range inv.keys {
			for _, id := range stringSliceFromMap(call.args, k) {
				tr.deactivate(inv.kind, id)
			}
		}
		if obj, ok := parsed.(map[string]any); ok {
			if id := firstUUIDFromMap(obj, append(slices.Clone(inv.keys), "id")...); id != "" {
				tr.deactivate(inv.kind, id)
			}
		}
	}
}

func extractHandlesFromJSON(tr *fidelityTracker, node any, hintKind string, depth int) {
	if depth > 6 {
		return
	}
	switch v := node.(type) {
	case map[string]any:
		status := stringField(v, "status")
		amount := bestAmountField(v)
		bdate := stringField(v, "business_date")

		// 当前对象自身带 id 且有明确实体种类时提取。
		if hintKind != "" {
			if id, ok := parseValidUUID(stringField(v, "id")); ok {
				tr.upsert(hintKind, id, status, amount, bdate)
			}
		}
		// 显式 *_id 字段（仅匹配白名单业务句柄键）。
		for key, kind := range handleFieldToKind {
			if id, ok := parseValidUUID(stringField(v, key)); ok {
				// 只有当该字段就是主实体标识或对象无嵌套主 id 时才附带本层金额/状态，避免把单据金额误挂到 customer_id 上。
				if kind == "customer" {
					tr.upsert(kind, id, "", "", "")
				} else if key == kind+"_id" && (hintKind == "" || hintKind == kind) {
					tr.upsert(kind, id, status, amount, bdate)
				} else {
					tr.upsert(kind, id, "", "", "")
				}
			}
		}
		// 若存在明确被合并/作废的 ID 列表，标记失效。
		for _, staleKey := range []string{"merged_order_ids", "voided_order_ids", "cancelled_order_ids", "canceled_order_ids"} {
			for _, id := range stringSliceFromMap(v, staleKey) {
				tr.deactivate("order", id)
			}
		}
		if mergedInto := stringField(v, "merged_into"); mergedInto != "" {
			if id, ok := parseValidUUID(stringField(v, "id")); ok {
				tr.deactivate(hintKind, id)
			}
		}
		// 递归检查嵌套子对象和列表。
		keys := make([]string, 0, len(v))
		for k := range v {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			child := v[k]
			childKind := nestedObjectToKind[k]
			if childKind == "" {
				switch k {
				case "orders":
					childKind = "order"
				case "appointments":
					childKind = "appointment"
				case "drafts":
					childKind = "draft"
				case "cards":
					childKind = "card"
				case "aftersales":
					childKind = "aftersale"
				case "debts":
					childKind = "debt"
				case "red_packets":
					childKind = "red_packet"
				case "collections":
					childKind = "collection"
				case "actions":
					childKind = "action"
				case "customers":
					childKind = "customer"
				}
			}
			extractHandlesFromJSON(tr, child, childKind, depth+1)
		}
	case []any:
		for _, item := range v {
			extractHandlesFromJSON(tr, item, hintKind, depth+1)
		}
	}
}

// applyTextStateUpdates 根据用户/草稿结果/助手文本中明确已发生的取消、撤单、拒绝、改价陈述，按子句淘汰已作废句柄或清空过时旧金额；
// 疑问句或假设条件句（如「问下如果取消 <uuid> 会扣手续费吗？」）不误杀活跃句柄。
func applyTextStateUpdates(tr *fidelityTracker, text string) {
	if text == "" || len(tr.facts) == 0 {
		return
	}
	clauses := strings.FieldsFunc(text, func(r rune) bool {
		switch r {
		case '。', '！', '？', '!', '?', '\n', '；', ';', '，', ',':
			return true
		}
		return false
	})
	for _, clause := range clauses {
		clause = strings.TrimSpace(clause)
		if clause == "" || containsAny(clause, textHypotheticalCues) {
			continue
		}
		hasCancel := containsAny(clause, textCancelCues)
		hasAmountChange := containsAny(clause, textAmountChangeCues)
		if !hasCancel && !hasAmountChange {
			continue
		}
		mentioned := fidelityUUIDPattern.FindAllString(clause, -1)
		if len(mentioned) > 0 {
			for _, raw := range mentioned {
				id, ok := parseValidUUID(raw)
				if !ok {
					continue
				}
				if hasCancel {
					tr.deactivate("", id)
				} else if hasAmountChange {
					tr.clearAmount("", id)
				}
			}
			continue
		}
		// 没有点名具体 UUID 但出现明确已发生改价/改金额语境时，清空所有活跃单据/草稿的缓存旧金额，防把旧金额硬补回摘要。
		if hasAmountChange {
			for _, f := range tr.facts {
				if f.Active && (f.Kind == "order" || f.Kind == "draft") {
					f.Amount = ""
				}
			}
		}
	}
}

// mergeSummaryWithFidelity 对模型摘要和代码句柄区统一执行 PII 脱敏与拼接；带句柄区时预留句柄预算以防截断切碎 UUID。
func mergeSummaryWithFidelity(summary, fidelity string, customerNames []string) string {
	cleanSummary := sanitizeSummaryPII(summary, customerNames)
	if fidelity == "" {
		return cleanSummary
	}
	cleanFidelity := sanitizeSummaryPII(fidelity, customerNames)
	sep := "\n\n"
	maxBlock := min(maxFidelityRunes, summaryMaxRunes-utf8.RuneCountInString(sep))
	cleanFidelity = trimFidelityByLines(cleanFidelity, maxBlock)
	if cleanFidelity == "" {
		return cleanSummary
	}
	fidelityRunes := utf8.RuneCountInString(cleanFidelity) + utf8.RuneCountInString(sep)
	proseBudget := summaryMaxRunes - fidelityRunes
	cleanSummary = truncateSummaryRunes(cleanSummary, proseBudget)
	if cleanSummary == "" {
		return cleanFidelity
	}
	return cleanSummary + sep + cleanFidelity
}

func trimFidelityByLines(block string, maxRunes int) string {
	if maxRunes <= 0 || block == "" {
		return ""
	}
	if utf8.RuneCountInString(block) <= maxRunes {
		return block
	}
	lines := strings.Split(block, "\n")
	var b strings.Builder
	for i, line := range lines {
		add := utf8.RuneCountInString(line)
		if i > 0 {
			add++
		}
		if utf8.RuneCountInString(b.String())+add > maxRunes {
			break
		}
		if i > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(line)
	}
	out := b.String()
	if out == fidelitySectionHeader {
		return ""
	}
	return out
}

// sanitizeSummaryPII 强制去掉手机号和已识别的顾客姓名/别名，确保压缩摘要与句柄区块绝不外泄顾客 PII。
func sanitizeSummaryPII(text string, customerNames []string) string {
	if text == "" {
		return ""
	}
	// 先清手机号（包括带空格、横线和全角数字的 11 位手机号）。
	out := privacy.ReplacePhones(text, "")
	// 按长度降序替换结构化数据里出现过的顾客姓名与别名，避免短别名先截断长全名。
	for _, name := range customerNames {
		if name != "" {
			out = strings.ReplaceAll(out, name, redactedCustomerPlaceholder)
		}
	}
	return strings.TrimSpace(out)
}

// collectCustomerNames 从历史与保留段工具调用及结果的结构化字段里收集顾客姓名和别名，仅用于摘要脱敏黑名单。
func collectCustomerNames(groups ...[]Message) []string {
	seen := map[string]bool{}
	var names []string
	add := func(raw string) {
		s := strings.TrimSpace(raw)
		// 单字过短易误伤普通中文词，与 alias 规则一致仅收集 >= 2 字的姓名或别名。
		if utf8.RuneCountInString(s) < 2 || seen[s] {
			return
		}
		seen[s] = true
		names = append(names, s)
	}
	var walk func(node any, inCustomer bool, depth int)
	walk = func(node any, inCustomer bool, depth int) {
		if depth > 6 {
			return
		}
		switch v := node.(type) {
		case map[string]any:
			for k, val := range v {
				lower := strings.ToLower(k)
				switch {
				case lower == "customer_name":
					if s, ok := val.(string); ok {
						add(s)
					}
				case inCustomer && (lower == "name" || lower == "text"):
					if s, ok := val.(string); ok {
						add(s)
					}
				case inCustomer && (lower == "alias" || lower == "aliases"):
					if s, ok := val.(string); ok {
						add(s)
					} else if arr, ok := val.([]any); ok {
						for _, item := range arr {
							if s, ok := item.(string); ok {
								add(s)
							}
						}
					}
				case lower == "customer" || lower == "customers" || lower == "new_customer":
					walk(val, true, depth+1)
				default:
					walk(val, false, depth+1)
				}
			}
		case []any:
			for _, item := range v {
				walk(item, inCustomer, depth+1)
			}
		}
	}
	for _, messages := range groups {
		for _, m := range messages {
			if m.Role == RoleTool {
				var parsed any
				if json.Unmarshal([]byte(m.Content), &parsed) == nil {
					walk(parsed, false, 0)
				}
			}
			for _, call := range m.ToolCalls {
				var parsed any
				if json.Unmarshal([]byte(call.Arguments), &parsed) == nil {
					inCust := strings.Contains(call.Name, "customer")
					walk(parsed, inCust, 0)
				}
			}
		}
	}
	sort.Slice(names, func(i, j int) bool {
		ri, rj := utf8.RuneCountInString(names[i]), utf8.RuneCountInString(names[j])
		if ri != rj {
			return ri > rj
		}
		return names[i] < names[j]
	})
	return names
}

func parseValidUUID(raw string) (string, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", false
	}
	u, err := uuid.Parse(s)
	if err != nil || u == uuid.Nil {
		return "", false
	}
	return u.String(), true
}

func isSafeStatus(s string) bool {
	return fidelityStatusPattern.MatchString(s)
}

func cleanAmount(raw string) (string, bool) {
	s := strings.TrimSpace(raw)
	if s == "" || !fidelityAmountPattern.MatchString(s) {
		return "", false
	}
	return s, true
}

func cleanBusinessDate(raw string) (string, bool) {
	s := strings.TrimSpace(raw)
	if !fidelityDatePattern.MatchString(s) {
		return "", false
	}
	return s, true
}

func stringField(m map[string]any, key string) string {
	v, ok := m[key]
	if !ok || v == nil {
		return ""
	}
	s, ok := v.(string)
	if !ok {
		return ""
	}
	return strings.TrimSpace(s)
}

func bestAmountField(m map[string]any) string {
	for _, key := range amountKeysByPriority {
		v, ok := m[key]
		if !ok || v == nil {
			continue
		}
		switch t := v.(type) {
		case string:
			if amt, ok := cleanAmount(t); ok {
				return amt
			}
		case float64:
			s := fmt.Sprintf("%.2f", t)
			if amt, ok := cleanAmount(s); ok {
				return amt
			}
		}
	}
	return ""
}

func stringSliceFromMap(m map[string]any, key string) []string {
	if m == nil {
		return nil
	}
	v, ok := m[key]
	if !ok || v == nil {
		return nil
	}
	switch t := v.(type) {
	case string:
		if id, ok := parseValidUUID(t); ok {
			return []string{id}
		}
	case []any:
		var out []string
		for _, item := range t {
			if s, ok := item.(string); ok {
				if id, ok := parseValidUUID(s); ok {
					out = append(out, id)
				}
			}
		}
		return out
	}
	return nil
}

func firstUUIDFromMap(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if ids := stringSliceFromMap(m, k); len(ids) > 0 {
			return ids[0]
		}
	}
	return ""
}

func containsAny(s string, needles []string) bool {
	for _, n := range needles {
		if strings.Contains(s, n) {
			return true
		}
	}
	return false
}

func truncateSummaryRunes(s string, maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}
	if utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	return string([]rune(s)[:maxRunes])
}
