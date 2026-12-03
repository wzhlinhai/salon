package storeai_test

import (
	"testing"
	"time"

	"github.com/wzhlinhai/salon/backend/internal/storeai"
)

func TestScaleLeaseForClockKeepsRealLeaseLength(t *testing.T) {
	original := storeai.LeaseDuration
	t.Cleanup(func() { storeai.LeaseDuration = original })

	storeai.ScaleLeaseForClock(1)
	if storeai.LeaseDuration != 5*time.Minute {
		t.Fatalf("1 倍速不应改租约：%v", storeai.LeaseDuration)
	}
	storeai.ScaleLeaseForClock(12)
	if storeai.LeaseDuration != time.Hour {
		t.Fatalf("12 倍速租约应放大到业务时钟 1 小时（真实 5 分钟）：%v", storeai.LeaseDuration)
	}
}
