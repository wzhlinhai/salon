package storeai

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/aidirect"
	"github.com/wzhlinhai/salon/backend/internal/aimemory"
	"github.com/wzhlinhai/salon/backend/internal/db"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/metrics"
	"github.com/wzhlinhai/salon/backend/internal/storeobs"
)

const (
	// RunInterval 是 RunLoop 的轮询间隔；Wake 会提前叫醒它。
	RunInterval = 5 * time.Second
	// MaxAttempts 是一组事件最多尝试几次，之后置 failed。
	MaxAttempts = 3
	// CircuitDeferMinCooldown 是上游熔断开启期间后台事件最短延迟多久再认领。
	CircuitDeferMinCooldown = ai.DefaultCircuitOpenTimeout
	// CircuitDeferMaxAge 是单个后台事件因上游熔断最多容忍延后多久（按创建时间计）；超过后恢复正常重试计数与失败告警。
	CircuitDeferMaxAge = 30 * time.Minute

	storePhaseTimeout    = 5 * time.Minute
	inboxParallelism     = 4
	chatInboxParallelism = 4
)

type inboxLane uint8

const (
	laneBackground inboxLane = iota
	laneChat
)

type pendingInbox struct {
	inbox dbgen.AiInbox
	lane  inboxLane
}

// LeaseDuration 是一个 worker 认领收件箱后的租约时长（按业务时钟算）。开发时钟加速时由
// ScaleLeaseForClock 放大，使真实时长仍是 5 分钟；其余时候是常量。
var LeaseDuration = baseLeaseDuration

// InboxTimeout 是一个收件箱一次处理的总期限（默认 15 分钟）；做成变量是为了测试能缩短它观察认领/重试行为。
var InboxTimeout = 15 * time.Minute

const baseLeaseDuration = 5 * time.Minute

// ScaleLeaseForClock 在开发时钟以 speed 倍速运行时放大租约：租约到期按业务时钟算，不放大的话
// 12 倍速下 5 分钟租约只有 25 秒真实时间，长运行会被别的 worker 抢走。RunTimeout 是真实超时，不变。
func ScaleLeaseForClock(speed float64) {
	if speed > 1 {
		LeaseDuration = time.Duration(float64(baseLeaseDuration) * speed)
	}
}

// RunTimeout 是每一组事件的一次运行期限，也是运行的中止信号：租约 LeaseDuration 减去 1 分钟余量，
// 余量留给期限到后保存会话、置事件失败和通知老板，这些写入要在租约到期前完成。做成变量只是为了测试能缩短它。
var RunTimeout = baseLeaseDuration - time.Minute

// RunFunc 是收件箱 worker 一次可注入的运行；生产实现是 Runner.Run。
type RunFunc func(ctx context.Context, in RunInput) (RunResult, error)

// RunInput 是一次运行拿到的全部输入。Session 是按对象接回或新建的会话。
type RunInput struct {
	TenantID uuid.UUID
	StoreID  uuid.UUID
	Inbox    dbgen.AiInbox
	Session  dbgen.AiSession
	Events   []dbgen.AiInboxEvent
	Now      time.Time
	// Tx 在本租户的 db.InTenant 事务里执行，运行里的工具用它读写业务数据。
	Tx func(ctx context.Context, fn func(q *dbgen.Queries) error) error
	// ReadTx 在本租户的只读隔离事务（SET LOCAL ROLE salon_app + app.tenant_id）里执行自定义聚合查询。
	ReadTx func(ctx context.Context, fn func(tx pgx.Tx) error) error
	// FollowUp 取排队输入（照 pi 的 followUp）：运行自然结束前，取本组运行期间到达的同分组键新事件，
	// 接到当前会话继续跑；返回空就照常结束。员工对话不等结束，每次调模型前都取：员工中途补充的话接进正在进行的回答。
	// nil 表示不做排队输入（汇总、测试和评测）。
	FollowUp func(ctx context.Context) ([]dbgen.AiInboxEvent, error)
	// Checkpoint 在运行中途把会话消息存下来，并记下已经接进消息的事件编号（工单 #449）：运行崩溃、重启或租约丢失后，
	// 同一组事件被重新认领时接着这份消息跑。它在同一事务里先确认收件箱租约还是本次的 token（不是就返回 ErrLeaseLost、不改会话），再写会话。
	// nil 表示不存检查点（员工对话、汇总、测试和评测）。
	Checkpoint func(ctx context.Context, messages json.RawMessage, eventIDs []uuid.UUID) error
}

// RunResult 是一次运行要保存的结果。Messages 为空时沿用会话原来的消息。
type RunResult struct {
	Messages   json.RawMessage
	Status     string
	WaitingFor *string
	// EndReason 是这次运行的结束原因（见 EndReason* 常量）；空表示 natural。运行失败的原因由 failGroup 按错误判断，不在这里。
	EndReason string
	// Commit 在保存结果、完成事件的同一个事务里执行；员工对话用它把回答存进对话表。出错时整个保存回滚。
	Commit func(ctx context.Context, q *dbgen.Queries) error
	// DraftFeedback 是这次运行已经带进模型输入的草稿结果编号；保存结果时（含撞上限、消息照样存下的那条路径）在同一个事务里记为已带过，下次运行不再带。
	DraftFeedback []uuid.UUID
	// DraftIDs 是员工对话这一轮留下的待确认草稿编号：done 事件据此带 outcome=drafts。
	DraftIDs []uuid.UUID
	// ActionIDs 是这一轮 AI 直接办了的操作记录编号（ADR-0014）：done 事件的 action_ids。
	ActionIDs []uuid.UUID
}

// RunOnce 对全部门店执行一轮：调度器、派发器，然后处理有待处理事件的收件箱。
// 一家门店、一个收件箱出错只记日志，不影响其他门店和收件箱。
func RunOnce(ctx context.Context, pool *pgxpool.Pool, clock func() time.Time, run RunFunc, logger *slog.Logger) {
	runRound(ctx, pool, clock, run, logger, newInboxTracker(false))
}

// runRound 执行一轮。tracker 记着哪些收件箱正在跑：RunOnce 的一轮等所有收件箱跑完才返回；
// RunLoop 的轮不等，跑得慢的收件箱不会拖住别的收件箱（员工对话）下一轮的处理，同一个收件箱仍只有一个在跑。
func runRound(ctx context.Context, pool *pgxpool.Pool, clock func() time.Time, run RunFunc, logger *slog.Logger, tracker *inboxTracker) {
	if logger == nil {
		logger = slog.Default()
	}
	if clock == nil {
		panic("storeai: RunOnce requires a clock")
	}
	roundNow := clock()
	process := run != nil
	stores, err := dbgen.New(pool).ListStoreTenants(ctx)
	if err != nil {
		if !errors.Is(err, context.Canceled) {
			logger.Error("store ai: list stores", "err", err)
		}
		return
	}
	var pendingInboxes int64
	for _, store := range stores {
		if ctx.Err() != nil {
			return
		}
		inboxes, err := runStoreSafely(ctx, pool, store.TenantID, store.ID, roundNow, logger, process)
		if err != nil {
			if !errors.Is(err, context.Canceled) {
				logger.Error("store ai", "tenant_id", store.TenantID, "store_id", store.ID, "err", err)
			}
			continue
		}
		pendingInboxes += int64(len(inboxes))
		if !process {
			continue
		}
		processInboxes(ctx, pool, store.TenantID, store.ID, inboxes, clock, run, logger, tracker)
	}
	metrics.Default().SetStoreAIInboxQueueDepth(pendingInboxes)
}

// RunLoop 立即执行一轮，之后每 RunInterval 一轮；Wake 会提前触发一轮，直到 ctx 结束。
func RunLoop(ctx context.Context, pool *pgxpool.Pool, now func() time.Time, run RunFunc, logger *slog.Logger) {
	tracker := newInboxTracker(true)
	// 退出前等还在跑的收件箱收尾。
	defer tracker.wg.Wait()
	runRound(ctx, pool, now, run, logger, tracker)
	ticker := time.NewTicker(RunInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-wake:
			runRound(ctx, pool, now, run, logger, tracker)
		case <-ticker.C:
			runRound(ctx, pool, now, run, logger, tracker)
		}
	}
}

// runStoreSafely 给一家门店的调度器、派发器和选收件箱加超时与 panic 恢复。
func runStoreSafely(ctx context.Context, pool *pgxpool.Pool, tenantID, storeID uuid.UUID, now time.Time, logger *slog.Logger, listInboxes bool) (inboxes []pendingInbox, err error) {
	ctx, cancel := context.WithTimeout(ctx, storePhaseTimeout)
	defer cancel()
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("panic: %v", r)
		}
	}()
	var dispatched []inboxNotification
	err = db.InTenant(ctx, pool, tenantID, func(q *dbgen.Queries) error {
		aligners := []func(context.Context, *dbgen.Queries, uuid.UUID, time.Time) (int64, error){
			alignDigestTimers, alignRevisitTimer, alignPayrollPrecheckTimer, alignTrendBriefTimer,
			aimemory.AlignNightlyTimers, storeobs.AlignAIAlertTimer, alignLateArrivalTimer, alignEndOfDaySweepTimer,
		}
		for _, align := range aligners {
			if _, err := align(ctx, q, storeID, now); err != nil {
				return err
			}
		}
		if err := runScheduler(ctx, q, storeID, now); err != nil {
			return err
		}
		if listInboxes {
			// 没开 AI 循环时不发：发了也没人处理，任务留到开了再补一次。
			if err := fireStaffTasks(ctx, q, storeID, now); err != nil {
				return err
			}
		}
		var dispatchErr error
		dispatched, dispatchErr = runDispatcher(ctx, q, tenantID, storeID, now)
		if dispatchErr != nil {
			return dispatchErr
		}
		if !listInboxes {
			return nil
		}
		rows, err := q.ListInboxesWithPending(ctx, dbgen.ListInboxesWithPendingParams{
			StoreID: storeID, PendingBefore: timestamp(now), LeaseBefore: timestamp(now),
		})
		if err != nil {
			return err
		}
		inboxes = make([]pendingInbox, len(rows))
		for i, row := range rows {
			lane := laneBackground
			if row.HasChat {
				lane = laneChat
			}
			inboxes[i] = pendingInbox{
				inbox: dbgen.AiInbox{
					TenantID:                row.TenantID,
					StoreID:                 row.StoreID,
					ID:                      row.ID,
					StaffID:                 row.StaffID,
					LeaseToken:              row.LeaseToken,
					LeaseUntil:              row.LeaseUntil,
					CreatedAt:               row.CreatedAt,
					MemoryConsolidatedUntil: row.MemoryConsolidatedUntil,
					MemoryConsolidatedDone:  row.MemoryConsolidatedDone,
					MemoryNightlySkips:      row.MemoryNightlySkips,
				},
				lane: lane,
			}
		}
		return nil
	})
	if err == nil {
		notifyInboxBatch(dispatched)
	}
	return inboxes, err
}

// inboxTracker 记着哪些收件箱正在被处理，让同一个收件箱同时只有一个在跑。
// background 为真时（RunLoop）一轮不等收件箱跑完：跑完且处理了事件的收件箱叫醒 worker，这期间到的事件马上接着处理；
// 交互对话车道（chatSlots，容量 chatInboxParallelism）与后台任务车道（bgSlots，容量 inboxParallelism）分离，
// 防止慢后台巡检/汇总/夜间整理占满名额后饿死实时员工对话；名额满了就跳过该收件箱、下一轮再取，不阻塞本轮。
// 互斥只是少跑重复的活，真正的互斥靠数据库里的租约。
type inboxTracker struct {
	mu         sync.Mutex
	busy       map[uuid.UUID]bool
	wg         sync.WaitGroup
	background bool
	chatSlots  chan struct{}
	bgSlots    chan struct{}
}

func newInboxTracker(background bool) *inboxTracker {
	return &inboxTracker{
		busy:       map[uuid.UUID]bool{},
		background: background,
		chatSlots:  make(chan struct{}, chatInboxParallelism),
		bgSlots:    make(chan struct{}, inboxParallelism),
	}
}

func (t *inboxTracker) slotChan(lane inboxLane) chan struct{} {
	if lane == laneChat {
		return t.chatSlots
	}
	return t.bgSlots
}

// acquire 占一个跨轮共享的对应车道名额；满了返回 false，不等待。
func (t *inboxTracker) acquire(lane inboxLane) bool {
	select {
	case t.slotChan(lane) <- struct{}{}:
		return true
	default:
		return false
	}
}

func (t *inboxTracker) release(lane inboxLane) { <-t.slotChan(lane) }

func (t *inboxTracker) begin(id uuid.UUID) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.busy[id] {
		return false
	}
	t.busy[id] = true
	t.wg.Add(1)
	return true
}

// end 标记收件箱处理结束。processed 为真（处理完了至少一组事件且没出错）才在后台模式叫醒 worker；
// 出错或没取到事件时不叫醒，等下一次轮询，避免持续出错时连轴空转。
func (t *inboxTracker) end(id uuid.UUID, processed bool) {
	t.mu.Lock()
	delete(t.busy, id)
	t.mu.Unlock()
	t.wg.Done()
	if t.background && processed {
		Wake()
	}
}

func processInboxes(ctx context.Context, pool *pgxpool.Pool, tenantID, storeID uuid.UUID, inboxes []pendingInbox, clock func() time.Time, run RunFunc, logger *slog.Logger, tracker *inboxTracker) {
	chatSem := make(chan struct{}, chatInboxParallelism)
	bgSem := make(chan struct{}, inboxParallelism)
	semFor := func(lane inboxLane) chan struct{} {
		if lane == laneChat {
			return chatSem
		}
		return bgSem
	}
	var round sync.WaitGroup
	for _, inbox := range inboxes {
		if ctx.Err() != nil {
			break
		}
		sem := semFor(inbox.lane)
		if tracker.background {
			if !tracker.acquire(inbox.lane) {
				continue
			}
		} else {
			sem <- struct{}{}
		}
		if !tracker.begin(inbox.inbox.ID) {
			if tracker.background {
				tracker.release(inbox.lane)
			} else {
				<-sem
			}
			continue
		}
		round.Add(1)
		go func(item pendingInbox, sem chan struct{}) {
			defer round.Done()
			processed := false
			defer func() {
				if tracker.background {
					tracker.release(item.lane)
				} else {
					<-sem
				}
				tracker.end(item.inbox.ID, processed)
			}()
			processed = processInboxSafely(ctx, pool, tenantID, storeID, item.inbox, clock, run, logger)
		}(inbox, sem)
	}
	if !tracker.background {
		round.Wait()
	}
}

// processInboxSafely 处理一个收件箱，返回是否真的处理完了至少一组事件且没出错（据此决定要不要叫醒 worker）。
func processInboxSafely(ctx context.Context, pool *pgxpool.Pool, tenantID, storeID uuid.UUID, inbox dbgen.AiInbox, clock func() time.Time, run RunFunc, logger *slog.Logger) (processed bool) {
	ctx, cancel := context.WithTimeout(ctx, InboxTimeout)
	defer cancel()
	defer func() {
		if r := recover(); r != nil {
			logger.Error("store ai: inbox panic", "tenant_id", tenantID, "store_id", storeID, "inbox_id", inbox.ID, "panic", r)
			processed = false
		}
	}()
	handled, err := processInbox(ctx, pool, tenantID, storeID, inbox, clock, run, logger)
	if err != nil {
		if !errors.Is(err, context.Canceled) {
			logger.Error("store ai: inbox", "tenant_id", tenantID, "store_id", storeID, "inbox_id", inbox.ID, "err", err)
		}
		return false
	}
	return handled
}

// processInbox 处理一个收件箱里到期的事件，返回是否处理完了至少一组（出错时恒为 false）。
func processInbox(ctx context.Context, pool *pgxpool.Pool, tenantID, storeID uuid.UUID, inbox dbgen.AiInbox, clock func() time.Time, run RunFunc, logger *slog.Logger) (bool, error) {
	token := uuid.New()
	claimNow := clock()
	claimed, events, ok, err := claimInbox(ctx, pool, tenantID, storeID, inbox.ID, token, claimNow)
	if err != nil {
		return false, err
	}
	if !ok {
		return false, nil
	}
	defer releaseLease(ctx, pool, tenantID, storeID, inbox.ID, token, logger)
	if len(events) == 0 {
		return false, nil
	}
	// #727：总期限到了/中途退出时，本租约下认领了但还没真正开始运行的组退回 pending，不消耗重试次数。
	defer releaseUnstartedEvents(pool, tenantID, storeID, inbox.ID, token, eventIDs(events), logger)
	handled := false
	for _, group := range groupEvents(events) {
		groupNow := clock()
		renewed, err := renewLease(ctx, pool, tenantID, storeID, inbox.ID, token, groupNow)
		if err != nil {
			return false, err
		}
		if !renewed {
			metrics.Default().IncStoreAILeaseLoss()
			return false, ErrLeaseLost
		}
		// #727：只在某组真正开始运行时才消耗一次重试次数（认领成功但还没轮到的不扣）。
		// 开始后把内存里这组事件的 attempts 同步 +1，运行内的逻辑（如夜间整理看是否最后一次重试）看到的次数与库里一致。
		if err := startGroupAttempt(ctx, pool, tenantID, storeID, inbox.ID, token, group.events); err != nil {
			return false, err
		}
		for i := range group.events {
			group.events[i].Attempts++
		}
		// 员工对话的事件不用会话：消息在对话表里，回答由 RunResult.Commit 存。
		var session dbgen.AiSession
		if !conversationGroup(group.subject) {
			session, err = sessionFor(ctx, pool, tenantID, storeID, inbox.ID, group.subject, groupNow)
			if err != nil {
				return false, err
			}
		}
		// 排队输入取到的事件和首批事件一起 done 或一起失败/重试，所以运行结束后（成功或失败）都并进 group.events。
		var queued []dbgen.AiInboxEvent
		var followUp func(context.Context) ([]dbgen.AiInboxEvent, error)
		if followUpGroup(group) {
			followUp = func(ctx context.Context) ([]dbgen.AiInboxEvent, error) {
				events, err := takeFollowUp(ctx, pool, tenantID, storeID, inbox.ID, token, group.subject, clock())
				queued = append(queued, events...)
				return events, err
			}
		}
		var checkpoint func(context.Context, json.RawMessage, []uuid.UUID) error
		if !conversationGroup(group.subject) {
			checkpoint = checkpointer(pool, tenantID, storeID, inbox.ID, token, session.ID, clock)
		}
		result, runErr := runGroup(ctx, pool, tenantID, storeID, claimed, session, group.events, groupNow, run, followUp, checkpoint)
		group.events = append(group.events[:len(group.events):len(group.events)], queued...)
		if runErr != nil {
			runErr = noRetryForConversation(group.subject, runErr)
			if deferUntil, ok := circuitDeferUntil(group.events, clock(), runErr); ok {
				if deferErr := deferGroupOnCircuitOpen(ctx, pool, storeID, token, session, group.events, deferUntil, runErr); deferErr != nil {
					return false, deferErr
				}
				logger.Warn("store ai: deferred background run while AI circuit is open",
					"tenant_id", tenantID, "store_id", storeID, "inbox_id", inbox.ID, "not_before", deferUntil, "err", runErr)
				continue
			}
			failErr := failGroup(ctx, pool, storeID, token, session, group.events, clock(), runErr, result)
			announceConversationFailed(group, result, runErr, failErr)
			if failErr != nil {
				return false, failErr
			}
			logger.Warn("store ai: run failed", "tenant_id", tenantID, "store_id", storeID, "inbox_id", inbox.ID, "err", runErr)
			handled = true
			continue
		}
		if err := saveGroup(ctx, pool, tenantID, storeID, inbox.ID, token, session, group.events, result, clock()); err != nil {
			if errors.Is(err, ErrLeaseLost) {
				metrics.Default().IncStoreAILeaseLoss()
				// 租约丢了，别的 worker 会接手重跑这组事件，回答不会丢：按「没有结果」发 ok（run_id 保留），前端重新取会话看到仍在处理会再订阅，不显示失败。
				announceConversationDone(group, RunResult{}, nil)
				return false, err
			}
			saveErr := noRetryForConversation(group.subject, err)
			failErr := failGroup(ctx, pool, storeID, token, session, group.events, clock(), saveErr, RunResult{})
			announceConversationFailed(group, result, saveErr, failErr)
			if failErr != nil {
				return false, failErr
			}
			logger.Warn("store ai: save failed", "tenant_id", tenantID, "store_id", storeID, "inbox_id", inbox.ID, "err", err)
		} else {
			// 回答已在上面的事务里存库并提交，这时才通知订阅者重新取会话。
			announceConversationDone(group, result, nil)
		}
		handled = true
	}
	return handled, nil
}

func claimInbox(ctx context.Context, pool *pgxpool.Pool, tenantID, storeID, inboxID, token uuid.UUID, now time.Time) (dbgen.AiInbox, []dbgen.AiInboxEvent, bool, error) {
	var claimed dbgen.AiInbox
	var events []dbgen.AiInboxEvent
	err := db.InTenant(ctx, pool, tenantID, func(q *dbgen.Queries) error {
		row, err := q.ClaimInboxLease(ctx, dbgen.ClaimInboxLeaseParams{
			LeaseToken: &token, LeaseUntil: timestamp(now.Add(LeaseDuration)), ID: inboxID, StoreID: storeID, Now: timestamp(now),
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		claimed = row
		// 崩溃的事件到次数上限变成最终 failed 时，会话的 run_event_ids 不清：它只用来给事件编号去重，留着无害，查询不为此改。
		failure := failureReasonInterrupted
		reset, err := q.ResetRunningEvents(ctx, dbgen.ResetRunningEventsParams{
			MaxAttempts: MaxAttempts, FailureMessage: &failure, StoreID: storeID, InboxID: inboxID,
		})
		if err != nil {
			return err
		}
		// 被置为 failed 的在同一事务里通知老板；通知写失败时整个认领回滚，事件仍是 running，下一轮再来。
		if err := recordFailures(ctx, q, now, failedEvents(reset), failureReasonInterrupted, nil); err != nil {
			return err
		}
		rows, err := q.TakePendingEvents(ctx, dbgen.TakePendingEventsParams{
			LeaseToken: &token, StoreID: storeID, InboxID: inboxID, Now: timestamp(now), MaxAttempts: MaxAttempts,
		})
		if err != nil {
			return err
		}
		events = sortedInboxEvents(rows)
		return nil
	})
	if err != nil {
		return dbgen.AiInbox{}, nil, false, err
	}
	return claimed, events, claimed.ID != uuid.Nil, nil
}

func sortEvents(events []dbgen.AiInboxEvent) {
	sort.SliceStable(events, func(i, j int) bool {
		a, b := events[i], events[j]
		if !a.CreatedAt.Time.Equal(b.CreatedAt.Time) {
			return a.CreatedAt.Time.Before(b.CreatedAt.Time)
		}
		return bytes.Compare(a.ID[:], b.ID[:]) < 0
	})
}

func renewLease(ctx context.Context, pool *pgxpool.Pool, tenantID, storeID, inboxID, token uuid.UUID, now time.Time) (bool, error) {
	renewed := false
	err := db.InTenant(ctx, pool, tenantID, func(q *dbgen.Queries) error {
		_, err := q.RenewInboxLease(ctx, dbgen.RenewInboxLeaseParams{
			LeaseUntil: timestamp(now.Add(LeaseDuration)), ID: inboxID, StoreID: storeID, LeaseToken: &token,
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		renewed = true
		return nil
	})
	return renewed, err
}

// startGroupAttempt 在某组真正开始运行时才消耗一次尝试（attempts+1、attempt_started=true）；租约不属于本 token 或已不是待运行状态时报 ErrLeaseLost。
func startGroupAttempt(ctx context.Context, pool *pgxpool.Pool, tenantID, storeID, inboxID, token uuid.UUID, events []dbgen.AiInboxEvent) error {
	var rows int64
	err := db.InTenant(ctx, pool, tenantID, func(q *dbgen.Queries) error {
		var err error
		rows, err = q.StartEventsAttempt(ctx, dbgen.StartEventsAttemptParams{
			Ids: eventIDs(events), StoreID: storeID, LeaseToken: &token,
		})
		return err
	})
	if err != nil {
		return err
	}
	if rows != int64(len(events)) {
		metrics.Default().IncStoreAILeaseLoss()
		return ErrLeaseLost
	}
	return nil
}

// releaseUnstartedEvents 把本租约下认领了但还没开始运行的组退回 pending、清租约标记（attempts 不变）；
// 用不随运行上下文取消的独立超时，收件箱总期限到了也能写回。SQL 只动 running 且 attempt_started=false 的事件。
func releaseUnstartedEvents(pool *pgxpool.Pool, tenantID, storeID, inboxID, token uuid.UUID, ids []uuid.UUID, logger *slog.Logger) {
	if len(ids) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := db.InTenant(ctx, pool, tenantID, func(q *dbgen.Queries) error {
		_, err := q.ReleaseUnstartedEvents(ctx, dbgen.ReleaseUnstartedEventsParams{Ids: ids, StoreID: storeID, LeaseToken: &token})
		return err
	}); err != nil && logger != nil {
		logger.Error("store ai: release unstarted events", "tenant_id", tenantID, "store_id", storeID, "inbox_id", inboxID, "err", err)
	}
}

func releaseLease(ctx context.Context, pool *pgxpool.Pool, tenantID, storeID, inboxID, token uuid.UUID, logger *slog.Logger) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := db.InTenant(ctx, pool, tenantID, func(q *dbgen.Queries) error {
		return q.ReleaseInboxLease(ctx, dbgen.ReleaseInboxLeaseParams{ID: inboxID, StoreID: storeID, LeaseToken: &token})
	}); err != nil && !errors.Is(err, context.Canceled) {
		logger.Error("store ai: release lease", "tenant_id", tenantID, "store_id", storeID, "inbox_id", inboxID, "err", err)
	}
}

type eventGroup struct {
	subject Subject
	events  []dbgen.AiInboxEvent
}

func groupEvents(events []dbgen.AiInboxEvent) []eventGroup {
	index := map[string]int{}
	groups := make([]eventGroup, 0)
	for _, event := range events {
		subject := Subject{}
		key := ""
		if event.SubjectKind != nil && event.SubjectID != nil {
			subject = Subject{Kind: *event.SubjectKind, ID: *event.SubjectID}
			key = *event.SubjectKind + "/" + event.SubjectID.String()
		} else if digestPeriodicKey(event) != "" {
			// 汇总事件没有对象；当日和每周可能同一时刻到点，各开一次运行和一条汇总。
			key = "digest/" + event.ID.String()
		} else if aimemory.IsNightlyEvent(event) {
			// 夜间整理事件单独一组：它只做记忆，不和别的无对象事件混跑。
			key = "memory/" + event.ID.String()
		} else if aiAlertEvent(event) {
			// AI 告警检查也单独一组：纯代码读指标，不和别的无对象事件混跑。
			key = "alert/" + event.ID.String()
		} else if revisitPeriodicEvent(event) {
			// 回访清单也单独一组：名单由代码排，不交给通用运行。
			key = "revisit/" + event.ID.String()
		}
		at, ok := index[key]
		if !ok {
			at = len(groups)
			index[key] = at
			groups = append(groups, eventGroup{subject: subject})
		}
		groups[at].events = append(groups[at].events, event)
	}
	sort.SliceStable(groups, func(i, j int) bool {
		return conversationGroup(groups[i].subject) && !conversationGroup(groups[j].subject)
	})
	return groups
}

// followUpGroup 报告这一组运行能不能接排队输入：汇总、夜间整理、告警检查、回访清单都不和其他事件混跑，所以不接。
func followUpGroup(group eventGroup) bool {
	// 告警检查事件虽带门店对象，也不接排队输入、不进跟进。
	if len(group.events) > 0 && aiAlertEvent(group.events[0]) {
		return false
	}
	return !group.subject.Empty() || len(group.events) == 0 || (digestPeriodicKey(group.events[0]) == "" && !aimemory.IsNightlyEvent(group.events[0]) && !aiAlertEvent(group.events[0]) && !revisitPeriodicEvent(group.events[0]))
}

// takeFollowUp 取同一分组键的新事件（一次运行属于一个会话，别的对象的事件留给下一轮认领）。
// 租约条件在查询里：收件箱租约不再是本 token 时一条不取。
func takeFollowUp(ctx context.Context, pool *pgxpool.Pool, tenantID, storeID, inboxID, token uuid.UUID, subject Subject, now time.Time) ([]dbgen.AiInboxEvent, error) {
	var events []dbgen.AiInboxEvent
	kind, id := subjectColumns(subject)
	err := db.InTenant(ctx, pool, tenantID, func(q *dbgen.Queries) error {
		rows, err := q.TakeFollowUpEvents(ctx, dbgen.TakeFollowUpEventsParams{
			LeaseToken: &token, StoreID: storeID, InboxID: inboxID, Now: timestamp(now), MaxAttempts: MaxAttempts,
			SubjectKind: kind, SubjectID: id,
		})
		if err != nil {
			return err
		}
		events = sortedInboxEvents(rows)
		return nil
	})
	return events, err
}

func sessionFor(ctx context.Context, pool *pgxpool.Pool, tenantID, storeID, inboxID uuid.UUID, subject Subject, now time.Time) (dbgen.AiSession, error) {
	var session dbgen.AiSession
	err := db.InTenant(ctx, pool, tenantID, func(q *dbgen.Queries) error {
		if !subject.Empty() {
			kind, id := subjectColumns(subject)
			found, err := q.GetOpenSession(ctx, dbgen.GetOpenSessionParams{
				StoreID: storeID, InboxID: inboxID, SubjectKind: kind, SubjectID: id,
			})
			if err == nil {
				session = found
				return nil
			}
			if !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
		}
		kind, id := subjectColumns(subject)
		created, err := q.CreateSession(ctx, dbgen.CreateSessionParams{
			TenantID: tenantID, StoreID: storeID, InboxID: inboxID, SubjectKind: kind, SubjectID: id, Now: timestamp(now),
		})
		if err != nil {
			return err
		}
		session = created
		return nil
	})
	return session, err
}

func runGroup(ctx context.Context, pool *pgxpool.Pool, tenantID, storeID uuid.UUID, inbox dbgen.AiInbox, session dbgen.AiSession, events []dbgen.AiInboxEvent, now time.Time, run RunFunc, followUp func(context.Context) ([]dbgen.AiInboxEvent, error), checkpoint func(context.Context, json.RawMessage, []uuid.UUID) error) (result RunResult, err error) {
	runCtx, cancel := context.WithTimeoutCause(ctx, RunTimeout, errRunDeadline)
	defer cancel()
	// #727：这一组运行的编号（第一个事件 ID）放进工具上下文，供直接执行/起草按运行幂等；重放同一组事件时编号不变。
	if len(events) > 0 {
		runCtx = aidirect.WithRunID(runCtx, events[0].ID)
	}
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("panic: %v", r)
		}
	}()
	return run(runCtx, RunInput{
		TenantID: tenantID, StoreID: storeID, Inbox: inbox, Session: session, Events: events, Now: now, FollowUp: followUp, Checkpoint: checkpoint,
		Tx: func(ctx context.Context, fn func(q *dbgen.Queries) error) error {
			return db.InTenant(ctx, pool, tenantID, fn)
		},
		ReadTx: func(ctx context.Context, fn func(tx pgx.Tx) error) error {
			return pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
				if _, err := tx.Exec(ctx, "SET LOCAL ROLE salon_app"); err != nil {
					return fmt.Errorf("set role: %w", err)
				}
				if _, err := tx.Exec(ctx, "SELECT set_config('app.tenant_id', $1, true)", tenantID.String()); err != nil {
					return fmt.Errorf("set tenant: %w", err)
				}
				return fn(tx)
			})
		},
	})
}

func renewInboxLeaseOrLost(ctx context.Context, q *dbgen.Queries, storeID, inboxID, token uuid.UUID, now time.Time) error {
	if _, err := q.RenewInboxLease(ctx, dbgen.RenewInboxLeaseParams{
		LeaseUntil: timestamp(now.Add(LeaseDuration)), ID: inboxID, StoreID: storeID, LeaseToken: &token,
	}); errors.Is(err, pgx.ErrNoRows) {
		return ErrLeaseLost
	} else if err != nil {
		return err
	}
	return nil
}

func sortedInboxEvents[T dbgen.TakePendingEventsRow | dbgen.TakeFollowUpEventsRow](rows []T) []dbgen.AiInboxEvent {
	events := make([]dbgen.AiInboxEvent, len(rows))
	for i, row := range rows {
		events[i] = dbgen.AiInboxEvent(row)
	}
	sortEvents(events)
	return events
}

// checkpointer 返回 RunInput.Checkpoint 的实现：同一事务里先续租（租约已不是本 token 就返回 ErrLeaseLost，不写会话），再把消息和事件编号写进会话。
func checkpointer(pool *pgxpool.Pool, tenantID, storeID, inboxID, token, sessionID uuid.UUID, clock func() time.Time) func(context.Context, json.RawMessage, []uuid.UUID) error {
	return func(ctx context.Context, messages json.RawMessage, eventIDs []uuid.UUID) error {
		now := clock()
		return db.InTenant(ctx, pool, tenantID, func(q *dbgen.Queries) error {
			if err := renewInboxLeaseOrLost(ctx, q, storeID, inboxID, token, now); err != nil {
				return err
			}
			return q.SaveSessionCheckpoint(ctx, dbgen.SaveSessionCheckpointParams{
				Messages: messages, RunEventIds: eventIDs, UpdatedAt: timestamp(now), ID: sessionID, StoreID: storeID,
			})
		})
	}
}

func saveGroup(ctx context.Context, pool *pgxpool.Pool, tenantID, storeID, inboxID, token uuid.UUID, session dbgen.AiSession, events []dbgen.AiInboxEvent, result RunResult, now time.Time) error {
	conversation := session.ID == uuid.Nil
	status := result.Status
	if status == "" {
		status = "active"
	}
	if !conversation && !validSessionStatus(status) {
		return ErrInvalidRunResult
	}
	messages := result.Messages
	if len(messages) == 0 {
		messages = session.Messages
	}
	trimmed := bytes.TrimSpace(messages)
	if !conversation && (len(trimmed) == 0 || trimmed[0] != '[' || !json.Valid(trimmed)) {
		return ErrInvalidRunResult
	}
	return db.InTenant(ctx, pool, tenantID, func(q *dbgen.Queries) error {
		if err := renewInboxLeaseOrLost(ctx, q, storeID, inboxID, token, now); err != nil {
			return err
		}
		var sessionID *uuid.UUID
		if !conversation {
			if _, err := q.SaveSession(ctx, dbgen.SaveSessionParams{
				Status: status, WaitingFor: result.WaitingFor, Messages: trimmed, UpdatedAt: timestamp(now),
				ID: session.ID, StoreID: storeID,
			}); err != nil {
				return err
			}
			reason := result.EndReason
			if reason == "" {
				reason = EndNatural
			}
			// AI 告警检查每小时一次、不是 AI 做事的一次运行，不进每天的结束原因统计。
			if !allAIAlertEvents(events) {
				if err := recordRunEnd(ctx, q, session, reason, now); err != nil {
					return err
				}
			}
			sessionID = &session.ID
		}
		if err := markDraftFeedback(ctx, q, storeID, result, now); err != nil {
			return err
		}
		if result.Commit != nil {
			if err := result.Commit(ctx, q); err != nil {
				return err
			}
		}
		return q.FinishEvents(ctx, dbgen.FinishEventsParams{
			DoneAt: timestamp(now), SessionID: sessionID, Ids: eventIDs(events), StoreID: storeID, LeaseToken: &token,
		})
	})
}

// circuitDeferUntil 在上游熔断开启期间为非对话后台事件计算退回 pending 的下次认领时刻。
// 交互式员工对话（noRetryError）或已超过最长滞留时长（CircuitDeferMaxAge）的事件不延后，走正常失败与老板告警路径。
func circuitDeferUntil(events []dbgen.AiInboxEvent, now time.Time, runErr error) (time.Time, bool) {
	if len(events) == 0 || !errors.Is(runErr, ai.ErrCircuitOpen) {
		return time.Time{}, false
	}
	var fatal *noRetryError
	if errors.As(runErr, &fatal) {
		return time.Time{}, false
	}
	for _, e := range events {
		if now.Sub(e.CreatedAt.Time) >= CircuitDeferMaxAge {
			return time.Time{}, false
		}
	}
	next := now.Add(CircuitDeferMinCooldown)
	var cbErr *ai.CircuitOpenError
	if errors.As(runErr, &cbErr) {
		switch {
		case cbErr.RetryAfter > 0:
			if cand := now.Add(cbErr.RetryAfter); cand.After(next) {
				next = cand
			}
		case !cbErr.RetryAt.IsZero() && cbErr.RetryAt.After(next):
			cand := cbErr.RetryAt
			if maxAt := now.Add(CircuitDeferMaxAge); cand.After(maxAt) {
				cand = maxAt
			}
			next = cand
		}
	}
	return next, true
}

// deferGroupOnCircuitOpen 把撞上上游熔断的后台事件退回 pending、回滚本次 attempts 消耗并推迟 not_before。
func deferGroupOnCircuitOpen(ctx context.Context, pool *pgxpool.Pool, storeID, token uuid.UUID, session dbgen.AiSession, events []dbgen.AiInboxEvent, notBefore time.Time, runErr error) error {
	message := truncateRunes(runErr.Error(), 200)
	var sessionID *uuid.UUID
	if session.ID != uuid.Nil {
		sessionID = &session.ID
	}
	return db.InTenant(ctx, pool, events[0].TenantID, func(q *dbgen.Queries) error {
		_, err := q.DeferEventsOnCircuitOpen(ctx, dbgen.DeferEventsOnCircuitOpenParams{
			NotBefore:  timestamp(notBefore),
			LastError:  &message,
			SessionID:  sessionID,
			Ids:        eventIDs(events),
			StoreID:    storeID,
			LeaseToken: &token,
		})
		return err
	})
}

// failGroup 记下一组事件的失败：没到次数上限的排队重试，到了上限的置 failed；撞上运行上限（ErrRunLimit）的
// 不重试，直接置 failed，并把运行已经产生的会话消息照样存下（已做的工具调用要留痕）。
// 置为 failed 的事件在同一个事务里给本店在职老板写「AI 没办成」提醒：提醒写不进去时整个事务回滚，
// 事件不会悄悄变成 failed，下一轮再重试，所以不会出现失败标记留下而没人知道的情况。
func failGroup(ctx context.Context, pool *pgxpool.Pool, storeID, token uuid.UUID, session dbgen.AiSession, events []dbgen.AiInboxEvent, now time.Time, runErr error, result RunResult) error {
	message := truncateRunes(runErr.Error(), 200)
	var fatal *noRetryError
	limit := errors.Is(runErr, ErrRunLimit) || errors.As(runErr, &fatal)
	// 失败的事件也记下它属于哪个会话，后台「AI 运行记录」才能把失败原因挂到那次运行上。
	var sessionID *uuid.UUID
	if session.ID != uuid.Nil {
		sessionID = &session.ID
	}
	return db.InTenant(ctx, pool, events[0].TenantID, func(q *dbgen.Queries) error {
		var rows []dbgen.AiInboxEvent
		var err error
		if limit {
			// 和 saveGroup 一样先确认租约还在手上：已被别人拿走就不写会话、不改事件、不发通知。
			if err := renewInboxLeaseOrLost(ctx, q, storeID, events[0].InboxID, token, now); err != nil {
				return err
			}
			if err := saveLimitSession(ctx, q, storeID, session, result, now); err != nil {
				return err
			}
			rows, err = q.FailEventsNow(ctx, dbgen.FailEventsNowParams{
				LastError: &message, SessionID: sessionID, Ids: eventIDs(events), StoreID: storeID, LeaseToken: &token,
			})
		} else {
			rows, err = q.FailOrRetryEvents(ctx, dbgen.FailOrRetryEventsParams{
				MaxAttemptsStatus: MaxAttempts, MaxAttemptsDue: MaxAttempts, Now: timestamp(now),
				LastError: &message, SessionID: sessionID, Ids: eventIDs(events), StoreID: storeID, LeaseToken: &token,
			})
		}
		if err != nil {
			return err
		}
		if session.ID != uuid.Nil && len(rows) > 0 && !allAIAlertEvents(events) {
			// 失败的运行也记结束原因：期限到了是 deadline，其余是 failed；会话上的结束原因下次运行会覆盖，每次运行的记录不覆盖。
			reason := failedEndReason(runErr)
			if err := recordRunEnd(ctx, q, session, reason, now); err != nil {
				return err
			}
		}
		if session.ID != uuid.Nil && len(rows) > 0 && len(failedEvents(rows)) == len(rows) {
			// 这组事件都最终失败了，不会再接着跑：检查点标记清掉（可重试的失败要留着，下次认领时接着跑）。
			if err := q.ClearSessionCheckpoint(ctx, dbgen.ClearSessionCheckpointParams{ID: session.ID, StoreID: storeID}); err != nil {
				return err
			}
		}
		return recordFailures(ctx, q, now, failedEvents(rows), failureReason(runErr), runErr)
	})
}

// saveLimitSession 把撞上限的运行已经产生的消息存回会话；会话状态和等待对象保持原样。
func saveLimitSession(ctx context.Context, q *dbgen.Queries, storeID uuid.UUID, session dbgen.AiSession, result RunResult, now time.Time) error {
	trimmed := bytes.TrimSpace(result.Messages)
	if session.ID == uuid.Nil || len(trimmed) == 0 || trimmed[0] != '[' || !json.Valid(trimmed) {
		return nil
	}
	if _, err := q.SaveSession(ctx, dbgen.SaveSessionParams{
		Status: session.Status, WaitingFor: session.WaitingFor, Messages: trimmed, UpdatedAt: timestamp(now),
		ID: session.ID, StoreID: storeID,
	}); err != nil {
		return err
	}
	return markDraftFeedback(ctx, q, storeID, result, now)
}

// markDraftFeedback 把这次运行带进模型输入的草稿结果记为已带过；和会话消息在同一个事务里存，消息存下了它们就不再带。
func markDraftFeedback(ctx context.Context, q *dbgen.Queries, storeID uuid.UUID, result RunResult, now time.Time) error {
	if len(result.DraftFeedback) == 0 {
		return nil
	}
	return q.MarkDraftFeedbackDelivered(ctx, dbgen.MarkDraftFeedbackDeliveredParams{StoreID: storeID, Ids: result.DraftFeedback, Now: timestamp(now)})
}

func eventIDs(events []dbgen.AiInboxEvent) []uuid.UUID {
	ids := make([]uuid.UUID, len(events))
	for i, event := range events {
		ids[i] = event.ID
	}
	return ids
}

func validSessionStatus(status string) bool {
	return status == "active" || status == "waiting" || status == "closed"
}

// recordRunEnd 记下一次运行的结束原因：会话上存最近一次（运行记录页显示它），另插一行进 ai_run_ends（后台按它数每天各种结束原因）。
// 和保存会话、改事件状态在同一个事务里。
func recordRunEnd(ctx context.Context, q *dbgen.Queries, session dbgen.AiSession, reason string, now time.Time) error {
	if err := q.SetSessionEndReason(ctx, dbgen.SetSessionEndReasonParams{EndReason: &reason, ID: session.ID, StoreID: session.StoreID}); err != nil {
		return err
	}
	return q.InsertAIRunEnd(ctx, dbgen.InsertAIRunEndParams{
		TenantID: session.TenantID, StoreID: session.StoreID, InboxID: session.InboxID, SessionID: session.ID, EndReason: reason, EndedAt: timestamp(now),
	})
}
