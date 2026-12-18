package closing

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/wzhlinhai/salon/backend/internal/audit"
	"github.com/wzhlinhai/salon/backend/internal/closingguard"
	"github.com/wzhlinhai/salon/backend/internal/daterange"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/perm"
	"github.com/wzhlinhai/salon/backend/internal/settings"
)

// Register 声明日结、封账和撤销封账操作。
func Register(r *ops.Registry) {
	ops.Register(r, ops.Operation[DayInput, SystemFigures]{Name: "preview_day_close", Summary: "预览一个营业日的系统应收和对账汇总", Kind: ops.Read, Permission: perm.ClosingDaily, AI: ops.AIDirect, Handle: previewDayClose})
	ops.Register(r, ops.Operation[CloseDayInput, DayClose]{Name: "close_day", Summary: "日结并保存系统快照与实际到账差异", Kind: ops.Write, Permission: perm.ClosingDaily, AI: ops.AIDraft, RiskTier: ops.TierStandard, Handle: closeDay})
	ops.Register(r, ops.Operation[CloseDayInput, SealResult]{Name: "close_and_seal_day", Summary: "保存这一天的日结并立即封账，一起成功或一起失败", Kind: ops.Write, Permission: perm.ClosingDaily, AlsoRequires: []ops.Permission{perm.ClosingSeal}, AI: ops.AINone, Handle: closeAndSealDay})
	ops.Register(r, ops.Operation[DayInput, DayCloseDetail]{Name: "get_day_close", Summary: "查看某天的当前日结和历史版本", Kind: ops.Read, Permission: perm.ClosingDaily, AI: ops.AIDirect, Handle: getDayClose})
	ops.Register(r, ops.Operation[ListDayClosesInput, DayCloseList]{Name: "list_day_closes", Summary: "按营业日范围查看日结及封账状态", Kind: ops.Read, Permission: perm.ClosingDaily, AI: ops.AIDirect, Handle: listDayCloses})
	ops.Register(r, ops.Operation[DayInput, SealResult]{Name: "seal_day", Summary: "按日期顺序封账", Kind: ops.Write, Permission: perm.ClosingSeal, AI: ops.AIDraft, HighRisk: true, Preview: previewSealDay, Handle: sealDay})
	ops.Register(r, ops.Operation[UnsealDayInput, SealResult]{Name: "unseal_day", Summary: "撤销最后一个封账日并记录原因", Kind: ops.Write, Permission: perm.ClosingUnseal, AI: ops.AIDraft, HighRisk: true, Preview: previewUnsealDay, Handle: unsealDay})
}

// ListDayClosesInput 是日结列表的营业日范围。
type ListDayClosesInput struct {
	DateFrom string `json:"date_from" format:"date"`
	DateTo   string `json:"date_to" format:"date"`
}

func parseDay(s string) (time.Time, error) {
	day, err := time.Parse(settings.DateLayout, s)
	if err != nil {
		// rule-untested: 日期字段由 schema format=date 在调用前校验
		return time.Time{}, ops.Rule("营业日格式无效")
	}
	return day, nil
}

func currentDay(ctx context.Context, env ops.Env) (time.Time, error) {
	return settings.BusinessDate(ctx, env.Q, env.Caller.StoreID, env.Now)
}

func previewDayClose(ctx context.Context, env ops.Env, in *DayInput) (*SystemFigures, error) {
	day, err := parseDay(in.Date)
	if err != nil {
		return nil, err
	}
	return systemFigures(ctx, env, day)
}

func closeDay(ctx context.Context, env ops.Env, in *CloseDayInput) (*DayClose, error) {
	day, err := parseDay(in.Date)
	if err != nil {
		return nil, err
	}
	if err := env.Q.LockClosing(ctx, env.Caller.StoreID); err != nil {
		return nil, err
	}
	today, err := currentDay(ctx, env)
	if err != nil {
		return nil, err
	}
	if !day.Before(today) {
		return nil, ops.Rule("只能日结今天以前的营业日")
	}
	sealed, err := closingguard.SealedThrough(ctx, env.Q, env.Caller.StoreID)
	if err != nil {
		return nil, err
	}
	if sealed != nil && !day.After(*sealed) {
		return nil, ops.Rule("该营业日已封账（" + day.Format(settings.DateLayout) + "）")
	}
	system, err := systemFigures(ctx, env, day)
	if err != nil {
		return nil, err
	}
	diffs := differences(system, in)
	systemJSON, err := json.Marshal(system)
	if err != nil {
		return nil, err
	}
	diffJSON, err := json.Marshal(diffs)
	if err != nil {
		return nil, err
	}
	version, err := env.Q.NextDayCloseVersion(ctx, dbgen.NextDayCloseVersionParams{StoreID: env.Caller.StoreID, BusinessDate: pgDate(day)})
	if err != nil {
		return nil, err
	}
	note := trimNote(in.Note)
	row, err := env.Q.AddDayClose(ctx, dbgen.AddDayCloseParams{TenantID: env.Caller.TenantID, StoreID: env.Caller.StoreID, BusinessDate: pgDate(day), Version: version, System: systemJSON, Differences: diffJSON, CashCounted: in.CashCounted, UnionpayActual: in.UnionpayActual, WechatActual: in.WechatActual, AlipayActual: in.AlipayActual, Note: note, CreatedBy: env.Caller.StaffID})
	if err != nil {
		return nil, err
	}
	out, err := viewDayClose(row)
	if err != nil {
		return nil, err
	}
	if err := audit.Record(ctx, env, "close_day", audit.DayCloseTarget(row.ID), nil, out); err != nil {
		return nil, err
	}
	return out, nil
}

// closeAndSealDay 在同一事务里保存今天的日结版本并紧接着封账；后面任何一步失败，日结版本也不留下。
func closeAndSealDay(ctx context.Context, env ops.Env, in *CloseDayInput) (*SealResult, error) {
	if _, err := closeDay(ctx, env, in); err != nil {
		return nil, err
	}
	return sealDay(ctx, env, &DayInput{Date: in.Date})
}

func trimNote(note *string) *string {
	if note == nil {
		return nil
	}
	trimmed := strings.TrimSpace(*note)
	if trimmed == "" {
		return nil
	}
	return &trimmed
}

func getDayClose(ctx context.Context, env ops.Env, in *DayInput) (*DayCloseDetail, error) {
	day, err := parseDay(in.Date)
	if err != nil {
		return nil, err
	}
	rows, err := env.Q.ListDayCloseVersions(ctx, dbgen.ListDayCloseVersionsParams{StoreID: env.Caller.StoreID, BusinessDate: pgDate(day)})
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, ops.ErrNotFound
	}
	versions := make([]DayClose, 0, len(rows))
	for _, row := range rows {
		view, err := viewDayClose(row)
		if err != nil {
			return nil, err
		}
		versions = append(versions, *view)
	}
	return &DayCloseDetail{Current: versions[0], Versions: versions}, nil
}

// CurrentDayClose 返回一个营业日当前版本的日结；没有日结时 ok 为 false。
func CurrentDayClose(ctx context.Context, env ops.Env, day time.Time) (*DayClose, bool, error) {
	rows, err := env.Q.ListCurrentDayCloses(ctx, dbgen.ListCurrentDayClosesParams{StoreID: env.Caller.StoreID, DateFrom: pgDate(day), DateTo: pgDate(day)})
	if err != nil {
		return nil, false, err
	}
	if len(rows) == 0 {
		return nil, false, nil
	}
	view, err := viewDayClose(rows[0])
	if err != nil {
		return nil, false, err
	}
	return view, true, nil
}

func listDayCloses(ctx context.Context, env ops.Env, in *ListDayClosesInput) (*DayCloseList, error) {
	query, err := daterange.Parse(env.Caller, perm.ClosingDaily, in.DateFrom, in.DateTo, nil, 0)
	if err != nil {
		return nil, err
	}
	sealed, err := closingguard.SealedThrough(ctx, env.Q, env.Caller.StoreID)
	if err != nil {
		return nil, err
	}
	businessDays, err := businessDaysIn(ctx, env, query.From, query.To)
	if err != nil {
		return nil, err
	}
	rows, err := env.Q.ListCurrentDayCloses(ctx, dbgen.ListCurrentDayClosesParams{StoreID: env.Caller.StoreID, DateFrom: pgDate(query.From), DateTo: pgDate(query.To)})
	if err != nil {
		return nil, err
	}
	out := &DayCloseList{SealedThrough: dateValue(sealed), BusinessDays: businessDays, Items: []DayCloseListItem{}}
	for _, row := range rows {
		day := row.BusinessDate.Time
		diffs, err := decodeDifferences(row.Differences)
		if err != nil {
			return nil, err
		}
		out.Items = append(out.Items, DayCloseListItem{ID: row.ID, BusinessDate: day.Format(settings.DateLayout), Version: row.Version, Differences: diffs, CashCounted: row.CashCounted, UnionpayActual: row.UnionpayActual, WechatActual: row.WechatActual, AlipayActual: row.AlipayActual, Note: row.Note, Sealed: sealed != nil && !day.After(*sealed), CreatedAt: row.CreatedAt.Time})
	}
	return out, nil
}

// checkSeal 是封账的全部检查，返回要封的日和当前已封到的日；lock 为真时先锁封账，预览不锁。
func checkSeal(ctx context.Context, env ops.Env, in *DayInput, lock bool) (time.Time, *time.Time, error) {
	day, err := parseDay(in.Date)
	if err != nil {
		return day, nil, err
	}
	if lock {
		if err := env.Q.LockClosing(ctx, env.Caller.StoreID); err != nil {
			return day, nil, err
		}
	}
	today, err := currentDay(ctx, env)
	if err != nil {
		return day, nil, err
	}
	if !day.Before(today) {
		return day, nil, ops.Rule("只能封今天以前的营业日")
	}
	sealed, err := closingguard.SealedThrough(ctx, env.Q, env.Caller.StoreID)
	if err != nil {
		return day, nil, err
	}
	if sealed != nil && !day.Equal(sealed.AddDate(0, 0, 1)) {
		return day, nil, ops.Rule("只能按日期顺序封账，下一个封账日是 " + sealed.AddDate(0, 0, 1).Format(settings.DateLayout))
	}
	open, err := env.Q.OpenOrdersThrough(ctx, dbgen.OpenOrdersThroughParams{StoreID: env.Caller.StoreID, ThroughDate: pgDate(day)})
	if err != nil {
		return day, nil, err
	}
	if len(open) > 0 {
		ids := make([]string, len(open))
		for i, id := range open {
			ids[i] = id.String()
		}
		return day, nil, ops.Rule("有未结账的挂单，请先处理：" + strings.Join(ids, ", "))
	}
	versions, err := env.Q.ListDayCloseVersions(ctx, dbgen.ListDayCloseVersionsParams{StoreID: env.Caller.StoreID, BusinessDate: pgDate(day)})
	if err != nil {
		return day, nil, err
	}
	if len(versions) == 0 {
		businessDays, err := businessDaysIn(ctx, env, day, day)
		if err != nil {
			return day, nil, err
		}
		if len(businessDays) > 0 {
			return day, nil, ops.Rule("请先日结 " + day.Format(settings.DateLayout))
		}
	} else {
		current, err := viewDayClose(versions[0])
		if err != nil {
			return day, nil, err
		}
		system, err := systemFigures(ctx, env, day)
		if err != nil {
			return day, nil, err
		}
		storedJSON, err := json.Marshal(current.System)
		if err != nil {
			return day, nil, err
		}
		currentJSON, err := json.Marshal(system)
		if err != nil {
			return day, nil, err
		}
		if !bytes.Equal(storedJSON, currentJSON) {
			return day, nil, ops.Rule("日结后当天账目有变化，请重新日结")
		}
	}
	return day, sealed, nil
}

func sealDay(ctx context.Context, env ops.Env, in *DayInput) (*SealResult, error) {
	day, sealed, err := checkSeal(ctx, env, in, true)
	if err != nil {
		return nil, err
	}
	previous := pgtype.Date{}
	if sealed != nil {
		previous = pgDate(*sealed)
	}
	event, err := env.Q.AddClosingEvent(ctx, dbgen.AddClosingEventParams{TenantID: env.Caller.TenantID, StoreID: env.Caller.StoreID, BusinessDate: pgDate(day), PreviousThrough: previous, Kind: "seal", ActorID: env.Caller.StaffID, At: pgtype.Timestamptz{Time: env.Now, Valid: true}})
	if err != nil {
		return nil, err
	}
	if err := env.Q.SetStoreSealing(ctx, dbgen.SetStoreSealingParams{TenantID: env.Caller.TenantID, StoreID: env.Caller.StoreID, SealedThrough: pgDate(day)}); err != nil {
		return nil, err
	}
	out := &SealResult{SealedThrough: dateValue(&day), EventID: event.ID, BusinessDate: day.Format(settings.DateLayout), Kind: "seal"}
	if err := audit.Record(ctx, env, "seal_day", audit.ClosingTarget(event.ID), nil, out); err != nil {
		return nil, err
	}
	return out, nil
}

// checkUnseal 是撤销封账的全部检查，返回清理后的原因、要撤的封账日和撤后封到的日；lock 为真时先锁封账，预览不锁。
func checkUnseal(ctx context.Context, env ops.Env, in *UnsealDayInput, lock bool) (string, time.Time, pgtype.Date, error) {
	reason := strings.TrimSpace(in.Reason)
	if reason == "" || len([]rune(reason)) > 200 {
		return reason, time.Time{}, pgtype.Date{}, ops.Rule("请填写不超过200字的撤销封账原因")
	}
	if lock {
		if err := env.Q.LockClosing(ctx, env.Caller.StoreID); err != nil {
			return reason, time.Time{}, pgtype.Date{}, err
		}
	}
	sealed, err := closingguard.SealedThrough(ctx, env.Q, env.Caller.StoreID)
	if err != nil {
		return reason, time.Time{}, pgtype.Date{}, err
	}
	if sealed == nil {
		return reason, time.Time{}, pgtype.Date{}, ops.Rule("当前没有封账")
	}
	day := *sealed
	sealEvent, err := env.Q.LatestSealEvent(ctx, dbgen.LatestSealEventParams{StoreID: env.Caller.StoreID, BusinessDate: pgDate(day)})
	if err != nil {
		return reason, day, pgtype.Date{}, err
	}
	return reason, day, sealEvent.PreviousThrough, nil
}

func unsealDay(ctx context.Context, env ops.Env, in *UnsealDayInput) (*SealResult, error) {
	reason, day, previous, err := checkUnseal(ctx, env, in, true)
	if err != nil {
		return nil, err
	}
	next := pgtype.Date{}
	if previous.Valid {
		next = previous
	}
	event, err := env.Q.AddClosingEvent(ctx, dbgen.AddClosingEventParams{TenantID: env.Caller.TenantID, StoreID: env.Caller.StoreID, BusinessDate: pgDate(day), Kind: "unseal", Reason: &reason, ActorID: env.Caller.StaffID, At: pgtype.Timestamptz{Time: env.Now, Valid: true}})
	if err != nil {
		return nil, err
	}
	if err := env.Q.SetStoreSealing(ctx, dbgen.SetStoreSealingParams{TenantID: env.Caller.TenantID, StoreID: env.Caller.StoreID, SealedThrough: next}); err != nil {
		return nil, err
	}
	var through *time.Time
	if previous.Valid {
		through = &previous.Time
	}
	out := &SealResult{SealedThrough: dateValue(through), EventID: event.ID, BusinessDate: day.Format(settings.DateLayout), Kind: "unseal"}
	if err := audit.Record(ctx, env, "unseal_day", audit.ClosingTarget(event.ID), nil, out); err != nil {
		return nil, err
	}
	return out, nil
}

func viewDayClose(row dbgen.DayClose) (*DayClose, error) {
	var system SystemFigures
	if err := json.Unmarshal(row.System, &system); err != nil {
		return nil, err
	}
	diffs, err := decodeDifferences(row.Differences)
	if err != nil {
		return nil, err
	}
	return &DayClose{ID: row.ID, BusinessDate: row.BusinessDate.Time.Format(settings.DateLayout), Version: row.Version, System: system, Differences: diffs, CashCounted: row.CashCounted, UnionpayActual: row.UnionpayActual, WechatActual: row.WechatActual, AlipayActual: row.AlipayActual, Note: row.Note, CreatedBy: row.CreatedBy, CreatedAt: row.CreatedAt.Time}, nil
}

func decodeDifferences(raw []byte) ([]MethodDifference, error) {
	var diffs []MethodDifference
	if err := json.Unmarshal(raw, &diffs); err != nil {
		return nil, err
	}
	return diffs, nil
}

func dateValue(day *time.Time) *string {
	if day == nil {
		return nil
	}
	out := day.Format(settings.DateLayout)
	return &out
}
