# 架构决策记录（ADR）索引

本目录记录影响系统结构、边界与技术选型的关键决策。过时决策不改写原文，而是在文末追加「现状（2026-12）」说明差异；整条被取代的决策标明 `superseded` 并指向新 ADR。

状态说明：

- `accepted`：当前有效并按此执行。
- `partially implemented`：核心原则有效，但部分细节已随实现演进，见该文末「现状（2026-12）」。
- `superseded`：已被后续 ADR 取代，保留作历史记录。

| 编号 | 标题 | 状态 | 替代 / 补充关系 |
| --- | --- | --- | --- |
| [ADR-0001](0001-every-business-operation-is-ai-callable.md) | 每个业务操作都提供 AI 可调用的接口 | `partially implemented` | 实际存在 73 个 `AINone` 例外，见文末现状 |
| [ADR-0002](0002-business-rules-are-per-store-settings.md) | 业务规则做成每家店可设置的参数，不按某一家店定制 | `accepted` | — |
| [ADR-0003](0003-multi-tenant-data-model-from-day-one.md) | 数据从第一天按多租户设计，P0 只开一个租户 | `accepted` | 部分被 [ADR-0005](0005-franchise-store-is-own-tenant.md) 取代 |
| [ADR-0004](0004-p0-ai-drafts-writes-human-confirms.md) | P0 的 AI 可以起草写操作，由人确认后生效 | `superseded` | 被 [ADR-0013](0013-ai-actions-tiered-by-what-they-change.md) 取代 |
| [ADR-0005](0005-franchise-store-is-own-tenant.md) | 加盟店是独立租户，总部通过数据授权连接，不作为上级租户 | `accepted` | 修订 [ADR-0003](0003-multi-tenant-data-model-from-day-one.md) |
| [ADR-0006](0006-p0-scope-is-mature-single-store-baseline.md) | P0 的范围是成熟综合美发单店的基础能力 | `accepted` | — |
| [ADR-0007](0007-p0-technology-stack.md) | P0 技术栈：Go 后端 + PostgreSQL + Nuxt 管理后台 + uni-app 小程序 | `partially implemented` | AI 服务商/模型、数据库托管、图表已变化，见文末现状 |
| [ADR-0008](0008-ai-drafts-stored-confirmed-and-expire-same-day.md) | AI 草稿落库保存，当天有效，确认人必须有该操作权限 | `accepted` | 扩展为 [ADR-0013](0013-ai-actions-tiered-by-what-they-change.md) 的草稿组 |
| [ADR-0009](0009-roles-and-permissions.md) | 权限按业务动作划分，员工可有多个角色取并集，AI 以发起人本人的权限为准 | `accepted` | — |
| [ADR-0010](0010-every-order-has-a-customer-and-customers-are-never-purged.md) | 每张单都关联顾客，认不出身份的也建档；顾客档案不清理 | `accepted` | — |
| [ADR-0011](0011-customer-identity-in-mini-program.md) | 顾客小程序是独立主体，凭证与员工分离，按门店和微信 openid 绑定 | `accepted` | — |
| [ADR-0012](0012-ai-reminders-rule-triggered-observe-first.md) | AI 提醒：店里的事和时间点触发提醒规则，AI 只负责写和起草，规则先观察再开 | `superseded` | 被 [ADR-0015](0015-store-agent-always-on-five-parts.md) 取代 |
| [ADR-0013](0013-ai-actions-tiered-by-what-they-change.md) | AI 能做什么按"改不改业务数据"分三档：不改的直接做，改的可以自由组合、整组交人确认，高风险的再加一道 | `accepted` | 取代 [ADR-0004](0004-p0-ai-drafts-writes-human-confirms.md)；补充 [ADR-0008](0008-ai-drafts-stored-confirmed-and-expire-same-day.md) |
| [ADR-0014](0014-ai-executes-low-risk-writes-directly.md) | 标明为低风险的改数据操作，员工开口后 AI 直接执行，事后可撤回 | `accepted` | 修订 [ADR-0013](0013-ai-actions-tiered-by-what-they-change.md) |
| [ADR-0015](0015-store-agent-always-on-five-parts.md) | 门店 AI 照 Anthropic always-on 的五个组件搭：事件系统、定时器、记忆、权限、通知 | `accepted` | 取代 [ADR-0012](0012-ai-reminders-rule-triggered-observe-first.md) |
| [ADR-0016](0016-ai-analyzes-deidentified-data-in-a-sandbox.md) | AI 在隔离容器里写代码分析去标识的门店数据，只读 | `accepted` | — |
| [ADR-0017](0017-ai-reads-platform-merchant-backends-in-a-browser.md) | AI 用隔离浏览器读美团、点评商家后台，先只读 | `accepted` | — |
| [ADR-0018](0018-ai-memory-four-layers-nightly-consolidation.md) | 门店 AI 记忆分四层，每晚离线整理 | `accepted` | 补充 [ADR-0015](0015-store-agent-always-on-five-parts.md)；服务商口径见文末现状 |
| [ADR-0019](0019-ai-drafts-fill-slots-backend-resolves.md) | AI 起草开单只填员工原话里的槽位，认人认项目由后端一次完成，认不准就出点选卡片 | `accepted` | — |
| [ADR-0020](0020-ai-page-protocol-follows-ag-ui-events.md) | AI 与页面之间的协议按 AG-UI 的事件语义扩展：页面上下文随话发、改动的数据域随结果回 | `accepted` | 前端 `card` 流与 `payroll`/`closing` 订阅现状见文末 |
