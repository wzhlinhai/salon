package storeai

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/perm"
	"github.com/wzhlinhai/salon/backend/internal/settings"
)

const escalateToStoreName = "escalate_to_store"

// 允许员工个人 AI 升级到门店 AI 的意图枚举；不接受任何自由文字。
var allowedEscalationIntents = map[string]bool{
	"approval_needed":    true,
	"schedule_conflict":  true,
	"unlinked_coupon":    true,
	"closing_anomaly":    true,
	"customer_card_help": true,
}

// 允许升级的对象类别。
var allowedEscalationSubjects = map[string]bool{
	SubjectAppointment:      true,
	SubjectOrder:            true,
	SubjectAftersale:        true,
	SubjectCouponRedemption: true,
	SubjectClosingDay:       true,
	SubjectCard:             true,
}

// 允许的升级结果枚举（门店回调员工对话时使用，不带自由文字）。
var allowedEscalationOutcomes = map[string]string{
	"resolved": "已处理",
	"rejected": "已驳回",
}

// EscalateToStoreInput 是员工个人 AI 向门店 AI 升级的严格结构化入参（零自由文字）。
type EscalateToStoreInput struct {
	Intent      string    `json:"intent"`
	SubjectKind string    `json:"subject_kind"`
	SubjectID   uuid.UUID `json:"subject_id"`
}

// EscalationEnvelope 是写入门店收件箱的结构化升级信封，所有事实均由 Go 从数据库解析。
type EscalationEnvelope struct {
	Intent               string         `json:"intent"`
	SubjectKind          string         `json:"subject_kind"`
	SubjectID            uuid.UUID      `json:"subject_id"`
	Facts                map[string]any `json:"facts"`
	OriginStaffID        uuid.UUID      `json:"origin_staff_id"`
	OriginConversationID uuid.UUID      `json:"origin_conversation_id"`
}

var escalateToStoreTool = ops.Tool{
	Name:        escalateToStoreName,
	Description: "将需要店长或门店处理的事务以纯结构化信封升级给门店 AI（仅传意图枚举和对象编号，禁止自由文字）。",
	Parameters: map[string]any{
		"type":                 "object",
		"additionalProperties": false,
		"required":             []string{"intent", "subject_kind", "subject_id"},
		"properties": map[string]any{
			"intent": map[string]any{
				"type": "string",
				"enum": []string{"approval_needed", "schedule_conflict", "unlinked_coupon", "closing_anomaly", "customer_card_help"},
			},
			"subject_kind": map[string]any{
				"type": "string",
				"enum": []string{SubjectAppointment, SubjectOrder, SubjectAftersale, SubjectCouponRedemption, SubjectClosingDay, SubjectCard},
			},
			"subject_id": map[string]any{
				"type":   "string",
				"format": "uuid",
			},
		},
	},
}

type escalationTool struct {
	tx             func(ctx context.Context, fn func(q *dbgen.Queries) error) error
	tenantID       uuid.UUID
	storeID        uuid.UUID
	staffID        uuid.UUID
	conversationID uuid.UUID
	now            time.Time
}

// parseEscalateArgs 严格解析升级参数：拒绝未知字段（防止模型夹带 note/message/reason 等自由文字）。
func parseEscalateArgs(raw string) (EscalateToStoreInput, error) {
	dec := json.NewDecoder(bytes.NewReader([]byte(strings.TrimSpace(raw))))
	dec.DisallowUnknownFields()
	var in EscalateToStoreInput
	if err := dec.Decode(&in); err != nil {
		return EscalateToStoreInput{}, ops.Rule("升级参数只能包含 intent、subject_kind 和 subject_id，不允许自由文字字段")
	}
	if !allowedEscalationIntents[in.Intent] {
		return EscalateToStoreInput{}, ops.Rule("不支持的升级意图")
	}
	if !allowedEscalationSubjects[in.SubjectKind] || in.SubjectID == uuid.Nil {
		return EscalateToStoreInput{}, ops.Rule("升级对象类别或编号不合法")
	}
	return in, nil
}

func (e escalationTool) call(ctx context.Context, args string) (json.RawMessage, error) {
	in, err := parseEscalateArgs(args)
	if err != nil {
		return nil, err
	}
	subject := Subject{Kind: in.SubjectKind, ID: in.SubjectID}
	var emitted bool
	var envelope EscalationEnvelope
	if err := e.tx(ctx, func(q *dbgen.Queries) error {
		status, err := lockSubject(ctx, q, e.storeID, e.now, subject)
		if err != nil {
			return err
		}
		facts, err := loadEscalationFacts(ctx, q, e.storeID, e.now, subject, status)
		if err != nil {
			return err
		}
		envelope = EscalationEnvelope{
			Intent:               in.Intent,
			SubjectKind:          subject.Kind,
			SubjectID:            subject.ID,
			Facts:                facts,
			OriginStaffID:        e.staffID,
			OriginConversationID: e.conversationID,
		}
		raw, err := json.Marshal(envelope)
		if err != nil {
			return err
		}
		inbox, err := EnsureInbox(ctx, q, e.storeID, nil)
		if err != nil {
			return err
		}
		sourceKey := fmt.Sprintf("escalation:%s:%s:%s:%s", in.Intent, subject.Kind, subject.ID, e.conversationID)
		emitted, err = Emit(ctx, q, e.now, EmitInput{
			TenantID:  e.tenantID,
			StoreID:   e.storeID,
			InboxID:   inbox.ID,
			Kind:      EventStaffEscalation,
			SourceKey: sourceKey,
			Subject:   subject,
			Payload:   raw,
		})
		return err
	}); err != nil {
		return nil, err
	}
	if emitted {
		Wake()
	}
	return json.Marshal(map[string]any{
		"escalated":    true,
		"duplicate":    !emitted,
		"intent":       envelope.Intent,
		"subject_kind": envelope.SubjectKind,
		"subject_id":   envelope.SubjectID,
	})
}

// loadEscalationFacts 仅从数据库解析升级对象的脱敏结构化事实（不含姓名、手机号和任何自由文字）。
func loadEscalationFacts(ctx context.Context, q *dbgen.Queries, storeID uuid.UUID, now time.Time, subject Subject, status string) (map[string]any, error) {
	facts := map[string]any{"status": status}
	switch subject.Kind {
	case SubjectAppointment:
		row, err := q.GetAppointment(ctx, dbgen.GetAppointmentParams{StoreID: storeID, ID: subject.ID})
		if err == nil {
			facts["staff_id"] = row.StaffID
			facts["date"] = row.StartsAt.Time.In(settings.Location).Format(settings.DateLayout)
			facts["starts_at"] = row.StartsAt.Time.In(settings.Location).Format("15:04")
			facts["ends_at"] = row.EndsAt.Time.In(settings.Location).Format("15:04")
		}
	case SubjectOrder:
		row, err := q.GetOrder(ctx, dbgen.GetOrderParams{StoreID: storeID, ID: subject.ID})
		if err == nil {
			facts["business_date"] = row.BusinessDate.Time.Format(settings.DateLayout)
			facts["opened_at"] = row.OpenedAt.Time.In(settings.Location).Format("15:04")
		}
	case SubjectAftersale:
		row, err := q.AftersaleRequestFacts(ctx, dbgen.AftersaleRequestFactsParams{StoreID: storeID, ID: subject.ID})
		if err == nil {
			facts["type"] = row.Type
			facts["order_id"] = row.OrderID
			facts["order_business_date"] = row.OrderBusinessDate.Time.Format(settings.DateLayout)
		}
	case SubjectCouponRedemption:
		row, err := q.GetRedemptionByID(ctx, dbgen.GetRedemptionByIDParams{StoreID: storeID, ID: subject.ID})
		if err == nil {
			facts["platform"] = row.Platform
			facts["redeemed_at"] = row.RedeemedAt.Time.In(settings.Location).Format("15:04")
		}
	case SubjectClosingDay:
		if day, closed, found, err := closingDayBySubject(ctx, q, storeID, now, subject.ID); err == nil && found {
			facts["business_date"] = day.Format(settings.DateLayout)
			facts["closed"] = closed
		}
	case SubjectCard:
		row, err := q.GetCard(ctx, dbgen.GetCardParams{StoreID: storeID, ID: subject.ID})
		if err == nil && row.ExpiresOn.Valid {
			facts["expires_on"] = row.ExpiresOn.Time.Format(settings.DateLayout)
		}
	}
	return facts, nil
}

// handleStaffEscalationEvent 在门店收件箱确定性路由来自员工个人 AI 的升级请求：
// 选当班店长（兜底老板/持权人）创建交办并安排 NextHandover 跟进定时器，全程零模型、零自由文字。
func (r *Runner) handleStaffEscalationEvent(ctx context.Context, in RunInput, event dbgen.AiInboxEvent) (string, error) {
	var env EscalationEnvelope
	if err := json.Unmarshal(event.Payload, &env); err != nil || !allowedEscalationIntents[env.Intent] || !allowedEscalationSubjects[env.SubjectKind] || env.SubjectID == uuid.Nil {
		return "升级事件载荷无效，已跳过", nil
	}
	subject := Subject{Kind: env.SubjectKind, ID: env.SubjectID}
	var assignedTo uuid.UUID
	if err := in.Tx(ctx, func(q *dbgen.Queries) error {
		if _, err := lockSubject(ctx, q, in.StoreID, in.Now, subject); err != nil {
			var ruleErr *ops.RuleError
			if errors.As(err, &ruleErr) {
				return nil
			}
			return err
		}
		day, rules, err := settings.CurrentRules(ctx, q, in.StoreID, in.Now)
		if err != nil {
			return err
		}
		roster, err := loadHandoverStore(ctx, q, in.StoreID, day)
		if err != nil {
			return err
		}
		target, ok := roster.managerTarget(env.OriginStaffID)
		if !ok {
			target, ok = roster.ownerTarget(env.OriginStaffID)
		}
		if !ok {
			if staffList, err := roster.activeStaffWithPermission(ctx, q, perm.BookingManage); err == nil && len(staffList) > 0 {
				target, ok = staffList[0], true
			}
		}
		if !ok {
			return nil
		}
		assignedTo = target
		dueAt := in.Now.Add(time.Duration(rules.AIHandoverRemindMinutes()) * time.Minute)
		req, err := CreateRequest(ctx, q, in.Now, CreateRequestInput{
			StoreID:   in.StoreID,
			ToStaffID: target,
			Kind:      "review",
			Subject:   subject,
			Options:   []string{"resolved", "rejected"},
			DueAt:     &dueAt,
		})
		if err != nil {
			return err
		}
		followPayload, err := json.Marshal(map[string]any{
			"request_id":             req.ID,
			"origin_staff_id":        env.OriginStaffID,
			"origin_conversation_id": env.OriginConversationID,
		})
		if err != nil {
			return err
		}
		_, err = ScheduleFollowUp(ctx, q, in.Now, in.Inbox, subject, dueAt, followPayload)
		return err
	}); err != nil {
		return "", err
	}
	if assignedTo == uuid.Nil {
		return "升级事件无可用处理人，已跳过", nil
	}
	return fmt.Sprintf("升级请求（%s）已转交店长/负责人处理", env.Intent), nil
}

// NotifyEscalationResolved 在门店处理完升级请求后，向发起员工的原对话发送纯结构化回调事件（仅含枚举结果，无自由文字）。
func NotifyEscalationResolved(ctx context.Context, q *dbgen.Queries, now time.Time, tenantID, storeID, originStaffID, originConversationID uuid.UUID, subject Subject, outcome string) error {
	if _, ok := allowedEscalationOutcomes[outcome]; !ok {
		return ErrInvalidAnswer
	}
	if subject.Empty() || !subject.Valid() || originConversationID == uuid.Nil {
		return ErrInvalidEvent
	}
	conv, err := q.GetAIConversationByID(ctx, dbgen.GetAIConversationByIDParams{StoreID: storeID, ID: originConversationID})
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && (conv.ArchivedAt.Valid || conv.StaffID != originStaffID)) {
		return nil
	}
	if err != nil {
		return err
	}
	inbox, err := EnsureInbox(ctx, q, storeID, &originStaffID)
	if err != nil {
		return err
	}
	payload, err := json.Marshal(map[string]any{
		"subject_kind": subject.Kind,
		"subject_id":   subject.ID,
		"outcome":      outcome,
	})
	if err != nil {
		return err
	}
	_, err = Emit(ctx, q, now, EmitInput{
		TenantID:  tenantID,
		StoreID:   storeID,
		InboxID:   inbox.ID,
		Kind:      EventEscalationResolved,
		SourceKey: fmt.Sprintf("escalation_resolved:%s:%s:%s:%s", subject.Kind, subject.ID, originConversationID, outcome),
		Subject:   Subject{Kind: SubjectAIConversation, ID: originConversationID},
		Payload:   payload,
	})
	return err
}

func escalationResolvedNote(event dbgen.AiInboxEvent) string {
	var payload struct {
		SubjectKind string `json:"subject_kind"`
		Outcome     string `json:"outcome"`
	}
	if json.Unmarshal(event.Payload, &payload) != nil {
		return "门店已处理升级请求"
	}
	label := allowedEscalationOutcomes[payload.Outcome]
	if label == "" {
		label = "已处理"
	}
	return fmt.Sprintf("门店升级请求（%s）%s", payload.SubjectKind, label)
}
