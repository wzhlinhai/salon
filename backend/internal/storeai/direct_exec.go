package storeai

import (
	"context"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/aidirect"
)

// NewDirectClassifier 把 Classify 接成员工对话直接执行用的分类器（ADR-0014）：只放行模型给出 allow 且引用的原话通过代码核对的；
// 其余（模型拦下、没有员工的话、模型不可用）都不放行，原因告诉模型，由调用方改为起草。分类器自己的判断和模型调用照常记进 ai_classifier_checks。
func NewDirectClassifier(tx ClassifyTx, model ai.Model, tenantID, storeID, inboxID uuid.UUID, now time.Time) aidirect.Classifier {
	return func(ctx context.Context, req aidirect.ClassifyRequest) (aidirect.Verdict, error) {
		result, err := Classify(ctx, tx, model, ClassifyInput{
			TenantID: tenantID, StoreID: storeID, InboxID: inboxID, Tool: req.Operation, Args: req.Arguments, Now: now,
			DirectExecution: true, StaffWords: req.StaffWords, Target: req.Target,
		})
		if err != nil {
			return aidirect.Verdict{}, err
		}
		return aidirect.Verdict{Allowed: result.Decision == ClassifierAllow, Reason: result.Reason, Quote: result.Quote, Source: result.Source}, nil
	}
}
