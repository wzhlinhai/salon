package orders_test

import (
	"testing"

	"github.com/wzhlinhai/salon/backend/internal/optest"
)

func TestPerformanceOthersRange(t *testing.T) { checkOthersRange(t, "list_performance") }
func TestGuestVisitOthersRange(t *testing.T)  { checkOthersRange(t, "list_guest_visits") }
func TestCommissionOthersRange(t *testing.T)  { checkOthersRange(t, "list_commissions") }

// checkOthersRange：只有本人范围的调用人指名别人得到规则错误，指名自己照常返回自己的记录。
func checkOthersRange(t *testing.T, operation string) {
	t.Helper()
	s := open(t)
	s.commissionScheme("10")
	mine, token := s.Hire("本人", "098", "others-range", s.Role("发型师"))
	other, _ := s.Hire("别人", "097", "others-range-other", s.Role("发型师"))
	line := s.performanceLine(100)
	line.Staff[0].StaffID = mine
	s.paid(s.customerOrder(line), payment("cash", "100"))
	app := optest.New(t, s.Pool)
	self := s.MustCaller(token)
	for _, ch := range app.Channels() {
		t.Run(ch.Name, func(t *testing.T) {
			args := commissionArgs(s.Now())
			args["staff_id"] = other
			denied := ch.Call(t, self, operation, args)
			if denied.Status != 409 || denied.Detail() != "只能查看自己的记录" {
				t.Fatal(denied)
			}
			args["staff_id"] = mine
			own := ch.Call(t, self, operation, args)
			if own.Status != 200 || len(own.Body["entries"].([]any)) == 0 {
				t.Fatal(own)
			}
		})
	}
}
