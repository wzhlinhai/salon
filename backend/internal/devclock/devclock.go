// Package devclock 提供只在开发配置下生效的加速测试时钟（工单 #429 营业日彩排）。
//
// 服务启动时记下真实启动时刻 t0，之后"现在" = DEV_CLOCK_START + (真实现在 − t0) × DEV_CLOCK_SPEED。
// 生产配置下设了这两个变量，服务拒绝启动（FromEnv 返回 ErrNotDevMode），不会悄悄忽略。
package devclock

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
)

const (
	// EnvDevMode 是开发开关：值为 1 才认下面两个变量；dev.sh 给后端设了它，生产环境不设。
	EnvDevMode = "DEV_MODE"
	// EnvStart 是时钟起点，RFC 3339 且必须带时区，例如 2026-09-20T09:00:00+08:00。
	EnvStart = "DEV_CLOCK_START"
	// EnvSpeed 是加速比，大于 0 且不超过 MaxSpeed 的数；不设为 1。
	EnvSpeed = "DEV_CLOCK_SPEED"
	// MaxSpeed 是加速比上限，免得误设成天文数字。
	MaxSpeed = 1000
)

// ErrNotDevMode 表示设了时钟变量，却没有开发开关。
var ErrNotDevMode = errors.New("DEV_CLOCK_START/DEV_CLOCK_SPEED 只能在开发配置（DEV_MODE=1）下设置；生产环境不得设置")

// Clock 把真实时间换算成加速后的"现在"。
type Clock struct {
	start  time.Time
	speed  float64
	anchor time.Time
	real   func() time.Time
}

// New 返回时钟：real() 此刻的读数是起点 t0，之后按 speed 倍推进。
func New(start time.Time, speed float64, real func() time.Time) (*Clock, error) {
	if start.IsZero() {
		return nil, errors.New("时钟起点不能为空")
	}
	if math.IsNaN(speed) || speed <= 0 || speed > MaxSpeed {
		return nil, fmt.Errorf("加速比必须大于 0 且不超过 %d", MaxSpeed)
	}
	return &Clock{start: start, speed: speed, anchor: real(), real: real}, nil
}

// Now 返回加速后的当前时刻。
func (c *Clock) Now() time.Time {
	elapsed := c.real().Sub(c.anchor)
	return c.start.Add(time.Duration(float64(elapsed) * c.speed))
}

// Speed 返回加速比。
func (c *Clock) Speed() float64 { return c.speed }

// Start 返回时钟起点。
func (c *Clock) Start() time.Time { return c.start }

// FromEnv 按环境变量建时钟；两个时钟变量都没设返回 nil, nil（用真实时间）。
// 设了变量但 DEV_MODE 不是 1、起点缺失或格式不对、加速比不合法，都返回错误。
func FromEnv(getenv func(string) string, real func() time.Time) (*Clock, error) {
	startRaw := strings.TrimSpace(getenv(EnvStart))
	speedRaw := strings.TrimSpace(getenv(EnvSpeed))
	if startRaw == "" && speedRaw == "" {
		return nil, nil
	}
	if getenv(EnvDevMode) != "1" {
		return nil, ErrNotDevMode
	}
	if startRaw == "" {
		return nil, fmt.Errorf("%s 需要同时设置 %s", EnvSpeed, EnvStart)
	}
	start, err := time.Parse(time.RFC3339, startRaw)
	if err != nil {
		return nil, fmt.Errorf("%s 要写成带时区的 RFC 3339（例如 2026-09-20T09:00:00+08:00）: %w", EnvStart, err)
	}
	speed := 1.0
	if speedRaw != "" {
		speed, err = strconv.ParseFloat(speedRaw, 64)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", EnvSpeed, err)
		}
	}
	c, err := New(start, speed, real)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", EnvSpeed, err)
	}
	return c, nil
}
