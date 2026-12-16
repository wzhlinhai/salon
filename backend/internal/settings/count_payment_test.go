package settings_test

import (
	"testing"

	"github.com/wzhlinhai/salon/backend/internal/settings"
)

func TestCountPaymentSettings(t *testing.T) {
	assertChoiceSetting(t, choiceSettingSpec{
		key:           settings.KeyCardCountOrder,
		label:         "扣次顺序",
		options:       []settings.ChoiceOption{{Value: "paid_first", Label: "先扣购买次数"}, {Value: "gift_first", Label: "先扣赠送次数"}},
		def:           "paid_first",
		newVal:        "gift_first",
		invalidDetail: "扣次顺序的做法无效",
		fromSnapshot:  settings.Rules.CardCountOrder,
	})
}
