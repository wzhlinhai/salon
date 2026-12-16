package orders

import (
	"context"

	"github.com/wzhlinhai/salon/backend/internal/booking"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/perm"
)

// openAppointmentOrder 在同一事务里开单并把预约标为完成、关联到这张单。
// 两个动作按各自原本的权限限制检查：开单用开单权限，完成预约用预约权限（可能是本人范围）。
func openAppointmentOrder(ctx context.Context, env ops.Env, in *OpenAppointmentOrderInput) (*Order, error) {
	orderEnv := env
	orderEnv.Grant = env.Caller.Grant(perm.OrderCreate)
	order, err := openOrder(ctx, orderEnv, &OpenOrderInput{
		CustomerID: &in.CustomerID, Gender: in.Gender, Designated: in.Designated, Items: in.Items,
	})
	if err != nil {
		return nil, err
	}
	bookingEnv := env
	bookingEnv.Grant = env.Caller.Grant(perm.BookingManage)
	if _, err := booking.CompleteAppointment(ctx, bookingEnv, &booking.CompleteAppointmentInput{ID: in.AppointmentID, OrderID: &order.ID}); err != nil {
		return nil, err
	}
	return getOrder(ctx, orderEnv, &GetOrderInput{ID: order.ID})
}
