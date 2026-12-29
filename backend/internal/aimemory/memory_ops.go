package aimemory

import (
	"context"
	"errors"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/inboxevent"
	"github.com/wzhlinhai/salon/backend/internal/ops"
)

// AI 记忆的两套范围：门店一套，员工本人一套。
const (
	// MemoryScopeStore 是门店收件箱的记忆，只有老板能看和改。
	MemoryScopeStore = "store"
	// MemoryScopeMe 是调用者本人员工收件箱的记忆，只有本人能看和改，老板也不行。
	MemoryScopeMe = "me"
)

// Register 声明人在后台读写 AI 记忆的五个操作（加上 RegisterMemoryVersions 的四个版本历史操作）；都不向 AI 开放。
func Register(r *ops.Registry) {
	RegisterMemoryVersions(r)
	ops.Register(r, ops.Operation[ListAIMemoryInput, AIMemoryFileList]{
		Name: "list_ai_memory", Summary: "列出一套 AI 记忆的文件：路径、字节数、更新时间", Kind: ops.Read,
		Permission: ops.LoggedIn, AI: ops.AINone, Handle: listAIMemory,
	})
	ops.Register(r, ops.Operation[GetAIMemoryFileInput, MemoryFileContent]{
		Name: "get_ai_memory_file", Summary: "读一套 AI 记忆里的一个文件", Kind: ops.Read,
		Permission: ops.LoggedIn, AI: ops.AINone, Handle: getAIMemoryFile,
	})
	ops.Register(r, ops.Operation[SetAIInstructionsInput, MemoryFileContent]{
		Name: "set_ai_instructions", Summary: "写一套 AI 记忆的 instructions.md（人定的规矩）；内容为空即删除", Kind: ops.Write,
		Permission: ops.LoggedIn, AI: ops.AINone, Handle: setAIInstructions,
	})
	ops.Register(r, ops.Operation[WriteAIMemoryNoteInput, MemoryFileContent]{
		Name: "write_ai_memory_note", Summary: "人写或改一套 AI 记忆里 notes/ 下的一份记忆（来源记为手动）", Kind: ops.Write,
		Permission: ops.LoggedIn, AI: ops.AINone, Handle: writeAIMemoryNote,
	})
	ops.Register(r, ops.Operation[DeleteAIMemoryFileInput, DeleteAIMemoryFileResult]{
		Name: "delete_ai_memory_file", Summary: "删除一套 AI 记忆里 notes/ 或 progress/ 下的一个文件（AI 记错的可以删）", Kind: ops.Write,
		Permission: ops.LoggedIn, AI: ops.AINone, Handle: deleteAIMemoryFile,
	})
}

// ListAIMemoryInput 选一套 AI 记忆。
type ListAIMemoryInput struct {
	Scope string `json:"scope" enum:"store,me" doc:"store 是门店的记忆（老板）；me 是本人的记忆"`
}

// AIMemoryFileList 是一套 AI 记忆的文件列表，按路径排序。
type AIMemoryFileList struct {
	Files []MemoryFile `json:"files"`
}

// GetAIMemoryFileInput 选一套 AI 记忆里的一个文件。
type GetAIMemoryFileInput struct {
	Scope string `json:"scope" enum:"store,me" doc:"store 是门店的记忆（老板）；me 是本人的记忆"`
	Path  string `json:"path" doc:"instructions.md、core.md、index.md、reported.md、notes/<名>.md、progress/<名>.md 或 topics/<名>.md"`
}

// SetAIInstructionsInput 是 instructions.md 的新内容。
type SetAIInstructionsInput struct {
	Scope   string `json:"scope" enum:"store,me" doc:"store 是门店的记忆（老板）；me 是本人的记忆"`
	Content string `json:"content" doc:"最多 16384 字节，不能含手机号；空内容表示删除这个文件"`
}

// WriteAIMemoryNoteInput 是人写的一份 notes/ 记忆。
type WriteAIMemoryNoteInput struct {
	Scope   string `json:"scope" enum:"store,me" doc:"store 是门店的记忆（老板）；me 是本人的记忆"`
	Path    string `json:"path" doc:"notes/<名>.md"`
	Kind    string `json:"kind" enum:"preference,correction,practice" doc:"preference 员工偏好、correction 员工纠正、practice 门店做法"`
	Durable bool   `json:"durable" doc:"true 永久；false 临时，整理时可以清掉"`
	Content string `json:"content" doc:"最多 16384 字节，不能含手机号"`
}

// DeleteAIMemoryFileInput 选要删的一个文件。
type DeleteAIMemoryFileInput struct {
	Scope string `json:"scope" enum:"store,me" doc:"store 是门店的记忆（老板）；me 是本人的记忆"`
	Path  string `json:"path" doc:"notes/<名>.md 或 progress/<名>.md"`
}

// DeleteAIMemoryFileResult 是被删的文件路径。
type DeleteAIMemoryFileResult struct {
	Path string `json:"path"`
}

// ResolveInbox 返回调用者在这个范围能读写的收件箱：门店范围要老板，本人范围就是本人的员工收件箱，
// 没有别的范围，所以谁也读不到别人的员工记忆；后台的 AI 运行记录（run_records.go）用同一条范围规则。create 为真时没有收件箱就建一个；读操作在只读事务里，
// 没有收件箱时返回 false，由调用方当作没有任何文件。
func ResolveInbox(ctx context.Context, env ops.Env, scope string, create bool) (uuid.UUID, bool, error) {
	var staffID *uuid.UUID
	switch scope {
	case MemoryScopeStore:
		if !env.Caller.Owner {
			return uuid.Nil, false, ops.ErrForbidden
		}
	case MemoryScopeMe:
		staffID = &env.Caller.StaffID
	default:
		// rule-untested: scope 的 enum 在调用前由请求格式校验，到不了这里
		return uuid.Nil, false, ops.Rule("范围只能是 store 或 me")
	}
	if create {
		inbox, err := inboxevent.EnsureInbox(ctx, env.Q, env.Caller.StoreID, staffID)
		return inbox.ID, true, err
	}
	var inbox dbgen.AiInbox
	var err error
	if staffID == nil {
		inbox, err = env.Q.GetStoreInbox(ctx, dbgen.GetStoreInboxParams{TenantID: env.Caller.TenantID, StoreID: env.Caller.StoreID})
	} else {
		inbox, err = env.Q.GetStaffInbox(ctx, dbgen.GetStaffInboxParams{TenantID: env.Caller.TenantID, StoreID: env.Caller.StoreID, StaffID: staffID})
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return uuid.Nil, false, nil
	}
	return inbox.ID, err == nil, err
}

func listAIMemory(ctx context.Context, env ops.Env, in *ListAIMemoryInput) (*AIMemoryFileList, error) {
	inboxID, ok, err := ResolveInbox(ctx, env, in.Scope, false)
	if err != nil {
		return nil, err
	}
	out := &AIMemoryFileList{Files: []MemoryFile{}}
	if !ok {
		return out, nil
	}
	if out.Files, err = ListMemory(ctx, env.Q, inboxID); err != nil {
		return nil, err
	}
	return out, nil
}

func getAIMemoryFile(ctx context.Context, env ops.Env, in *GetAIMemoryFileInput) (*MemoryFileContent, error) {
	inboxID, ok, err := ResolveInbox(ctx, env, in.Scope, false)
	if err != nil {
		return nil, err
	}
	if !ok {
		if !validMemoryPath(in.Path) {
			return nil, memoryRuleError(ErrInvalidMemoryPath)
		}
		return &MemoryFileContent{Path: in.Path}, nil
	}
	file, err := readMemoryFile(ctx, env.Q, inboxID, in.Path)
	if err != nil {
		return nil, memoryRuleError(err)
	}
	return &file, nil
}

func setAIInstructions(ctx context.Context, env ops.Env, in *SetAIInstructionsInput) (*MemoryFileContent, error) {
	inboxID, _, err := ResolveInbox(ctx, env, in.Scope, true)
	if err != nil {
		return nil, err
	}
	const path = "instructions.md"
	if strings.TrimSpace(in.Content) == "" {
		if err := StoreDeleteMemory(ctx, env.Q, env.Now, inboxID, WriterInstructions, path, manualChange(env)); err != nil {
			return nil, err
		}
		return &MemoryFileContent{Path: path}, nil
	}
	if err := StoreWriteMemory(ctx, env.Q, env.Now, env.Caller.StoreID, inboxID, WriterInstructions, path, in.Content, MemoryMeta{Source: SourceManual, Durable: true}, manualChange(env)); err != nil {
		return nil, memoryRuleError(err)
	}
	return &MemoryFileContent{Path: path, Exists: true, Content: in.Content}, nil
}

func deleteAIMemoryFile(ctx context.Context, env ops.Env, in *DeleteAIMemoryFileInput) (*DeleteAIMemoryFileResult, error) {
	inboxID, _, err := ResolveInbox(ctx, env, in.Scope, true)
	if err != nil {
		return nil, err
	}
	if err := checkDeletablePath(in.Path); err != nil {
		return nil, err
	}
	if err := deleteIndexed(ctx, env.Q, env.Now, inboxID, WriterHuman, in.Path, manualChange(env)); err != nil {
		return nil, err
	}
	return &DeleteAIMemoryFileResult{Path: in.Path}, nil
}

func writeAIMemoryNote(ctx context.Context, env ops.Env, in *WriteAIMemoryNoteInput) (*MemoryFileContent, error) {
	inboxID, _, err := ResolveInbox(ctx, env, in.Scope, true)
	if err != nil {
		return nil, err
	}
	if !strings.HasPrefix(in.Path, "notes/") {
		return nil, ops.Rule("人只能写 notes/ 下的记忆文件；instructions.md 用 set_ai_instructions，其余由系统或 AI 维护")
	}
	if !validMemoryPath(in.Path) {
		return nil, memoryRuleError(ErrInvalidMemoryPath)
	}
	meta, err := memoryMetaFor(in.Path, in.Kind, &in.Durable, SourceManual)
	if err != nil {
		return nil, err
	}
	if err := writeIndexed(ctx, env.Q, env.Now, env.Caller.StoreID, inboxID, WriterHuman, in.Path, in.Content, meta, manualChange(env)); err != nil {
		return nil, memoryRuleError(err)
	}
	return &MemoryFileContent{Path: in.Path, Exists: true, Content: in.Content, Kind: meta.Kind, Source: meta.Source, Durable: meta.Durable}, nil
}

// manualChange 是后台人工改记忆的来源：操作人是调用者本人。
func manualChange(env ops.Env) MemoryChange {
	return MemoryChange{Origin: OriginManual, ActorID: &env.Caller.StaffID}
}
