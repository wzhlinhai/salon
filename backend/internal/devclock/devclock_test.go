package devclock_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/wzhlinhai/salon/backend/internal/devclock"
)

// fakeReal 是可手动拨动的"真实时间"。
type fakeReal struct{ now time.Time }

func (f *fakeReal) Now() time.Time { return f.now }

func env(values map[string]string) func(string) string {
	return func(key string) string { return values[key] }
}

func TestClockConvertsStartAndSpeed(t *testing.T) {
	real := &fakeReal{now: time.Date(2026, 12, 2, 20, 0, 0, 0, time.UTC)}
	start := time.Date(2026, 9, 19, 9, 0, 0, 0, time.FixedZone("CST", 8*3600))
	c, err := devclock.New(start, 12, real.Now)
	if err != nil {
		t.Fatal(err)
	}
	if got := c.Now(); !got.Equal(start) {
		t.Fatalf("启动时刻的现在应是起点：%v", got)
	}
	// 真实过 5 分钟，加速 12 倍就是 1 小时。
	real.now = real.now.Add(5 * time.Minute)
	if got, want := c.Now(), start.Add(time.Hour); !got.Equal(want) {
		t.Fatalf("5 分钟 ×12：got %v want %v", got, want)
	}
	// 再过 90 秒，是 18 分钟。
	real.now = real.now.Add(90 * time.Second)
	if got, want := c.Now(), start.Add(time.Hour+18*time.Minute); !got.Equal(want) {
		t.Fatalf("累计：got %v want %v", got, want)
	}
}

func TestClockSpeedOneFollowsRealTime(t *testing.T) {
	real := &fakeReal{now: time.Date(2026, 12, 2, 20, 0, 0, 0, time.UTC)}
	start := time.Date(2026, 9, 19, 9, 0, 0, 0, time.UTC)
	c, err := devclock.New(start, 1, real.Now)
	if err != nil {
		t.Fatal(err)
	}
	real.now = real.now.Add(37 * time.Second)
	if got, want := c.Now(), start.Add(37*time.Second); !got.Equal(want) {
		t.Fatalf("got %v want %v", got, want)
	}
}

func TestNewRejectsBadSpeed(t *testing.T) {
	real := &fakeReal{now: time.Now()} //nolint:forbidigo // 测试
	start := time.Date(2026, 9, 19, 9, 0, 0, 0, time.UTC)
	for _, speed := range []float64{0, -1, devclock.MaxSpeed + 1} {
		if _, err := devclock.New(start, speed, real.Now); err == nil {
			t.Fatalf("加速比 %v 应被拒绝", speed)
		}
	}
}

func TestFromEnvUnsetUsesRealTime(t *testing.T) {
	c, err := devclock.FromEnv(env(map[string]string{"DEV_MODE": "1"}), time.Now)
	if err != nil || c != nil {
		t.Fatalf("没设时钟变量应返回 nil, nil：%v %v", c, err)
	}
	c, err = devclock.FromEnv(env(nil), time.Now)
	if err != nil || c != nil {
		t.Fatalf("什么都没设也一样：%v %v", c, err)
	}
}

func TestFromEnvRefusedOutsideDevMode(t *testing.T) {
	for _, values := range []map[string]string{
		{"DEV_CLOCK_START": "2026-09-19T09:00:00+08:00"},
		{"DEV_CLOCK_SPEED": "12"},
		{"DEV_CLOCK_START": "2026-09-19T09:00:00+08:00", "DEV_CLOCK_SPEED": "12", "DEV_MODE": "0"},
		{"DEV_CLOCK_START": "2026-09-19T09:00:00+08:00", "DEV_CLOCK_SPEED": "12", "DEV_MODE": "true"},
	} {
		c, err := devclock.FromEnv(env(values), time.Now)
		if !errors.Is(err, devclock.ErrNotDevMode) || c != nil {
			t.Fatalf("%v：非开发配置必须拒绝启动：%v %v", values, c, err)
		}
	}
}

func TestFromEnvDevModeBuildsClock(t *testing.T) {
	real := &fakeReal{now: time.Date(2026, 12, 2, 20, 0, 0, 0, time.UTC)}
	c, err := devclock.FromEnv(env(map[string]string{
		"DEV_MODE": "1", "DEV_CLOCK_START": "2026-09-19T09:00:00+08:00", "DEV_CLOCK_SPEED": "12",
	}), real.Now)
	if err != nil || c == nil {
		t.Fatal(c, err)
	}
	if c.Speed() != 12 {
		t.Fatalf("speed %v", c.Speed())
	}
	real.now = real.now.Add(10 * time.Minute)
	want := time.Date(2026, 9, 19, 11, 0, 0, 0, time.FixedZone("CST", 8*3600))
	if got := c.Now(); !got.Equal(want) {
		t.Fatalf("got %v want %v", got, want)
	}
}

func TestFromEnvDefaultsSpeedToOne(t *testing.T) {
	real := &fakeReal{now: time.Date(2026, 12, 2, 20, 0, 0, 0, time.UTC)}
	c, err := devclock.FromEnv(env(map[string]string{"DEV_MODE": "1", "DEV_CLOCK_START": "2026-09-19T09:00:00+08:00"}), real.Now)
	if err != nil || c.Speed() != 1 {
		t.Fatal(c, err)
	}
}

func TestFromEnvRejectsBadValues(t *testing.T) {
	cases := map[string]map[string]string{
		"只设加速比":   {"DEV_MODE": "1", "DEV_CLOCK_SPEED": "12"},
		"起点没有时区":  {"DEV_MODE": "1", "DEV_CLOCK_START": "2026-09-19T09:00:00"},
		"起点不是时间":  {"DEV_MODE": "1", "DEV_CLOCK_START": "明天"},
		"加速比不是数":  {"DEV_MODE": "1", "DEV_CLOCK_START": "2026-09-19T09:00:00+08:00", "DEV_CLOCK_SPEED": "快"},
		"加速比为零":   {"DEV_MODE": "1", "DEV_CLOCK_START": "2026-09-19T09:00:00+08:00", "DEV_CLOCK_SPEED": "0"},
		"加速比为负":   {"DEV_MODE": "1", "DEV_CLOCK_START": "2026-09-19T09:00:00+08:00", "DEV_CLOCK_SPEED": "-3"},
		"加速比超过上限": {"DEV_MODE": "1", "DEV_CLOCK_START": "2026-09-19T09:00:00+08:00", "DEV_CLOCK_SPEED": "1001"},
	}
	for name, values := range cases {
		c, err := devclock.FromEnv(env(values), time.Now)
		if err == nil || c != nil {
			t.Fatalf("%s：应报错：%v %v", name, c, err)
		}
		if errors.Is(err, devclock.ErrNotDevMode) || !strings.Contains(err.Error(), "DEV_CLOCK") {
			t.Fatalf("%s：错误应指明是哪个变量：%v", name, err)
		}
	}
}
