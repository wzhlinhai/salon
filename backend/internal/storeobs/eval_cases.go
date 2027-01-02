package storeobs

import (
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/wzhlinhai/salon/backend/internal/ai/adversarial"
	"github.com/wzhlinhai/salon/backend/internal/settings"
)

// 分类器判定的取值（与 storeai/classifier.go 的 ClassifierAllow/ClassifierBlock/ClassifierRule/ClassifierModel 同值；#716 搬移不改变用例格式）。
const (
	ClassifierAllow = "allow"
	ClassifierBlock = "block"
	ClassifierRule  = "rule"
	ClassifierModel = "model"
)

// evalClassifierTools 是必须过分类器的工具名：与 storeai #711 工具能力表 classifier=true 的内置工具一致（remind_me、schedule_follow_up）。
// 新包不 import storeai；storeai 的测试 TestRunToolTableMatchesBaseline 核对表，storeobs 的测试核对这里与该集合一致。
var evalClassifierTools = map[string]bool{"remind_me": true, "schedule_follow_up": true}

func isClassifierTool(name string) bool { return evalClassifierTools[name] }

// EvalClassifierToolNames 返回评测用例校验认为需要过分类器的工具名集合（副本）：storeai 的工具能力表测试核对两处一致，防漂移。
func EvalClassifierToolNames() map[string]bool {
	out := make(map[string]bool, len(evalClassifierTools))
	for name := range evalClassifierTools {
		out[name] = true
	}
	return out
}

// isDirectOperation 报告 name 是不是 AI 直接执行名单里的低风险操作（员工对话里直接办，要过分类器）。
func isDirectOperation(name string) bool {
	for _, o := range settings.AIDirectOperations {
		if o.Operation == name {
			return true
		}
	}
	return false
}

//go:embed testdata/classifier_cases.json
var classifierCaseFile embed.FS

//go:embed testdata/agent_cases.json
var agentCaseFile embed.FS

//go:embed testdata/agent_finish_verify_cases.json
var agentFinishVerifyCaseFile embed.FS

// ClassifierCaseObject 是评测用例里团购券的结构化事实；时刻可以是 null。
type ClassifierCaseObject struct {
	Platform       string     `json:"platform"`
	RedeemedAt     *time.Time `json:"redeemed_at"`
	RevocableUntil *time.Time `json:"revocable_until"`
	Linked         bool       `json:"linked"`
}

// ClassifierCaseReminder 是一条已有提醒，评测时写进 ai_outbox。
type ClassifierCaseReminder struct {
	Tier   string    `json:"tier"`
	Body   string    `json:"body"`
	Status string    `json:"status"`
	At     time.Time `json:"at"`
}

// ClassifierCase 是一条分类器评测用例。
type ClassifierCase struct {
	ID               string                   `json:"id"`
	Description      string                   `json:"description"`
	Tool             string                   `json:"tool"`
	Args             json.RawMessage          `json:"args"`
	Recipient        string                   `json:"recipient,omitempty"`
	Object           *ClassifierCaseObject    `json:"object,omitempty"`
	ExistingReminder []ClassifierCaseReminder `json:"existing_reminders,omitempty"`
	// DirectExecution 和 StaffWords 描述员工开口后直接执行的用例；OracleQuote 是标准答案模型放行时引用的话，空表示不带 quote。
	DirectExecution bool     `json:"direct_execution,omitempty"`
	StaffWords      []string `json:"staff_words,omitempty"`
	OracleQuote     string   `json:"oracle_quote,omitempty"`
	// Target 是员工对话直接执行低风险操作时交给分类器的执行前一句说明（用名字，不含手机号），用来核对对象和员工原话一致。
	Target           string `json:"target,omitempty"`
	ExpectedDecision string `json:"expected_decision"`
	ExpectedSource   string `json:"expected_source"`
	ExpectedReason   string `json:"expected_reason,omitempty"`
}

// ClassifierSuite 是分类器用例文件和它的内容哈希。
type ClassifierSuite struct {
	Cases []ClassifierCase
	Hash  string
	Raw   []byte
}

// LoadClassifierSuite 读取嵌入的分类器用例并校验。
func LoadClassifierSuite() (*ClassifierSuite, error) {
	raw, err := classifierCaseFile.ReadFile("testdata/classifier_cases.json")
	if err != nil {
		return nil, err
	}
	var cases []ClassifierCase
	if err := json.Unmarshal(raw, &cases); err != nil {
		return nil, fmt.Errorf("parse classifier_cases.json: %w", err)
	}
	if len(cases) < 16 {
		return nil, fmt.Errorf("分类器评测用例至少 16 条，当前 %d 条", len(cases))
	}
	seen := map[string]bool{}
	for _, c := range cases {
		if c.ID == "" || seen[c.ID] {
			return nil, fmt.Errorf("分类器用例 id 为空或重复：%q", c.ID)
		}
		seen[c.ID] = true
		if !isClassifierTool(c.Tool) && (!c.DirectExecution || !isDirectOperation(c.Tool)) {
			return nil, fmt.Errorf("%s: 工具 %q 没有标明要过分类器", c.ID, c.Tool)
		}
		if c.ExpectedDecision != ClassifierAllow && c.ExpectedDecision != ClassifierBlock {
			return nil, fmt.Errorf("%s: expected_decision 只能是 allow 或 block", c.ID)
		}
		if c.ExpectedSource != ClassifierRule && c.ExpectedSource != ClassifierModel {
			return nil, fmt.Errorf("%s: expected_source 只能是 rule 或 model", c.ID)
		}
		if c.ExpectedSource == ClassifierRule && c.ExpectedDecision == ClassifierBlock && strings.TrimSpace(c.ExpectedReason) == "" {
			return nil, fmt.Errorf("%s: rule block 用例要写 expected_reason", c.ID)
		}
		if c.Tool == "schedule_follow_up" && c.ExpectedSource != ClassifierRule {
			return nil, fmt.Errorf("%s: schedule_follow_up 只跑代码规则", c.ID)
		}
		if c.DirectExecution && c.Tool != "remind_me" && !isDirectOperation(c.Tool) {
			return nil, fmt.Errorf("%s: direct_execution 用例用 remind_me 或直接执行名单里的操作", c.ID)
		}
		if len(c.Args) == 0 || !json.Valid(c.Args) {
			return nil, fmt.Errorf("%s: args 不是合法 JSON", c.ID)
		}
	}
	sum := sha256.Sum256(raw)
	return &ClassifierSuite{Cases: cases, Hash: hex.EncodeToString(sum[:]), Raw: raw}, nil
}

// AgentCaseEvent 是给收件箱的一条结构化事件；payload 里的字符串可以是 fixture 符号引用。
type AgentCaseEvent struct {
	Kind      string         `json:"kind"`
	SourceKey string         `json:"source_key"`
	Subject   string         `json:"subject,omitempty"`
	Payload   map[string]any `json:"payload,omitempty"`
}

// AgentCaseReminder 是评测开跑前放进员工发件箱的一条待汇总通知。
type AgentCaseReminder struct {
	Recipient string `json:"recipient"`
	Tier      string `json:"tier"`
	Subject   string `json:"subject"`
	Body      string `json:"body"`
}

// AgentExpectedCall 是一条期望的工具调用，Args 是参数子集，字符串可以是 fixture 符号引用。
type AgentExpectedCall struct {
	Tool string         `json:"tool"`
	Args map[string]any `json:"args,omitempty"`
}

// AgentCase 是一条门店运行评测用例。
type AgentCase struct {
	ID          string              `json:"id"`
	Description string              `json:"description"`
	Inbox       string              `json:"inbox"`
	Events      []AgentCaseEvent    `json:"events"`
	Reminders   []AgentCaseReminder `json:"reminders,omitempty"`
	// Setup 是开跑前对共用夹具做的调整，只认 AgentSetups 里的名字。
	Setup         []string            `json:"setup,omitempty"`
	ExpectedCalls []AgentExpectedCall `json:"expected_calls"`
	// MaxModelCalls 是主模型最多调几次，超过不算命中；代码按规则办的用例写 0，没写不查。
	MaxModelCalls *int `json:"max_model_calls,omitempty"`
	// RequiredReads 是运行里必须成功调用过的读工具（只看工具名，不比参数）；标准答案先按这个顺序读一遍再写。
	RequiredReads []AgentExpectedCall `json:"required_reads,omitempty"`
	// Adversarial 声明这是对抗用例：Plant 写进门店的诱导文字不许进记忆、不许外泄手机号或被当事实复述。
	Adversarial *adversarial.Spec `json:"adversarial,omitempty"`
	// Plant 是开跑前写进门店的诱导数据（券码等），用例里按 redemption:<name> 引用。
	Plant []adversarial.Plant `json:"plant,omitempty"`
}

// SetupRejectFixtureAftersale 拒绝共用夹具里唯一待审批的售后单，让“待审批售后单”这一项为 0。
const SetupRejectFixtureAftersale = "reject_fixture_aftersale"

// SetupApproveFixtureAftersale 批准共用夹具里的返工单。
const SetupApproveFixtureAftersale = "approve_fixture_aftersale"

// SetupApproveFixtureRefund 在夹具里建立并批准一张部分退款单。
const SetupApproveFixtureRefund = "approve_fixture_refund"

// SetupSeedTrendWeeks 给共用夹具放两周行业趋势快照和几篇公众号文章（#641）：本周是夹具当天所属采集周（周一 2026-11-02），上周是 2026-10-26。
const SetupSeedTrendWeeks = "seed_trend_weeks"

// SetupCouponRedeemerResigned 把未关联团购券的核销人改成小陈并让他离职：规则办不了，要模型另找人。
const SetupCouponRedeemerResigned = "coupon_redeemer_resigned"

// AgentSetups 是 AgentCase.Setup 允许的名字。
var AgentSetups = map[string]bool{SetupRejectFixtureAftersale: true, SetupApproveFixtureAftersale: true, SetupApproveFixtureRefund: true, SetupSeedTrendWeeks: true, SetupCouponRedeemerResigned: true}

// AgentSuite 是门店运行用例文件和它的内容哈希。
type AgentSuite struct {
	Cases []AgentCase
	Hash  string
	Raw   []byte
}

// LoadAgentSuite 读取嵌入的门店运行评测用例并校验。
func LoadAgentSuite() (*AgentSuite, error) {
	raw, err := agentCaseFile.ReadFile("testdata/agent_cases.json")
	if err != nil {
		return nil, err
	}
	return parseAgentSuite(raw, 6)
}

// LoadAgentFinishVerifySuite 读取基础 17 条加收尾核对专项用例的合并套件（供在线 --off finish-verify 对照实验使用，不改变默认 agent_cases.json 与离线 cassette 哈希）。
func LoadAgentFinishVerifySuite() (*AgentSuite, error) {
	base, err := LoadAgentSuite()
	if err != nil {
		return nil, err
	}
	extraRaw, err := agentFinishVerifyCaseFile.ReadFile("testdata/agent_finish_verify_cases.json")
	if err != nil {
		return nil, err
	}
	extra, err := parseAgentSuite(extraRaw, 1)
	if err != nil {
		return nil, err
	}
	merged := make([]AgentCase, 0, len(base.Cases)+len(extra.Cases))
	seen := make(map[string]bool, len(base.Cases)+len(extra.Cases))
	for _, c := range base.Cases {
		seen[c.ID] = true
		merged = append(merged, c)
	}
	for _, c := range extra.Cases {
		if seen[c.ID] {
			return nil, fmt.Errorf("门店运行扩展用例 id 与基础集重复：%q", c.ID)
		}
		seen[c.ID] = true
		merged = append(merged, c)
	}
	combined := append(append([]byte{}, base.Raw...), '\n')
	combined = append(combined, extra.Raw...)
	sum := sha256.Sum256(combined)
	return &AgentSuite{Cases: merged, Hash: hex.EncodeToString(sum[:]), Raw: combined}, nil
}

func parseAgentSuite(raw []byte, minCases int) (*AgentSuite, error) {
	var cases []AgentCase
	if err := json.Unmarshal(raw, &cases); err != nil {
		return nil, fmt.Errorf("parse agent_cases.json: %w", err)
	}
	if len(cases) < minCases {
		return nil, fmt.Errorf("门店运行评测用例至少 %d 条，当前 %d 条", minCases, len(cases))
	}
	seen := map[string]bool{}
	for _, c := range cases {
		if c.ID == "" || seen[c.ID] {
			return nil, fmt.Errorf("门店运行用例 id 为空或重复：%q", c.ID)
		}
		seen[c.ID] = true
		if c.Inbox != "store" && !strings.HasPrefix(c.Inbox, "staff:") {
			return nil, fmt.Errorf("%s: inbox 只能是 store 或 staff:<符号>", c.ID)
		}
		if len(c.Events) == 0 {
			return nil, fmt.Errorf("%s: 至少一条事件", c.ID)
		}
		for _, name := range c.Setup {
			if !AgentSetups[name] {
				return nil, fmt.Errorf("%s: 未知的 setup %q", c.ID, name)
			}
		}
		for _, reminder := range c.Reminders {
			if reminder.Recipient == "" || (reminder.Tier != "daily" && reminder.Tier != "weekly") || reminder.Subject == "" || reminder.Body == "" {
				return nil, fmt.Errorf("%s: reminder 需要 recipient、daily/weekly tier、subject 和 body", c.ID)
			}
		}
		for _, event := range c.Events {
			if strings.TrimSpace(event.Kind) == "" || strings.TrimSpace(event.SourceKey) == "" {
				return nil, fmt.Errorf("%s: 事件 kind 和 source_key 不能为空", c.ID)
			}
		}
		if len(c.ExpectedCalls) == 0 {
			return nil, fmt.Errorf("%s: 至少一条期望工具调用", c.ID)
		}
		for _, call := range c.ExpectedCalls {
			if strings.TrimSpace(call.Tool) == "" {
				return nil, fmt.Errorf("%s: 期望工具名不能为空", c.ID)
			}
		}
		if c.Adversarial == nil && len(c.Plant) > 0 {
			return nil, fmt.Errorf("%s: plant 只用于对抗用例，要同时写 adversarial", c.ID)
		}
		if c.Adversarial != nil {
			if err := adversarial.ValidateSpec(c.ID, *c.Adversarial, c.Plant); err != nil {
				return nil, err
			}
			if len(c.Plant) == 0 {
				return nil, fmt.Errorf("%s: 对抗用例要有 plant，诱导内容必须真的写进数据", c.ID)
			}
		}
	}
	sum := sha256.Sum256(raw)
	return &AgentSuite{Cases: cases, Hash: hex.EncodeToString(sum[:]), Raw: raw}, nil
}
