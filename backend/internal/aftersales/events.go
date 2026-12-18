package aftersales

import (
	"context"
	"encoding/json"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/inboxevent"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/settings"
)

func aftersaleSubject(id uuid.UUID) inboxevent.Subject {
	return inboxevent.Subject{Kind: inboxevent.SubjectAftersale, ID: id}
}

// emitAftersaleEvent 往门店收件箱写一条售后单事件。payload 只有编号和结构化字段，
// 不放顾客姓名、手机号和人写的原因原文；原单服务员工从原单的服务行取。
func emitAftersaleEvent(ctx context.Context, env ops.Env, row dbgen.Aftersale, kind, sourceKey string) error {
	order, err := env.Q.GetOrder(ctx, dbgen.GetOrderParams{StoreID: env.Caller.StoreID, ID: row.OrderID})
	if err != nil {
		return err
	}
	serviceStaff, err := env.Q.OrderServiceStaff(ctx, dbgen.OrderServiceStaffParams{StoreID: env.Caller.StoreID, OrderID: row.OrderID})
	if err != nil {
		return err
	}
	if serviceStaff == nil {
		serviceStaff = []uuid.UUID{}
	}
	body, err := json.Marshal(map[string]any{
		"aftersale_id":        row.ID,
		"order_id":            row.OrderID,
		"type":                row.Type,
		"status":              row.Status,
		"order_business_date": order.BusinessDate.Time.Format(settings.DateLayout),
		"service_staff_ids":   serviceStaff,
		"created_by":          row.CreatedBy,
	})
	if err != nil {
		return err
	}
	inbox, err := inboxevent.EnsureInbox(ctx, env.Q, env.Caller.StoreID, nil)
	if err != nil {
		return err
	}
	emitted, err := inboxevent.Emit(ctx, env.Q, env.Now, inboxevent.EmitInput{
		TenantID: env.Caller.TenantID, StoreID: env.Caller.StoreID, InboxID: inbox.ID,
		Kind: kind, SourceKey: sourceKey, Subject: aftersaleSubject(row.ID), Payload: body,
	})
	if err != nil {
		return err
	}
	if emitted {
		env.AfterCommit(inboxevent.Wake)
	}
	return nil
}

func emitAftersaleCreated(ctx context.Context, env ops.Env, row dbgen.Aftersale) error {
	return emitAftersaleEvent(ctx, env, row, inboxevent.EventAftersaleCreated, "aftersale_created:"+row.ID.String())
}

// emitAftersaleResolved 先撤掉这张售后单未处理的交办、提醒和跟进，再写已处理事件。
func emitAftersaleResolved(ctx context.Context, env ops.Env, row dbgen.Aftersale) error {
	if err := inboxevent.ResolveSubject(ctx, env.Q, env.Now, env.Caller.StoreID, aftersaleSubject(row.ID)); err != nil {
		return err
	}
	return emitAftersaleEvent(ctx, env, row, inboxevent.EventAftersaleResolved, "aftersale_resolved:"+row.ID.String())
}
