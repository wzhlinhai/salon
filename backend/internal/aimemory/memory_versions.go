package aimemory

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/ops"
)

// MaxMemoryVersionsListed 是一次最多列出的一个文件的版本数（新到旧）。
const MaxMemoryVersionsListed = 100

// MaxDeletedMemoryFilesListed 是一次最多列出的已删除文件数（最近动过的在前）。
const MaxDeletedMemoryFilesListed = 200

// RegisterMemoryVersions 声明人看 AI 记忆版本历史和恢复的四个操作；都不向 AI 开放。范围规则和 AI 记忆的操作相同（memoryInbox）。
func RegisterMemoryVersions(r *ops.Registry) {
	ops.Register(r, ops.Operation[ListAIMemoryVersionsInput, AIMemoryVersionList]{
		Name: "list_ai_memory_versions", Summary: "列出一个 AI 记忆文件的版本历史（新到旧，不带内容）；文件已删除也能列", Kind: ops.Read,
		Permission: ops.LoggedIn, AI: ops.AINone, Handle: listAIMemoryVersions,
	})
	ops.Register(r, ops.Operation[GetAIMemoryVersionInput, AIMemoryVersionContent]{
		Name: "get_ai_memory_version", Summary: "读一个 AI 记忆版本的完整内容", Kind: ops.Read,
		Permission: ops.LoggedIn, AI: ops.AINone, Handle: getAIMemoryVersion,
	})
	ops.Register(r, ops.Operation[ListDeletedAIMemoryFilesInput, DeletedAIMemoryFileList]{
		Name: "list_deleted_ai_memory_files", Summary: "列出一套 AI 记忆里已被删除（或被整理掉）、但还留着版本历史的文件", Kind: ops.Read,
		Permission: ops.LoggedIn, AI: ops.AINone, Handle: listDeletedAIMemoryFiles,
	})
	ops.Register(r, ops.Operation[RestoreAIMemoryVersionInput, MemoryFileContent]{
		Name: "restore_ai_memory_version", Summary: "把一个 AI 记忆文件恢复到某个版本的内容；覆盖掉的当前内容另记一个版本", Kind: ops.Write,
		Permission: ops.LoggedIn, AI: ops.AINone, Handle: restoreAIMemoryVersion,
	})
}

// ListAIMemoryVersionsInput 选一套 AI 记忆里的一个文件。
type ListAIMemoryVersionsInput struct {
	Scope string `json:"scope" enum:"store,me" doc:"store 是门店的记忆（老板）；me 是本人的记忆"`
	Path  string `json:"path" doc:"instructions.md、core.md、reported.md、notes/<名>.md、progress/<名>.md 或 topics/<名>.md；index.md 由系统维护，没有版本"`
}

// AIMemoryVersion 是一个记忆版本：改前的内容被哪次改动换掉了。内容另用 get_ai_memory_version 取，列表里没有。
type AIMemoryVersion struct {
	ID         uuid.UUID  `json:"id"`
	Path       string     `json:"path"`
	CreatedAt  time.Time  `json:"created_at" doc:"这次改动发生的时间"`
	Action     string     `json:"action" enum:"overwrite,consolidate,delete,restore" doc:"overwrite 覆盖、consolidate 整理、delete 删除、restore 恢复；内容是被这次改动换掉或删掉的旧内容"`
	Origin     string     `json:"origin" enum:"auto,consolidate,tool,manual" doc:"auto 自动提取、consolidate 整理、tool 模型用记忆工具写或删、manual 人在后台"`
	EventID    *uuid.UUID `json:"event_id" doc:"来源运行处理的收件箱事件编号；人工改动为空"`
	ActorID    *uuid.UUID `json:"actor_id" doc:"人工改动的操作人；其余为空"`
	ActorName  string     `json:"actor_name" doc:"操作人姓名；没有时为空"`
	Bytes      int        `json:"bytes" doc:"旧内容的字节数"`
	Kind       string     `json:"kind" doc:"旧文件的种类；instructions.md、reported.md 为空"`
	Durable    bool       `json:"durable"`
	Existed    bool       `json:"existed" doc:"这次改动之前文件是否存在；false 只出现在恢复已删除文件的版本上（没有旧内容，不能再恢复成它）"`
	FileSource string     `json:"file_source" enum:"chat,manual,auto" doc:"旧文件的来源"`
}

// AIMemoryVersionList 是一个文件的版本历史，新到旧，最多 100 个。
type AIMemoryVersionList struct {
	Versions []AIMemoryVersion `json:"versions"`
}

// GetAIMemoryVersionInput 选一个版本。
type GetAIMemoryVersionInput struct {
	Scope string    `json:"scope" enum:"store,me" doc:"store 是门店的记忆（老板）；me 是本人的记忆"`
	ID    uuid.UUID `json:"id" doc:"版本编号，取自 list_ai_memory_versions"`
}

// AIMemoryVersionContent 是一个版本加它记下的旧内容。
type AIMemoryVersionContent struct {
	AIMemoryVersion
	Content string `json:"content" doc:"被这次改动换掉或删掉的旧内容"`
}

// ListDeletedAIMemoryFilesInput 选一套 AI 记忆。
type ListDeletedAIMemoryFilesInput struct {
	Scope string `json:"scope" enum:"store,me" doc:"store 是门店的记忆（老板）；me 是本人的记忆"`
}

// DeletedAIMemoryFile 是一个现在不存在、但有版本历史的文件。
type DeletedAIMemoryFile struct {
	Path          string    `json:"path"`
	LastChangedAt time.Time `json:"last_changed_at" doc:"最近一次改动（删除或整理掉）的时间"`
	LastAction    string    `json:"last_action" enum:"overwrite,consolidate,delete,restore" doc:"最近一次改动的动作"`
	Title         string    `json:"title" doc:"notes/ 和 progress/ 文件的标题：取最近一个文件存在的版本的正文首行，去掉开头的 # 和空白，最多 60 字；其他文件为空"`
}

// DeletedAIMemoryFileList 是已删除的文件，最近动过的在前，最多 200 个。
type DeletedAIMemoryFileList struct {
	Files []DeletedAIMemoryFile `json:"files"`
}

// RestoreAIMemoryVersionInput 选要恢复到的版本。
type RestoreAIMemoryVersionInput struct {
	Scope string    `json:"scope" enum:"store,me" doc:"store 是门店的记忆（老板）；me 是本人的记忆"`
	ID    uuid.UUID `json:"id" doc:"版本编号；文件会变回这个版本记下的内容、种类和耐久度"`
}

func newAIMemoryVersion(id uuid.UUID, path string, createdAt time.Time, kind *string, durable, existed bool, fileSource, action, origin string, eventID, actorID *uuid.UUID, actorName *string, bytes int) AIMemoryVersion {
	return AIMemoryVersion{
		ID: id, Path: path, CreatedAt: createdAt, Action: action, Origin: origin, EventID: eventID, ActorID: actorID,
		ActorName: stringValue(actorName), Bytes: bytes, Kind: stringValue(kind), Durable: durable, Existed: existed, FileSource: fileSource,
	}
}

func listAIMemoryVersions(ctx context.Context, env ops.Env, in *ListAIMemoryVersionsInput) (*AIMemoryVersionList, error) {
	inboxID, ok, err := ResolveInbox(ctx, env, in.Scope, false)
	if err != nil {
		return nil, err
	}
	if !validMemoryPath(in.Path) {
		return nil, memoryRuleError(ErrInvalidMemoryPath)
	}
	out := &AIMemoryVersionList{Versions: []AIMemoryVersion{}}
	if !ok {
		return out, nil
	}
	rows, err := env.Q.ListMemoryVersions(ctx, dbgen.ListMemoryVersionsParams{InboxID: inboxID, Path: in.Path, RowLimit: MaxMemoryVersionsListed})
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		out.Versions = append(out.Versions, newAIMemoryVersion(row.ID, row.Path, row.CreatedAt.Time, row.Kind, row.Durable, row.Existed, row.FileSource, row.Action, row.Origin, row.EventID, row.ActorID, row.ActorName, int(row.Bytes)))
	}
	return out, nil
}

// memoryVersionInScope 取这个范围里的一个版本；没有收件箱或编号不属于这个收件箱（别人的、门店的、不存在的）一律 ErrNotFound。
func memoryVersionInScope(ctx context.Context, env ops.Env, scope string, id uuid.UUID) (dbgen.GetMemoryVersionRow, uuid.UUID, error) {
	inboxID, ok, err := ResolveInbox(ctx, env, scope, false)
	if err != nil {
		return dbgen.GetMemoryVersionRow{}, uuid.Nil, err
	}
	if !ok {
		return dbgen.GetMemoryVersionRow{}, uuid.Nil, ops.ErrNotFound
	}
	row, err := env.Q.GetMemoryVersion(ctx, dbgen.GetMemoryVersionParams{InboxID: inboxID, ID: id})
	if errors.Is(err, pgx.ErrNoRows) {
		return dbgen.GetMemoryVersionRow{}, uuid.Nil, ops.ErrNotFound
	}
	return row, inboxID, err
}

func getAIMemoryVersion(ctx context.Context, env ops.Env, in *GetAIMemoryVersionInput) (*AIMemoryVersionContent, error) {
	row, _, err := memoryVersionInScope(ctx, env, in.Scope, in.ID)
	if err != nil {
		return nil, err
	}
	return &AIMemoryVersionContent{
		AIMemoryVersion: newAIMemoryVersion(row.ID, row.Path, row.CreatedAt.Time, row.Kind, row.Durable, row.Existed, row.FileSource, row.Action, row.Origin, row.EventID, row.ActorID, row.ActorName, int(row.Bytes)),
		Content:         row.Content,
	}, nil
}

func listDeletedAIMemoryFiles(ctx context.Context, env ops.Env, in *ListDeletedAIMemoryFilesInput) (*DeletedAIMemoryFileList, error) {
	inboxID, ok, err := ResolveInbox(ctx, env, in.Scope, false)
	if err != nil {
		return nil, err
	}
	out := &DeletedAIMemoryFileList{Files: []DeletedAIMemoryFile{}}
	if !ok {
		return out, nil
	}
	rows, err := env.Q.ListDeletedMemoryFiles(ctx, dbgen.ListDeletedMemoryFilesParams{InboxID: inboxID, RowLimit: MaxDeletedMemoryFilesListed})
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		out.Files = append(out.Files, DeletedAIMemoryFile{Path: row.Path, LastChangedAt: row.LastChangedAt.Time, LastAction: row.LastAction, Title: memoryTitle(row.Path, row.FirstLine)})
	}
	return out, nil
}

// restoreMemoryVersionRow 把某条版本快照写回记忆文件；reindex=true 时同步重建检索索引。
// restoreAIMemoryVersion（人工单文件恢复）和 RestoreMergedNotes（误合并整组恢复）共用这一底层原语。
func restoreMemoryVersionRow(ctx context.Context, q *dbgen.Queries, now time.Time, storeID, inboxID uuid.UUID, row dbgen.GetMemoryVersionRow, source string, actorID *uuid.UUID, reindex bool) (MemoryMeta, error) {
	meta := MemoryMeta{Kind: stringValue(row.Kind), Source: source, Durable: row.Durable}
	by := MemoryChange{Origin: OriginManual, Action: ActionRestore, ActorID: actorID}
	if reindex {
		if err := writeIndexed(ctx, q, now, storeID, inboxID, WriterRestore, row.Path, row.Content, meta, by); err != nil {
			return MemoryMeta{}, err
		}
		return meta, nil
	}
	if err := StoreWriteMemory(ctx, q, now, storeID, inboxID, WriterRestore, row.Path, row.Content, meta, by); err != nil {
		return MemoryMeta{}, err
	}
	return meta, nil
}

// restoreAIMemoryVersion 把文件写回版本记下的内容、种类和耐久度，来源记为手动（所以整理不再动它），主题页和 core.md 保留原来源以便后续继续整理；
// 文件还在时，被覆盖掉的当前内容另记一个 restore 版本；文件已删除时没有当前内容，记一个 existed=false、内容为空的 restore 版本，只说明谁在何时恢复了它。
func restoreAIMemoryVersion(ctx context.Context, env ops.Env, in *RestoreAIMemoryVersionInput) (*MemoryFileContent, error) {
	row, inboxID, err := memoryVersionInScope(ctx, env, in.Scope, in.ID)
	if err != nil {
		return nil, err
	}
	if !row.Existed {
		return nil, ops.Rule("这一版之前文件还不存在，不能恢复成它；选更早的版本")
	}
	source := SourceManual
	if isMemoryTopic(row.Path) || row.Path == coreMemoryPath {
		source = row.FileSource
	}
	meta, err := restoreMemoryVersionRow(ctx, env.Q, env.Now, env.Caller.StoreID, inboxID, row, source, &env.Caller.StaffID, true)
	if err != nil {
		return nil, memoryRuleError(err)
	}
	return &MemoryFileContent{Path: row.Path, Exists: true, Content: row.Content, Kind: meta.Kind, Source: meta.Source, Durable: meta.Durable}, nil
}
