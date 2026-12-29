package aimemory

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
)

// MemoryWriter 是门店 AI 记忆的写入方身份（#713）。
// 路径权限、内容检查、去顾客名、重建索引和记版本都由身份在 memoryPolicies 表里统一决定。
type MemoryWriter string

const (
	// WriterAITool 是对话或运行里的 AI 记忆工具（memory_write / memory_delete）。
	WriterAITool MemoryWriter = "ai_tool"
	// WriterNightly 是夜间整理批量任务（去顾客名、整批结束后统一重建索引）。
	WriterNightly MemoryWriter = "nightly"
	// WriterHuman 是后台人工编辑笔记（不去顾客名：人写的内容由人负责，不自动改写）。
	WriterHuman MemoryWriter = "human"
	// WriterRestore 是人工恢复历史版本（保持原样恢复，不去顾客名）。
	WriterRestore MemoryWriter = "restore"
	// WriterInstructions 是后台编辑门店/员工指令（只允许 instructions.md，不进索引）。
	WriterInstructions MemoryWriter = "instructions"
	// WriterScrub 是夜间隐私清理（只去顾客名和手机尾号，不重建索引由调用方统一重建）。
	WriterScrub MemoryWriter = "scrub"
)

// ErrMemoryPathDenied 表示该写入方身份无权操作这个路径。
var ErrMemoryPathDenied = errors.New("memory path denied for writer")

type memoryPolicy struct {
	allowPath  func(path string) bool
	scrubNames bool
	checkPhone bool
	reindex    bool
}

var memoryPolicies = map[MemoryWriter]memoryPolicy{
	WriterAITool: {
		allowPath:  isMemoryWritablePath,
		scrubNames: true,
		checkPhone: true,
		reindex:    true,
	},
	WriterNightly: {
		allowPath:  isMemoryWritablePath,
		scrubNames: true,
		checkPhone: true,
		reindex:    false, // 夜间整理在整批写入完成后统一调 reindexMemory 一次
	},
	WriterHuman: {
		allowPath:  isMemoryWritablePath,
		scrubNames: false, // 显式决策（#713）：人写的内容由人负责，不自动去顾客名
		checkPhone: true,
		reindex:    true,
	},
	WriterRestore: {
		allowPath:  isMemoryAnyManagedPath,
		scrubNames: false, // 显式决策（#713）：恢复历史版本保持原样，不自动去顾客名
		checkPhone: true,  // 旧版本里的手机号不能借恢复再回到 AI 的记忆里
		reindex:    true,
	},
	WriterInstructions: {
		allowPath:  func(path string) bool { return path == "instructions.md" },
		scrubNames: false, // 显式决策（#713）：门店/员工指令由人写，不去顾客名
		checkPhone: true,
		reindex:    false,
	},
	WriterScrub: {
		allowPath:  isMemoryWritablePath,
		scrubNames: true,
		checkPhone: false,
		reindex:    false, // 由调用方（夜间整理）在末尾统一 reindexMemory
	},
}

func isMemoryWritablePath(path string) bool {
	return path == coreMemoryPath || path == "reported.md" || isMemoryTopic(path) ||
		strings.HasPrefix(path, "notes/") || strings.HasPrefix(path, "progress/")
}

func isMemoryAnyManagedPath(path string) bool {
	return path == "instructions.md" || isMemoryWritablePath(path)
}

func isIndexedMemoryPath(path string) bool {
	return path != "reported.md" && path != coreMemoryPath && path != "instructions.md" && path != "index.md"
}

func policyFor(writer MemoryWriter) (memoryPolicy, error) {
	p, ok := memoryPolicies[writer]
	if !ok {
		return memoryPolicy{}, fmt.Errorf("unknown memory writer: %q", writer)
	}
	return p, nil
}

// CheckMemoryWrite 是纯预检（路径权限 + 内容检查），供夜间整理计划阶段与实际写入共用同一规则。
func CheckMemoryWrite(writer MemoryWriter, path, content string) error {
	policy, err := policyFor(writer)
	if err != nil {
		return err
	}
	if !policy.allowPath(path) {
		return ErrMemoryPathDenied
	}
	if policy.checkPhone {
		return checkMemoryContent(content)
	}
	return nil
}

// StoreWriteMemory 是门店 AI 记忆写入的唯一入口（#713）：
// 按 writer 身份统一执行路径权限校验、手机号/内容检查、去顾客名、落库记版本和索引维护。
func StoreWriteMemory(
	ctx context.Context,
	q *dbgen.Queries,
	now time.Time,
	storeID, inboxID uuid.UUID,
	writer MemoryWriter,
	path, content string,
	meta MemoryMeta,
	by MemoryChange,
) error {
	policy, err := policyFor(writer)
	if err != nil {
		return err
	}
	if !policy.allowPath(path) {
		return ErrMemoryPathDenied
	}
	if policy.checkPhone {
		if err := checkMemoryContent(content); err != nil {
			return err
		}
	}
	if policy.scrubNames {
		clean, err := scrubCustomers(ctx, q, storeID, content)
		if err != nil {
			return err
		}
		content = clean
	}
	if err := WriteMemory(ctx, q, now, inboxID, path, content, meta, by); err != nil {
		return err
	}
	if policy.reindex && isIndexedMemoryPath(path) {
		return reindexMemory(ctx, q, now, inboxID)
	}
	return nil
}

// StoreDeleteMemory 是门店 AI 记忆删除的唯一入口（#713）：
// 按 writer 身份校验路径权限、删除并记版本，必要时重建索引。
func StoreDeleteMemory(
	ctx context.Context,
	q *dbgen.Queries,
	now time.Time,
	inboxID uuid.UUID,
	writer MemoryWriter,
	path string,
	by MemoryChange,
) error {
	policy, err := policyFor(writer)
	if err != nil {
		return err
	}
	if !policy.allowPath(path) {
		return ErrMemoryPathDenied
	}
	if err := DeleteMemory(ctx, q, now, inboxID, path, by); err != nil {
		return err
	}
	if policy.reindex && isIndexedMemoryPath(path) {
		return reindexMemory(ctx, q, now, inboxID)
	}
	return nil
}

// reindexMemory 按 notes/、progress/、topics/ 下现有的文件重写 index.md：每个文件一行「路径 [种类] — 首行」，按路径排序；
// 一个文件都没有时删掉 index.md。调用方已锁住收件箱行。
func reindexMemory(ctx context.Context, q *dbgen.Queries, now time.Time, inboxID uuid.UUID) error {
	rows, err := q.ListMemoryIndexSources(ctx, inboxID)
	if err != nil {
		return err
	}
	if len(rows) == 0 {
		return DeleteMemory(ctx, q, now, inboxID, "index.md", MemoryChange{})
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].Path < rows[j].Path })
	var index strings.Builder
	for i, row := range rows {
		kind := stringValue(row.Kind)
		if isMemoryTopic(row.Path) {
			kind = "topic"
		}
		line := row.Path + " [" + kind + "] — " + indexTitle(row.FirstLine) + "\n"
		if index.Len()+byteLen(line) > MaxMemoryFileBytes-indexTailReserveBytes {
			fmt.Fprintf(&index, "（另有 %d 个文件未列出，用 memory_list 查看）\n", len(rows)-i)
			break
		}
		index.WriteString(line)
	}
	return WriteMemory(ctx, q, now, inboxID, "index.md", index.String(), MemoryMeta{Source: SourceChat, Durable: true}, MemoryChange{})
}
