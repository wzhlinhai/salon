// Package airetention 按保留期分批清理 AI 运行表，独立于收件箱事件和 AI_AGENT 开关。
package airetention

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/wzhlinhai/salon/backend/internal/aiconversations"
	"github.com/wzhlinhai/salon/backend/internal/db"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
)

const (
	// DefaultChatTraceRetention 是员工对话每一轮调用过程（ai_chat_traces）的默认保留期（全仓唯一声明）。
	DefaultChatTraceRetention       = 7 * 24 * time.Hour
	defaultSessionRetention         = 30 * 24 * time.Hour
	defaultInboxEventRetention      = 30 * 24 * time.Hour
	defaultOutboxRetention          = 30 * 24 * time.Hour
	defaultClassifierCheckRetention = 30 * 24 * time.Hour
	defaultModelCallRetention       = 90 * 24 * time.Hour
	defaultToolCallRetention        = 90 * 24 * time.Hour
	defaultMemoryVersionsKeep       = 20
	defaultBatchSize                = 500
	defaultInterval                 = time.Hour
)

// Config 是各类 AI 运行表的保留期与批删参数。
type Config struct {
	ChatTraces       time.Duration
	Sessions         time.Duration
	InboxEvents      time.Duration
	Outbox           time.Duration
	ClassifierChecks time.Duration
	ModelCalls       time.Duration
	ToolCalls        time.Duration
	MemoryVersions   int
	BatchSize        int32
	Interval         time.Duration
}

// DefaultConfig 返回默认保留期配置。
func DefaultConfig() Config {
	return Config{
		ChatTraces:       DefaultChatTraceRetention,
		Sessions:         defaultSessionRetention,
		InboxEvents:      defaultInboxEventRetention,
		Outbox:           defaultOutboxRetention,
		ClassifierChecks: defaultClassifierCheckRetention,
		ModelCalls:       defaultModelCallRetention,
		ToolCalls:        defaultToolCallRetention,
		MemoryVersions:   defaultMemoryVersionsKeep,
		BatchSize:        defaultBatchSize,
		Interval:         defaultInterval,
	}
}

func (c Config) normalized() Config {
	d := DefaultConfig()
	if c.ChatTraces <= 0 {
		c.ChatTraces = d.ChatTraces
	}
	if c.Sessions <= 0 {
		c.Sessions = d.Sessions
	}
	if c.InboxEvents <= 0 {
		c.InboxEvents = d.InboxEvents
	}
	if c.Outbox <= 0 {
		c.Outbox = d.Outbox
	}
	if c.ClassifierChecks <= 0 {
		c.ClassifierChecks = d.ClassifierChecks
	}
	if c.ModelCalls <= 0 {
		c.ModelCalls = d.ModelCalls
	}
	if c.ToolCalls <= 0 {
		c.ToolCalls = d.ToolCalls
	}
	if c.MemoryVersions <= 0 {
		c.MemoryVersions = d.MemoryVersions
	}
	if c.BatchSize <= 0 {
		c.BatchSize = d.BatchSize
	}
	if c.Interval <= 0 {
		c.Interval = d.Interval
	}
	return c
}

// Result 记录一次清理在各表删除的行数。
type Result struct {
	ChatTraces       int64
	ToolCalls        int64
	ModelCalls       int64
	ClassifierChecks int64
	MemoryVersions   int64
	InboxEvents      int64
	Outbox           int64
	Sessions         int64
	Attachments      int64
}

func (r *Result) add(other Result) {
	r.ChatTraces += other.ChatTraces
	r.ToolCalls += other.ToolCalls
	r.ModelCalls += other.ModelCalls
	r.ClassifierChecks += other.ClassifierChecks
	r.MemoryVersions += other.MemoryVersions
	r.InboxEvents += other.InboxEvents
	r.Outbox += other.Outbox
	r.Sessions += other.Sessions
	r.Attachments += other.Attachments
}

func ts(t time.Time) pgtype.Timestamptz { return pgtype.Timestamptz{Time: t, Valid: true} }

func deleteBatches(batchSize int32, fn func(limit int32) (int64, error)) (int64, error) {
	var total int64
	for {
		n, err := fn(batchSize)
		total += n
		if err != nil {
			return total, err
		}
		if n < int64(batchSize) {
			return total, nil
		}
	}
}

// PurgeStore 按外键依赖顺序分批清理单个门店的过期 AI 运行数据。
func PurgeStore(ctx context.Context, q *dbgen.Queries, storeID uuid.UUID, now time.Time, cfg Config) (Result, error) {
	cfg = cfg.normalized()
	var res Result
	var err error
	if res.ChatTraces, err = deleteBatches(cfg.BatchSize, func(limit int32) (int64, error) {
		return q.DeleteAIChatTracesBatch(ctx, dbgen.DeleteAIChatTracesBatchParams{
			StoreID: storeID, Before: ts(now.Add(-cfg.ChatTraces)), RowLimit: limit,
		})
	}); err != nil {
		return res, err
	}
	if res.ToolCalls, err = deleteBatches(cfg.BatchSize, func(limit int32) (int64, error) {
		return q.DeleteAIToolCallsBatch(ctx, dbgen.DeleteAIToolCallsBatchParams{
			StoreID: storeID, Before: ts(now.Add(-cfg.ToolCalls)), RowLimit: limit,
		})
	}); err != nil {
		return res, err
	}
	if res.ModelCalls, err = deleteBatches(cfg.BatchSize, func(limit int32) (int64, error) {
		return q.DeleteAIModelCallsBatch(ctx, dbgen.DeleteAIModelCallsBatchParams{
			StoreID: storeID, Before: ts(now.Add(-cfg.ModelCalls)), RowLimit: limit,
		})
	}); err != nil {
		return res, err
	}
	if res.ClassifierChecks, err = deleteBatches(cfg.BatchSize, func(limit int32) (int64, error) {
		return q.DeleteAIClassifierChecksBatch(ctx, dbgen.DeleteAIClassifierChecksBatchParams{
			StoreID: storeID, Before: ts(now.Add(-cfg.ClassifierChecks)), RowLimit: limit,
		})
	}); err != nil {
		return res, err
	}
	if res.MemoryVersions, err = deleteBatches(cfg.BatchSize, func(limit int32) (int64, error) {
		return q.DeleteAIMemoryVersionsExcessBatch(ctx, dbgen.DeleteAIMemoryVersionsExcessBatchParams{
			StoreID: storeID, KeepCount: int32(cfg.MemoryVersions), RowLimit: limit,
		})
	}); err != nil {
		return res, err
	}
	if res.InboxEvents, err = deleteBatches(cfg.BatchSize, func(limit int32) (int64, error) {
		return q.DeleteAIInboxEventsBatch(ctx, dbgen.DeleteAIInboxEventsBatchParams{
			StoreID: storeID, Before: ts(now.Add(-cfg.InboxEvents)), RowLimit: limit,
		})
	}); err != nil {
		return res, err
	}
	if res.Outbox, err = deleteBatches(cfg.BatchSize, func(limit int32) (int64, error) {
		return q.DeleteAIOutboxBatch(ctx, dbgen.DeleteAIOutboxBatchParams{
			StoreID: storeID, Before: ts(now.Add(-cfg.Outbox)), RowLimit: limit,
		})
	}); err != nil {
		return res, err
	}
	if res.Sessions, err = deleteBatches(cfg.BatchSize, func(limit int32) (int64, error) {
		return q.DeleteAISessionsBatch(ctx, dbgen.DeleteAISessionsBatchParams{
			StoreID: storeID, Before: ts(now.Add(-cfg.Sessions)), RowLimit: limit,
		})
	}); err != nil {
		return res, err
	}
	// 上传了却没随消息发出去的对话附件；发出去的跟着消息，不在这里清。
	if res.Attachments, err = deleteBatches(cfg.BatchSize, func(limit int32) (int64, error) {
		return q.DeleteUnsentAIMessageAttachmentsBatch(ctx, dbgen.DeleteUnsentAIMessageAttachmentsBatchParams{
			StoreID: storeID, Before: ts(now.Add(-aiconversations.UnsentAttachmentTTL)), RowLimit: limit,
		})
	}); err != nil {
		return res, err
	}
	return res, nil
}

// PurgeAllStores 枚举全部门店并在各自租户事务中执行保留期清理，不依赖收件箱事件或 AI_AGENT 开关。
func PurgeAllStores(ctx context.Context, pool *pgxpool.Pool, now time.Time, cfg Config, logger *slog.Logger) (Result, error) {
	if logger == nil {
		logger = slog.Default()
	}
	cfg = cfg.normalized()
	rows, err := pool.Query(ctx, `SELECT tenant_id, store_id FROM public.list_stores_for_retention()`)
	if err != nil {
		return Result{}, err
	}
	type target struct{ tenantID, storeID uuid.UUID }
	var targets []target
	for rows.Next() {
		var t target
		if err := rows.Scan(&t.tenantID, &t.storeID); err != nil {
			rows.Close()
			return Result{}, err
		}
		targets = append(targets, t)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return Result{}, err
	}
	var total Result
	var errs []error
	for _, t := range targets {
		if ctx.Err() != nil {
			return total, ctx.Err()
		}
		var storeRes Result
		err := db.InTenant(ctx, pool, t.tenantID, func(q *dbgen.Queries) error {
			var err error
			storeRes, err = PurgeStore(ctx, q, t.storeID, now, cfg)
			return err
		})
		if err != nil {
			logger.Error("ai retention: purge store failed", "tenant_id", t.tenantID, "store_id", t.storeID, "err", err)
			errs = append(errs, err)
			continue
		}
		total.add(storeRes)
	}
	return total, errors.Join(errs...)
}

// RunLoop 独立定时执行全门店 AI 运行表清理，直到 ctx 取消。
func RunLoop(ctx context.Context, pool *pgxpool.Pool, now func() time.Time, cfg Config, logger *slog.Logger) {
	if logger == nil {
		logger = slog.Default()
	}
	if now == nil {
		panic("airetention.RunLoop: now clock must not be nil")
	}
	cfg = cfg.normalized()
	ticker := time.NewTicker(cfg.Interval)
	defer ticker.Stop()
	for {
		if res, err := PurgeAllStores(ctx, pool, now(), cfg, logger); err != nil && ctx.Err() == nil {
			logger.Error("ai retention: purge cycle failed", "err", err)
		} else if res != (Result{}) {
			logger.Info("ai retention: purged expired rows",
				"chat_traces", res.ChatTraces,
				"tool_calls", res.ToolCalls,
				"model_calls", res.ModelCalls,
				"classifier_checks", res.ClassifierChecks,
				"memory_versions", res.MemoryVersions,
				"inbox_events", res.InboxEvents,
				"outbox", res.Outbox,
				"sessions", res.Sessions,
				"unsent_attachments", res.Attachments,
			)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
