package settings_test

import (
	"testing"

	"github.com/wzhlinhai/salon/backend/internal/settings"
)

func TestCardSelectionSettings(t *testing.T) {
	assertChoiceSetting(t, choiceSettingSpec{
		key:           settings.KeyCardSelection,
		label:         "选卡规则",
		options:       []settings.ChoiceOption{{Value: "manual", Label: "手动选卡"}, {Value: "by_discount", Label: "按折扣率"}, {Value: "by_balance", Label: "按余额"}},
		def:           "manual",
		newVal:        "by_balance",
		invalidDetail: "选卡规则的做法无效",
		fromSnapshot:  settings.Rules.CardSelection,
	})
}
