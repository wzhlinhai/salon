package ai

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
)

// ErrStopped 表示员工点了停止：这次提问不再往下做，已经办完的照样交回（见 Chat.Ask）。
var ErrStopped = errors.New("员工停止了这次回答")

// Steer 是一次回答进行中员工补充的话：Messages 接到历史末尾，DraftIDs 是员工这时点了「修改」的草稿。
type Steer struct {
	Messages []Message
	DraftIDs []uuid.UUID
}

// WithStop 设置停止信号：stop 关闭后，正在进行的模型调用、数据分析和浏览立即中断，正在执行的业务操作做完为止，之后不再继续。
func (c *Chat) WithStop(stop <-chan struct{}) *Chat {
	c.stop = stop
	return c
}

// WithSteer 设置每次调模型前取员工中途补充的话的函数；nil 表示不接。
func (c *Chat) WithSteer(steer func(ctx context.Context) (Steer, error)) *Chat {
	c.steer = steer
	return c
}

// WithAuthorization 设置哪些 user 消息算员工本轮的授权原话（直接执行只认它们）；nil 时和 WithRequestFilter 的判断一样。
func (c *Chat) WithAuthorization(authorized func(Message) bool) *Chat {
	c.authorized = authorized
	return c
}

// StopContext 返回 stop 关闭时以 ErrStopped 取消的 ctx；用完要调返回的函数释放。
func StopContext(ctx context.Context, stop <-chan struct{}) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancelCause(ctx)
	if stop != nil {
		select {
		case <-stop:
			// 已经停止的同步取消，调用方马上就看得到。
			cancel(ErrStopped)
		default:
		}
		go func() {
			select {
			case <-stop:
				cancel(ErrStopped)
			case <-ctx.Done():
			}
		}()
	}
	return ctx, func() { cancel(context.Canceled) }
}

// Stopped 报告 ctx 是不是因为员工点了停止而取消。
func Stopped(ctx context.Context) bool { return errors.Is(context.Cause(ctx), ErrStopped) }

// uninterrupted 的取消和期限取自 base，值（追踪等）取自 Context：写操作不因员工点停止而停在半路。
type uninterrupted struct {
	context.Context
	base context.Context
}

func (u uninterrupted) Deadline() (time.Time, bool) { return u.base.Deadline() }
func (u uninterrupted) Done() <-chan struct{}       { return u.base.Done() }
func (u uninterrupted) Err() error                  { return u.base.Err() }
