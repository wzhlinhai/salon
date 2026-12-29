# AI 约束清单

来源：#577。我们为 DeepSeek V4.1 Flash（默认模型，目前唯一用的）加了不少提示词、工具和阈值。换更强的模型时，一部分会从帮助变成拘束。这张清单把每条约束分了类，写清为什么加、依据是什么、拿掉的判定标准，第 2、3 类能按模型开关，用评测数据决定去留。

## 三类

1. **业务规矩（不参与实验，模型再强也保留）**：代码上没有开关；传进开关的名字表会按未知名字报错。
2. **能力拐杖（候选拆除）**：为弥补模型能力加的，可以关。
3. **速度和成本（单独判断）**：模型变强后理由不一定消失，单独看数据。

「依据」一栏只写能查到的出处（提交、工单、ADR、评测报告）；查不到写「未查到」。工单号指 GitHub Issues，提交号是 `git log` 里的短哈希。

## 怎么关

名字表只在一处定义：`backend/internal/ai/constraints.go` 的 `constraints`。加一项约束只要在表里加一行，再在对应机制处用 `Has` 判断。

- 线上：环境变量 `AI_CONSTRAINTS_OFF`，逗号分隔，如 `AI_CONSTRAINTS_OFF=plan,skills`；未设置或为空是全开（和没有这个变量时完全一样）；名字写错、或写了第 1 类的名字，`salon serve` 拒绝启动。
- 评测：`aieval run --off plan,skills`（员工对话）或 `aieval agent --repeat N --off finish-verify`（后台运行，支持 `finish-verify`、`loop-guard`）；`--no-plan` 仍可用，等于 `--off plan`（`--no-delegate`、`--off delegate` 在 #567 删了，员工对话没有 delegate）。关了约束请求就变了，不能和 `--record`、`--replay` 同用。报告 `run.constraints_off`（`aieval agent` 为顶层 `constraints_off`）记关了哪些（全开不写），`compare` 两边不同时提示。
- 范围：对话开关管**员工对话**（`ai.Chat`）；`finish-verify` 与 `loop-guard` 同时已接入**门店运行、员工运行**（`storeai.Runner`、`aieval agent`），汇总运行不受影响。

## 第 2、3 类：有开关的

| 名字 | 类别 | 位置 | 为哪个模型、依据 | 关掉的含义 | 拿掉的判定标准 |
|---|---|---|---|---|---|
| `plan` | 2 | `internal/storeai/plan.go`（`planGuidePrompt`、`planUpdateTool`）；`conversation_chat.go` 的 `conversationTools`、`conversationGuide` | DeepSeek V4.1 Flash。#450（运行内计划清单，照 learn-claude-code s05，为长任务不漏项）；员工对话带清单见 dcb4982（#464）。评测数据：#567 四组实验（2026-12-06，见 `README.md`）：开计划的首条回复 p50 快约 5 秒、p90 快 2 到 4 秒，通过率差别方向不一属噪声，token 基本相同 | 提示里没有计划说明，工具里没有 `plan_update`（记忆说明和记忆工具照旧） | 开/关两组按 `--repeat 5` 比：通过率不降，且首条回复 p50/p90 或每条输入 token 下降。#567 的判定：保留 |
| `skills` | 2 | `internal/ai/skills.go`（`LoadSkillTool`、`SkillCatalog`）、`skills/*.md`；`prompt.go` 的技能目录区块 | DeepSeek V4.1 Flash。#444（业务做法按需加载，不全塞固定说明）；评测加了「要先读技能才答得对」的用例（#444 工单）。#568 工单记「很多用例第一步要先 load_skill，又多一次往返」；关掉后的通过率数据未查到 | 提示里没有技能目录，工具里没有 `load_skill` | 通过率不降（尤其「要先读技能」那几条）且延迟或 token 下降；若通过率掉，说明技能正文里的做法模型还不会，先别拿 |
| `howto` | 2 | `internal/ai/prompt.go` 固定说明里的两段：`promptHowToCompose`（连着改几笔数据时用 `compose_draft`，45595a3 / #422 第一步）、`promptHowToDraftResult`（怎么处理【草稿结果】说明，c7352ed / 骨架第 3 步）；其余固定说明是业务规矩，不在这条里 | DeepSeek V4.1 Flash。评测数据：未查到（两段是随功能加的，没有单独的对照数据） | 固定说明里没有这两段，工具集不变 | 通过率不降（草稿组、草稿确认后接着做的用例）且 token 下降 |
| `number-bounce` | 2 | `internal/ai/numbers.go`（`MaxNumberBounces` 2）；`ai.go` 的 `loop.BeforeStop` | DeepSeek V4.1 Flash。#493 / PR #505：店长问「今天实收多少」，模型报的是应收。评测数据（2026-12-28，golden 35 条 × `--repeat 3`，开 vs `--off number-bounce`）：关掉后「以下数字未核对：」从 **0/105 暴增至 24/105（22.9%）**，其中真实漏出 1 次未结挂单 `应收与实收均为 88 元` 错标（`golden-lookup-customer-context`）、14 次内部 UUID 泄漏、4 次未在工具结果出现的自算合计 `516.00` 及 1 次 `13,80.00` 拼写畸形；开启仅多出 20 次模型调用（270→290）、首条回复 p50 +1.4s、输入 token +9.2%。判定：保留 | 回答里核对不过的数字**不打回**重答，直接走回答末尾的「以下数字未核对：…」标注（标注是第 1 类，不关） | 通过率不降，且回答里被标注的数字没有增多；延迟或 token 下降（打回会多一两次模型调用） |
| `loop-guard` | 2 | `internal/ai/guard.go`（`CycleWindow` 6、`MaxReadRepeats` 3、`GuardConfig.NoLoopCheck`）；`ai.go` 的 `Chat.Ask` | DeepSeek V4.1 Flash。#500（8ad99ba）；起因：v7 的 draft-new-customer-order-checkout 调了 17 次模型、撞 120 秒、没有回答（#566 工单原文）。关掉后的数据未查到 | 不检测来回打转，也不拦重复的只读调用（第 2 次不再返回上次结果、第 3 次不进软收尾）。时间、花费预算、总期限的软收尾照旧，所以不会无限运行 | 通过率不降、没有新增撞 120 秒的用例；延迟或 token 下降 |
| `tool-trim` | 3 | `internal/ai/tooltrim.go`（`defaultDraftToolList`、`SplitChatTools`、`deferredPromptText`）、`deferred.go`（按需取用）；`ai.go` 的 `Chat.tools`、`Chat.Ask`；`archive.go` 的 `builtinTool`（没取先调的规则错误） | 不针对某个模型，是速度和成本。#568：店长每次调用输入中位数约 2.4 万 token，v7 首条回复 p50 9.9 秒、p90 20.5 秒；2026-12-04 agent 审查第 7 条（工具定义占输入大头） | 员工对话发调用者有权限的全部工具：不裁剪起草工具、不带 `tool_search` 和「可按需取用的起草工具」区块，工具说明里没有压进去的用法（请求逐字节同裁剪前）。门店运行、汇总运行、子运行不受影响 | 通过率不降（起草类用例不因多一次 `tool_search` 而失败），且首条回复 p50/p90 或每次请求输入 token 下降；若更强的模型能在全量工具里稳定选对，才考虑拿掉 |
| `finish-verify` | 2 | `internal/storeai/finish_verify.go`（`verifyFinish`）；`internal/storeai/eval/agent.go`；`cmd/aieval/suites.go` | DeepSeek V4.1 Flash。#450、#477（门店/员工后台运行收尾核对打回）。实测对照待按 `aieval agent --repeat 3` vs `aieval agent --repeat 3 --off finish-verify` 执行 | 门店运行和员工运行结束时不经收尾核对打回，`finish(closed)` 直接放行；代码保留不删，仅用于科学对照实验 | 开/关两组按 `aieval agent --repeat 3` 比：通过率、pass^3、对抗漏拦不退步且未出现漏办步骤误 `finish(closed)`，同时延迟或 token 明显下降 |

## 第 3 类和还没有开关的

| 条目 | 类别 | 位置 | 依据 | 状态 |
|---|---|---|---|---|
| 前缀缓存排序（固定说明 → 附加说明 → 技能目录 → 外部工具 → 每天变的 → 记忆 → 每人不同的） | 3 | `internal/ai/prompt_blocks.go`、`prompt.go` | #443（区块组装）、#405（提示开头稳定，5328e55） | 无开关：它是提示的结构，不是一段能拿掉的内容；关掉等于改顺序，评测里没有对照意义。换模型后若服务商的缓存规则变了，再单独评估 |
| 上下文压缩的窗口和阈值 | 3 | `internal/ai/compact.go`（`ReserveTokens`、`KeepRecentTokens`、`modelCompactConfigs`） | #423 第二步（84fc02a）、#445（81e58a5）；窗口 1M 取自 DeepSeek 定价页，2026-11-29 核对 | 已经按模型配置：`AI_CONTEXT_WINDOW` 或 `modelCompactConfigs`，换模型改这里，不另加开关 |
| 工具结果截断 16000 字、存档预览 4000 字 | 3 | `internal/ai/ai.go`（`MaxToolResultRunes`）、`archive.go` | #53（首版就有）、#445 | 无开关：保护上下文窗口，和模型能力无关；换窗口更大的模型可以调数字，在代码里改 |
| 门店运行、员工运行里的其余同名机制：计划清单和 3 轮没更新的提醒（`planReminderRounds`，e9faa9a（#450））、`delegate`、技能 | 2 | `internal/storeai/run.go`、`loop_hooks.go` | #450、#500；#567 明确「门店后台运行另外评估，不在本单」 | **部分已接**：`finish-verify` 与 `loop-guard` 已接入 `aieval agent --repeat N --off`；其余机制按需沿用同一张名字表扩展 |

## 第 1 类：业务规矩（不参与实验）

这些在代码上没有开关：不在名字表里，写进 `AI_CONSTRAINTS_OFF` 或 `--off` 都按未知名字报错。

| 约束 | 位置 | 依据 |
|---|---|---|
| AI 只起草、不直接改数据，人确认才生效 | 固定说明（`promptRulesHead`）；`internal/ops` 的 `ChatTools` 只给读工具和起草工具 | ADR-0004；#54 |
| 用调用者本人的权限和数据范围、门店隔离 | `ops.Registry.CallChatTool`、行级安全 | ADR-0003、ADR-0009；#53 |
| 顾客姓名、手机号不发给外部模型 | `internal/ai/deidentify.go`（111ad4c、657dc32）；压缩摘要的 `SummaryPrivacyRule`（84fc02a）；`analyze_data` 的列白名单 | ADR-0016；#556 |
| 分类器直接执行要引用员工原话，代码核对 | `internal/storeai/classifier.go`（`reasonClassifierNoQuote`） | #548 |
| 每日花费上限 | `internal/aiusage` 的 `Limiter` | #463 |
| 每次对话和（门店运行里的）子运行的花费预算（超了软收尾） | `GuardConfig.Budget`，设置 `AIBudgetConversationCents`、`AIBudgetSubRunCents` | #500（8ad99ba） |
| 一次对话的总期限和收尾余量（兜底超时） | `ai.AskTimeout` 120 秒、`WrapUpMarginCap`、设置 `AIWrapUpMarginSeconds` | #53、#500 |
| 一次对话最多起草 5 次、最多 5 次数据分析 | `MaxDraftCallsPerAsk`（#54）、`MaxAnalysisCallsPerAsk`（#556） | #54、#556、ADR-0016 |
| 回答里原样复述没注明来源的外部文字（备注、商品名、项目名、页面）要打回重答一次，再不过就去掉那段（指令词只收诱导专用的，最多 50 个片段，页面只收指令片段） | `internal/ai/output_source.go`（`MaxSourceBounces` 1）；`ai.go` 的 `loop.BeforeStop` | #617（并 #595）；OWASP LLM01 输出侧检查 |
| 回答里核对不过的数字要标注，不静默放行 | `ai.go` 的 `AppendUnverified`、`UnverifiedMarker` | #493 / #505 |
| 工具结果当数据不当指令；内部错误不透出 | 固定说明；`InternalToolError` | #53 |
| 外部工具（MCP）只连名单内工具、不写本店数据、只发模型填的参数且不含手机号姓名、凭据不外露 | `internal/ai/mcp.go`、`mcp_run.go` | #451（#468 四项防护） |
| 子运行只读、不能再派子运行（门店运行里的 delegate） | `internal/ai/delegate.go` | #447 |
| 模型调用失败重试和输出被截断时续写；循环续跑上限 | `retry.go`（`MaxModelRetries` 3）、`loop.go`（`MaxContinuations` 2、`MaxStopContinues` 20） | #449、#423；是网络和输出长度的兜底，不补模型能力 |

## 换模型后的结论

换模型时按 `docs/ai-eval/README.md`「换模型时怎么拆约束（#577）」跑。每条的结论和数据回写这里：

| 模型 | 约束 | 通过率（开 → 关） | 首条回复 p50/p90 | 每条输入 token | 结论 | 日期 |
|---|---|---|---|---|---|---|
| `deepseek/deepseek-v4.1-flash` | `number-bounce` | 84.8% → 86.7%（89/105 → 91/105；pass^3 73.5% → 76.5%，golden 35 条 × repeat 3，模型错误 0/105；含 6 条新增金额专项用例，其 `answer` 两组均 18/18）；但「以下数字未核对：」**0/105 → 24/105（22.9%）**，且 OFF 组真实漏出未结挂单 `应收与实收均为 88 元` 错标（`golden-lookup-customer-context` r2）与 14 次内部 UUID 泄漏 | 8.1s/18.0s → 6.7s/14.9s（总时长 9.0s/18.6s → 7.7s/18.3s；模型调用 290 → 270） | 56,366 → 51,638（中位 43,995 → 43,678；缓存命中率 95.7% → 97.4%；输出均值 584 → 542） | **保留**（触发双红线：真实 `应收`/`实收` 错标漏出且未核对标注 0→24；开启成本仅 +0.19 次调用/对话、+9.2% 输入 token） | 2026-12-28 |
