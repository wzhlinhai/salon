package closing

import (
	"context"

	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/settings"
)

const noSealText = "未封账"

func sealedText(through string) string {
	if through == "" {
		return noSealText
	}
	return "封到 " + through
}

// previewSealDay 复用 checkSeal 的全部检查（只读不锁），列出营业日和封账状态的前后。
func previewSealDay(ctx context.Context, env ops.Env, in *DayInput) (any, error) {
	day, sealed, err := checkSeal(ctx, env, in, false)
	if err != nil {
		return nil, err
	}
	before := ""
	if sealed != nil {
		before = sealed.Format(settings.DateLayout)
	}
	date := day.Format(settings.DateLayout)
	return ops.NewPreview("封账营业日 "+date,
		ops.Row("营业日", date),
		ops.Row("封账状态", ops.Move(sealedText(before), sealedText(date)))), nil
}

// previewUnsealDay 复用 checkUnseal 的全部检查（只读不锁），列出被撤的营业日和封账状态的前后。
func previewUnsealDay(ctx context.Context, env ops.Env, in *UnsealDayInput) (any, error) {
	reason, day, previous, err := checkUnseal(ctx, env, in, false)
	if err != nil {
		return nil, err
	}
	date := day.Format(settings.DateLayout)
	after := ""
	if previous.Valid {
		after = previous.Time.Format(settings.DateLayout)
	}
	return ops.NewPreview("撤销营业日 "+date+" 的封账",
		ops.Row("营业日", date),
		ops.Row("封账状态", ops.Move(sealedText(date), sealedText(after))),
		ops.Row("原因", reason)), nil
}
