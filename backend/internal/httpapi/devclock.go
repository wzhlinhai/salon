package httpapi

import (
	"net/http"
	"time"

	"github.com/labstack/echo/v5"

	"github.com/wzhlinhai/salon/backend/internal/devclock"
)

// DevClockPath 是开发时钟的只读查询路径；只有 Config.DevClock 非空（开发模式设了时钟）时才注册。
const DevClockPath = "/dev/clock"

type devClockResponse struct {
	Now   string  `json:"now"`
	Speed float64 `json:"speed"`
}

// registerDevClock 让营业日彩排脚本读到后端业务时钟的当前时刻和倍速，据此换算自己的等待。
// 没有开发时钟时不注册，生产环境访问这个路径得到 404。
func registerDevClock(e *echo.Echo, clock *devclock.Clock) {
	if clock == nil {
		return
	}
	e.GET(DevClockPath, func(c *echo.Context) error {
		return c.JSON(http.StatusOK, devClockResponse{Now: clock.Now().Format(time.RFC3339Nano), Speed: clock.Speed()})
	})
}
