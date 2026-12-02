// Package aiusage 记录每次模型调用的用量，并按营业日汇总（工单 #405）。
package aiusage

import (
	"context"
	"log/slog"
	"unicode/utf8"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/db"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
)

// maxErrorRunes 与表的 CHECK 一致：失败原因最多 200 字。
const maxErrorRunes = 200

// Tx 在一个租户事务里执行 fn；门店 AI 运行里的 in.Tx 和 db.InTenant 都符合它。
type Tx func(ctx context.Context, fn func(q *dbgen.Queries) error) error

// Insert 写一行模型调用记录；用量里为负的项当作未知，缓存命中不超过输入。
func Insert(ctx context.Context, q *dbgen.Queries, call ai.ModelCall) error {
	var input, cached, output *int64
	if call.Usage != nil {
		input, cached, output = nonNegative(call.Usage.InputTokens), nonNegative(call.Usage.CachedInputTokens), nonNegative(call.Usage.OutputTokens)
		if input != nil && cached != nil && *cached > *input {
			value := *input
			cached = &value
		}
	}
	model := call.Model
	if model == "" {
		model = ai.UnknownModelName
	}
	var failure *string
	if call.Error != "" {
		text := call.Error
		if utf8.RuneCountInString(text) > maxErrorRunes {
			text = string([]rune(text)[:maxErrorRunes])
		}
		failure = &text
	}
	return q.InsertAIModelCall(ctx, dbgen.InsertAIModelCallParams{
		TenantID: call.TenantID, StoreID: call.StoreID,
		CalledAt: pgtype.Timestamptz{Time: call.CalledAt, Valid: true},
		Model:    model, RunKind: call.RunKind, InboxID: call.InboxID, SessionID: call.SessionID, SubrunID: call.SubRunID,
		InputTokens: input, CachedInputTokens: cached, OutputTokens: output,
		LatencyMs: int32(min(call.Latency.Milliseconds(), 1<<31-1)), Ok: call.OK, Error: failure,
	})
}

func nonNegative(value *int64) *int64 {
	if value == nil || *value < 0 {
		return nil
	}
	return value
}

// TxRecorder 返回用 tx 开短事务写记录的记录器；写失败只记日志，不影响业务。tx 为 nil 时返回 nil（不记录）。
func TxRecorder(tx Tx, logger *slog.Logger) ai.CallRecorder {
	if logger == nil {
		logger = slog.Default()
	}
	if tx == nil {
		return nil
	}
	return func(ctx context.Context, call ai.ModelCall) {
		if err := tx(ctx, func(q *dbgen.Queries) error { return Insert(ctx, q, call) }); err != nil {
			logger.Error("ai usage: record model call failed", "err", err, "run_kind", call.RunKind, "store_id", call.StoreID)
		}
	}
}

// PoolRecorder 返回按调用的租户用 db.InTenant 写记录的记录器。
func PoolRecorder(pool *pgxpool.Pool, logger *slog.Logger) ai.CallRecorder {
	return func(ctx context.Context, call ai.ModelCall) {
		TxRecorder(func(ctx context.Context, fn func(q *dbgen.Queries) error) error {
			return db.InTenant(ctx, pool, call.TenantID, fn)
		}, logger)(ctx, call)
	}
}
