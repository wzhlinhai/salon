package storeai

import "github.com/wzhlinhai/salon/backend/internal/ai"

// RunKind 是一次后台运行的种类（#711）：门店运行、员工运行、汇总运行。运行上下文只带这一个值，
// 工具表、收尾工具、写判定、分类器、预算等都按它分支，不再用 storeRun + digest != nil 的组合推断。
type RunKind string

const (
	RunStore    RunKind = ai.RunKindStore
	RunEmployee RunKind = ai.RunKindStaff
	RunDigest   RunKind = ai.RunKindDigest
)
