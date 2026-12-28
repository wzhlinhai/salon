// Package aimemory 管理门店与员工 AI 的分层长期记忆：常驻文件（instructions.md、core.md、index.md、reported.md）、
// 笔记与进度（notes/、progress/）、主题页（topics/）、版本历史、BM25 召回与夜间三角色整理（ADR-0018）。
package aimemory

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/wzhlinhai/salon/backend/internal/aiconversations"
	"github.com/wzhlinhai/salon/backend/internal/db"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
)

// TxFunc 在本租户事务里执行数据库读写回调。
type TxFunc func(ctx context.Context, fn func(q *dbgen.Queries) error) error

// 记忆存储哨兵错误。运行和操作把这些错误映射成自己的响应，不把内部文字直接暴露给模型。
var (
	// ErrInvalidMemoryPath：AI 记忆的路径不在允许的几种里。
	ErrInvalidMemoryPath = errors.New("invalid memory path")
	// ErrMemoryTooLarge：AI 记忆文件超过 16384 字节。
	ErrMemoryTooLarge = errors.New("memory content exceeds 16384 bytes")
	// ErrMemoryLimit：一个收件箱的 AI 记忆文件已有 200 个。
	ErrMemoryLimit = errors.New("memory file limit reached")
)

func timestamp(t time.Time) pgtype.Timestamptz { return db.Timestamptz(t) }

func truncateRunes(text string, limit int) string {
	return aiconversations.TruncateRunes(text, limit)
}

func byteLen(text string) int { return len([]byte(text)) }

const (
	// MaxMemoryFileBytes 是一个 AI 记忆文件允许的最大字节数。
	MaxMemoryFileBytes = 16384
	// MaxMemoryFiles 是一个收件箱允许的记忆文件数。
	MaxMemoryFiles = 200
	// MaxCoreMemoryBytes 是常驻文件 core.md 的字节上限：它每次运行都全文加载，4KB 约一千多个 token，放几十条规则够用，
	// 又不会明显拖慢每次调用。夜间整理写完会超过它时，这一晚的提升全部不写。
	MaxCoreMemoryBytes = 4096
)

var memoryName = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

// 记忆文件的种类（notes/ 下三种、progress/ 下固定 progress）和来源。
const (
	// KindPreference 是员工偏好。
	KindPreference = "preference"
	// KindCorrection 是员工纠正过的做法。
	KindCorrection = "correction"
	// KindPractice 是门店做法。
	KindPractice = "practice"
	// KindProgress 是进行中的事，只在 progress/ 下。
	KindProgress = "progress"
	// SourceChat 是运行里模型用 memory_write 写的。
	SourceChat = "chat"
	// SourceManual 是人在后台写的。
	SourceManual = "manual"
	// SourceAuto 是自动写的：夜间整理写的主题页，和 #604 之前每轮自动提取写的笔记。
	SourceAuto = "auto"
)

// 记忆版本的动作和来源（迁移 00093）。
const (
	// ActionOverwrite 是覆盖：改前内容记成一个版本。
	ActionOverwrite = "overwrite"
	// ActionConsolidate 是整理改写或删掉的文件。
	ActionConsolidate = "consolidate"
	// ActionDelete 是删除。
	ActionDelete = "delete"
	// ActionRestore 是恢复：被恢复覆盖掉的内容记成一个版本。
	ActionRestore = "restore"
	// OriginAuto 是每轮自动提取（#604 取消，版本历史里还有这类旧记录）。
	OriginAuto = "auto"
	// OriginConsolidate 是整理。
	OriginConsolidate = "consolidate"
	// OriginTool 是模型用 memory_write、memory_delete。
	OriginTool = "tool"
	// OriginManual 是人在后台。
	OriginManual = "manual"
)

// MemoryChange 说明一次记忆改动是谁、为什么做的，写进版本历史：Origin 必填；EventID 是来源运行处理的收件箱事件，
// 整理、工具有（旧的自动提取也有），人工为空；ActorID 只有人工有；Action 为空时按改动推出（整理为 consolidate，其余删除为 delete、覆盖为 overwrite）。
type MemoryChange struct {
	Origin  string
	Action  string
	EventID *uuid.UUID
	ActorID *uuid.UUID
}

// MemoryMeta 是一份记忆文件的种类、来源和耐久度；instructions.md、core.md、index.md、reported.md 的 Kind 为空。
type MemoryMeta struct {
	Kind    string
	Source  string
	Durable bool
}

// MemoryFile 是 AI 记忆文件列表里的一项：路径、字节数、更新时间，加种类（没有则为空）、来源和是否永久。
type MemoryFile struct {
	Path      string    `json:"path"`
	Bytes     int       `json:"bytes"`
	UpdatedAt time.Time `json:"updated_at"`
	Kind      string    `json:"kind" doc:"preference 员工偏好、correction 员工纠正、practice 门店做法、progress 进行中的事；instructions.md、core.md、index.md、reported.md 为空"`
	Source    string    `json:"source" enum:"chat,manual,auto" doc:"chat 运行里模型写的、manual 人在后台写的、auto 自动提取写的"`
	Durable   bool      `json:"durable" doc:"true 永久；false 临时，整理时可以清掉"`
	Title     string    `json:"title" doc:"notes/、progress/ 和 topics/ 文件的标题（正文首行，去掉开头的 # 和空白，最多 60 字）；instructions.md、core.md、index.md、reported.md 为空"`
}

// coreMemoryPath 是夜间整理从主题页提升出来的常驻规则文件：每次运行加载，白天只读，只由夜间整理维护。
const coreMemoryPath = "core.md"

// AlwaysMemory 是每次运行都要加载的四个常驻文件；缺的文件按空字符串处理。
type AlwaysMemory struct {
	Instructions string
	Core         string
	Index        string
	Reported     string
}

// ReadMemory 读一个记忆文件；文件不存在时返回空字符串。
func ReadMemory(ctx context.Context, q *dbgen.Queries, inboxID uuid.UUID, path string) (string, error) {
	if !validMemoryPath(path) {
		return "", ErrInvalidMemoryPath
	}
	file, err := q.GetMemoryFile(ctx, dbgen.GetMemoryFileParams{InboxID: inboxID, Path: path})
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return file.Content, nil
}

// WriteMemory 写入或覆盖一个记忆文件；覆盖时先把改前的内容记成一个版本（index.md 除外）。写新文件前先锁住收件箱行再数，避免并发写超出 200 个。
// 调用方应在同一个租户事务里调用它。
func WriteMemory(ctx context.Context, q *dbgen.Queries, now time.Time, inboxID uuid.UUID, path, content string, meta MemoryMeta, by MemoryChange) error {
	if !validMemoryPath(path) {
		return ErrInvalidMemoryPath
	}
	if byteLen(content) > MaxMemoryFileBytes {
		return ErrMemoryTooLarge
	}
	inbox, err := q.LockInbox(ctx, inboxID)
	if err != nil {
		return err
	}
	old, err := q.GetMemoryFile(ctx, dbgen.GetMemoryFileParams{InboxID: inboxID, Path: path})
	if errors.Is(err, pgx.ErrNoRows) {
		count, err := q.CountMemoryFiles(ctx, inboxID)
		if err != nil {
			return err
		}
		if count >= MaxMemoryFiles {
			return ErrMemoryLimit
		}
		if by.Action == ActionRestore {
			err := q.InsertMemoryVersion(ctx, dbgen.InsertMemoryVersionParams{
				TenantID: inbox.TenantID, StoreID: inbox.StoreID, InboxID: inboxID, Path: path, Kind: nilIfEmpty(meta.Kind),
				Durable: meta.Durable, Existed: false, FileSource: meta.Source, Action: ActionRestore, Origin: by.Origin,
				EventID: by.EventID, ActorID: by.ActorID, CreatedAt: timestamp(now),
			})
			if err != nil {
				return err
			}
		}
	} else if err != nil {
		return err
	} else if old.Content != content || stringValue(old.Kind) != meta.Kind || old.Durable != meta.Durable || by.Action == ActionRestore {
		// 内容、种类、耐久度都没变的覆盖不记版本（恢复除外：它要留下谁恢复的）。
		if err := recordMemoryVersion(ctx, q, now, old, ActionOverwrite, by); err != nil {
			return err
		}
	}
	kind := nilIfEmpty(meta.Kind)
	_, err = q.UpsertMemoryFile(ctx, dbgen.UpsertMemoryFileParams{
		TenantID: inbox.TenantID, StoreID: inbox.StoreID, InboxID: inboxID,
		Path: path, Content: content, UpdatedAt: timestamp(now),
		Kind: kind, Source: meta.Source, Durable: meta.Durable, WrittenEventID: writtenEvent(by),
	})
	return err
}

// writtenEvent 是要记在文件上的「哪一轮写的」：只有运行里的记忆工具（和旧的自动提取）写的才记（夜间整理凭它找调用过程核对）；
// 人工、整理、恢复写的不记，它们不再被核对，整理改正过的笔记也就不会被反复核对。
func writtenEvent(by MemoryChange) *uuid.UUID {
	if by.Action == ActionRestore || (by.Origin != OriginAuto && by.Origin != OriginTool) {
		return nil
	}
	return by.EventID
}

// DeleteMemory 删除一个记忆文件，先锁住收件箱行再读，删前把内容记成一个版本（index.md 除外）；文件不存在不算错误。调用方应在同一个租户事务里调用它。
func DeleteMemory(ctx context.Context, q *dbgen.Queries, now time.Time, inboxID uuid.UUID, path string, by MemoryChange) error {
	if !validMemoryPath(path) {
		return ErrInvalidMemoryPath
	}
	if _, err := q.LockInbox(ctx, inboxID); err != nil {
		return err
	}
	old, err := q.GetMemoryFile(ctx, dbgen.GetMemoryFileParams{InboxID: inboxID, Path: path})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := recordMemoryVersion(ctx, q, now, old, ActionDelete, by); err != nil {
		return err
	}
	return q.DeleteMemoryFile(ctx, dbgen.DeleteMemoryFileParams{InboxID: inboxID, Path: path})
}

// recordMemoryVersion 把文件改前的完整内容记成一个版本；index.md 由系统维护，不记。
// 动作由 by.Action 定，没给时整理记 consolidate，其余用 fallback（覆盖或删除）。
func recordMemoryVersion(ctx context.Context, q *dbgen.Queries, now time.Time, old dbgen.AiMemoryFile, fallback string, by MemoryChange) error {
	if old.Path == "index.md" {
		return nil
	}
	action := by.Action
	switch {
	case action != "":
	case by.Origin == OriginConsolidate:
		action = ActionConsolidate
	default:
		action = fallback
	}
	return q.InsertMemoryVersion(ctx, dbgen.InsertMemoryVersionParams{
		TenantID: old.TenantID, StoreID: old.StoreID, InboxID: old.InboxID, Path: old.Path, Content: old.Content,
		Kind: old.Kind, Durable: old.Durable, Existed: true, FileSource: old.Source, Action: action, Origin: by.Origin,
		EventID: by.EventID, ActorID: by.ActorID, CreatedAt: timestamp(now),
	})
}

// ListMemory 列出一个收件箱的记忆文件，不带正文。
func ListMemory(ctx context.Context, q *dbgen.Queries, inboxID uuid.UUID) ([]MemoryFile, error) {
	rows, err := q.ListMemoryFiles(ctx, inboxID)
	if err != nil {
		return nil, err
	}
	files := make([]MemoryFile, 0, len(rows))
	for _, row := range rows {
		file := MemoryFile{
			Path: row.Path, Bytes: int(row.Bytes), UpdatedAt: row.UpdatedAt.Time,
			Kind: stringValue(row.Kind), Source: row.Source, Durable: row.Durable,
		}
		file.Title = memoryTitle(row.Path, row.FirstLine)
		files = append(files, file)
	}
	return files, nil
}

// memoryTitle 是文件列表里显示的标题：notes/、progress/ 和 topics/ 文件取正文首行，其他文件为空。
func memoryTitle(path, firstLine string) string {
	if strings.HasPrefix(path, "notes/") || strings.HasPrefix(path, "progress/") || isMemoryTopic(path) {
		return indexTitleRunes(firstLine, maxIndexLineRunes)
	}
	return ""
}

// LoadAlwaysMemory 加载 instructions.md、core.md、index.md、reported.md；缺的按空字符串处理。
func LoadAlwaysMemory(ctx context.Context, q *dbgen.Queries, inboxID uuid.UUID) (AlwaysMemory, error) {
	rows, err := q.ListAlwaysMemoryFiles(ctx, inboxID)
	if err != nil {
		return AlwaysMemory{}, err
	}
	var out AlwaysMemory
	for _, row := range rows {
		switch row.Path {
		case "instructions.md":
			out.Instructions = row.Content
		case coreMemoryPath:
			out.Core = row.Content
		case "index.md":
			out.Index = row.Content
		case "reported.md":
			out.Reported = row.Content
		}
	}
	return out, nil
}

func validMemoryPath(path string) bool {
	switch path {
	case "instructions.md", coreMemoryPath, "index.md", "reported.md":
		return true
	}
	for _, prefix := range []string{"notes/", "progress/", "topics/"} {
		rest, ok := strings.CutPrefix(path, prefix)
		if !ok || !strings.HasSuffix(rest, ".md") {
			continue
		}
		name := strings.TrimSuffix(rest, ".md")
		if memoryName.MatchString(name) {
			return true
		}
	}
	return false
}

func stringValue(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func nilIfEmpty(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}
