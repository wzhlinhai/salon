package staff

import (
	"context"
	"sync/atomic"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/ops"
)

var deactivateHook atomic.Pointer[func(context.Context, ops.Env, uuid.UUID) error]

// OnDeactivate 登记停用员工时同一事务内要做的收尾，由依赖 staff 的业务包在注册时调用，避免 staff 反向依赖它们。
// 钩子在 deactivate_staff 锁员工行之前执行，失败则整个停用回滚；只在启动时登记。只允许一个使用者（现在是 rotation），
// 后一次登记会替换前一次；第二个业务包要用时改成按顺序全部执行。
func OnDeactivate(h func(ctx context.Context, env ops.Env, staffID uuid.UUID) error) {
	deactivateHook.Store(&h)
}
