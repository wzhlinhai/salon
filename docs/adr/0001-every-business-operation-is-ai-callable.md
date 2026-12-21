---
status: partially implemented
---

# 每个业务操作都提供 AI 可调用的接口

本系统定位为 AI 原生：P0 的每个基础业务操作（开单、收款、扣卡、占位、售后、撤单、提成结算等，范围见 [ADR-0006](0006-p0-scope-is-mature-single-store-baseline.md)）都提供一个 AI 可以调用的接口，与人工操作走同一套业务规则和权限检查，AI 不另走后门。AI 通过这些接口能做什么，按角色划分：读取数据的接口按角色开放；修改数据的接口只生成草稿，由有权限的人确认后才生效；不改业务数据的接口可以直接执行（[ADR-0013](0013-ai-actions-tiered-by-what-they-change.md)，取代 ADR-0004）。具体的角色边界见 [ADR-0009](0009-roles-and-permissions.md)。

AI 接口与 AI 功能是两件事。AI 接口是供 AI 调用的业务能力，每个 P0 操作都要有；AI 功能是面向用户的 AI 体验（如"一句话开单"），按 ADR-0004 选定，建立在 AI 接口之上。

P0 从第一天起就要让这些接口在真实使用中跑通，因为从没被 AI 调用过的接口，几乎一定会留下设计缺陷。

## Considered Options

- **只留接口，AI 功能全部放到以后**：未被采纳。接口的参数、返回内容和权限检查有没有问题，只有真实调用才暴露出来，到时候再改代价更大。
- **传统系统做完后再加 AI 聊天入口**：未被采纳。这样做出来的只是"传统系统 + 聊天框"，AI 只能绕开业务规则，或者只能读数据，不构成差异化。
- **只为 ADR-0004 列出的 AI 功能提供接口**：未被采纳。AI 功能背后依赖的开单、改单、调整单、提成计算等基础操作，本身都要可被调用；只开放部分，AI 功能就会绕开没开放的规则。

## Consequences

- 每个 P0 业务操作在设计时都要给出 AI 能理解的参数、返回结果、权限要求；写操作还要给出草稿的内容和确认规则，不能只考虑页面表单。
- 权限检查必须放在业务接口层，而不是页面层，否则 AI 调用会绕过它。
- 同一个操作的接口定义（参数、返回、权限）只在代码里声明一次，HTTP 接口和 AI 工具定义都从它生成，避免两边漂移。
- 功能清单（`docs/feature-catalogue.md`）中每个 P0 行都应对应一个 AI 接口；新增 P0 操作时同步补充。

## 现状（2026-12）

核心原则（同一份 `ops.Operation` 声明生成 HTTP 接口和 AI 工具定义、统一权限检查）已落地，但“每个 P0 操作都开放给 AI”在实际代码中有明确例外。按 `go run ./cmd/salon openapi` 统计（共 285 个操作）：

- `draft`：104 个（AI 起草，确认后执行）
- `direct`：96 个（AI 直接执行，只读或低风险）
- `none`（`AINone`）：73 个（不向 AI 开放）
- `draft_control`：12 个（草稿控制类）

主要 `AINone` 例外包括：顾客小程序全部 9 个 `CustomerSelf` 操作（见 [ADR-0011](0011-customer-identity-in-mini-program.md)）、团购外部平台不可回滚操作（`verify_coupon`、`redeem_coupon`、`revoke_coupon`）、本人打卡（`clock_in`）、草稿确认与点选提交/撤回（`confirm_draft`、`undo_ai_action`）、本人 AI 会话与用量查询、售后审批/拒绝、数据导入提交/撤销、以及仅面向人工页面的组合/恢复操作（如 `close_and_seal_day`、`open_appointment_order`、`restore_order_item`、`set_*_aliases`）。具体以 `backend/internal/ops` 注册和 OpenAPI 的 `x-ai` 字段为准。
