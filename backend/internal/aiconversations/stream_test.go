package aiconversations_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/aiconversations"
)

func TestStreamDeliversToSubscribersOfThatConversationInOrder(t *testing.T) {
	id, other := uuid.New(), uuid.New()
	events, cancel := aiconversations.SubscribeStream(id)
	defer cancel()
	elsewhere, cancelOther := aiconversations.SubscribeStream(other)
	defer cancelOther()
	aiconversations.PublishStream(id, aiconversations.StreamEvent{Kind: aiconversations.StreamDelta, Text: "一"})
	aiconversations.PublishStream(id, aiconversations.StreamEvent{Kind: aiconversations.StreamTool, Text: "查"})
	aiconversations.PublishStreamDone(id, aiconversations.StreamDoneInfo{})
	for _, want := range []aiconversations.StreamEvent{
		{Kind: aiconversations.StreamDelta, Text: "一"}, {Kind: aiconversations.StreamTool, Text: "查"}, {Kind: aiconversations.StreamDone},
	} {
		select {
		case got := <-events:
			if got != want {
				t.Fatalf("event = %+v, want %+v", got, want)
			}
		case <-time.After(time.Second):
			t.Fatalf("no event, want %+v", want)
		}
	}
	select {
	case got := <-elsewhere:
		t.Fatalf("another conversation's subscriber got %+v", got)
	default:
	}
}

// 取消后不再收到事件，通道被关闭；重复取消不出错；没人订阅时发送什么都不做。
func TestStreamCancelStopsDeliveryAndPublishWithoutSubscribersIsHarmless(t *testing.T) {
	id := uuid.New()
	aiconversations.PublishStream(id, aiconversations.StreamEvent{Kind: aiconversations.StreamDelta, Text: "没人听"})
	aiconversations.PublishStreamDone(id, aiconversations.StreamDoneInfo{})
	events, cancel := aiconversations.SubscribeStream(id)
	cancel()
	cancel()
	aiconversations.PublishStream(id, aiconversations.StreamEvent{Kind: aiconversations.StreamDelta, Text: "晚了"})
	select {
	case got, open := <-events:
		if open {
			t.Fatalf("event = %+v after cancel, want a closed channel", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the channel was not closed by cancel")
	}
}

// 订阅者不读、缓冲满了：发送不阻塞，这个订阅被关掉（订阅者读到通道关闭就退回轮询），别的订阅者不受影响。
func TestStreamPublishNeverBlocksOnASlowSubscriber(t *testing.T) {
	id := uuid.New()
	slow, cancelSlow := aiconversations.SubscribeStream(id)
	defer cancelSlow()
	fast, cancelFast := aiconversations.SubscribeStream(id)
	defer cancelFast()
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		for range 10000 {
			aiconversations.PublishStream(id, aiconversations.StreamEvent{Kind: aiconversations.StreamDelta, Text: "x"})
			select {
			case <-fast:
			default:
			}
		}
	}()
	select {
	case <-finished:
	case <-time.After(5 * time.Second):
		go func() {
			for range slow {
			}
		}()
		t.Fatal("PublishStream blocked on a subscriber that never reads")
	}
	received := 0
	for range slow {
		received++
	}
	if received == 0 || received >= 10000 {
		t.Fatalf("slow subscriber received %d events, want its buffer drained and then a closed channel", received)
	}
}

func nextEvent(t *testing.T, events <-chan aiconversations.StreamEvent) aiconversations.StreamEvent {
	t.Helper()
	select {
	case got, open := <-events:
		if !open {
			t.Fatal("channel closed")
		}
		return got
	case <-time.After(time.Second):
		t.Fatal("no event")
		return aiconversations.StreamEvent{}
	}
}

func assertNoEvent(t *testing.T, events <-chan aiconversations.StreamEvent) {
	t.Helper()
	select {
	case got := <-events:
		t.Fatalf("unexpected event %+v", got)
	default:
	}
}

// 晚到的订阅者先收到一条 delta（已发的全部文字）和一条 plan（最新清单），再接实时事件。
func TestStreamLateSubscriberGetsTextSoFarAndLatestPlan(t *testing.T) {
	id := uuid.New()
	publish := func(kind, text string) {
		aiconversations.PublishStream(id, aiconversations.StreamEvent{Kind: kind, Text: text})
	}
	publish(aiconversations.StreamDelta, "你")
	publish(aiconversations.StreamTool, "查")
	publish(aiconversations.StreamDelta, "好")
	publish(aiconversations.StreamDelta, "的")
	publish(aiconversations.StreamPlan, `{"items":[1]}`)
	publish(aiconversations.StreamPlan, `{"items":[2]}`)
	events, cancel := aiconversations.SubscribeStream(id)
	defer cancel()
	if got := nextEvent(t, events); got != (aiconversations.StreamEvent{Kind: aiconversations.StreamDelta, Text: "好的"}) {
		t.Fatalf("first event = %+v, want all text so far", got)
	}
	if got := nextEvent(t, events); got != (aiconversations.StreamEvent{Kind: aiconversations.StreamPlan, Text: `{"items":[2]}`}) {
		t.Fatalf("second event = %+v, want the latest plan", got)
	}
	assertNoEvent(t, events)
	publish(aiconversations.StreamDelta, "吗")
	if got := nextEvent(t, events); got.Text != "吗" {
		t.Fatalf("live event = %+v", got)
	}
}

// reset 清掉已记的文字和清单；done 之后整个状态丢掉；只有文字没有清单时只补一条 delta。
func TestStreamResetClearsAndDoneDropsTheReplayState(t *testing.T) {
	id := uuid.New()
	publish := func(kind, text string) {
		aiconversations.PublishStream(id, aiconversations.StreamEvent{Kind: kind, Text: text})
	}
	publish(aiconversations.StreamDelta, "旧")
	publish(aiconversations.StreamPlan, `{"items":[1]}`)
	publish(aiconversations.StreamReset, "")
	publish(aiconversations.StreamDelta, "新")
	events, cancel := aiconversations.SubscribeStream(id)
	if got := nextEvent(t, events); got.Text != "新" {
		t.Fatalf("after reset first event = %+v, want only the new text", got)
	}
	assertNoEvent(t, events)
	cancel()
	aiconversations.PublishStreamDone(id, aiconversations.StreamDoneInfo{})
	events, cancel = aiconversations.SubscribeStream(id)
	defer cancel()
	assertNoEvent(t, events)
}

// 补发和实时事件之间不漏不重：一边不停发，一边订阅，订阅者收到的文字拼起来必须正好是全部发出的文字。
func TestStreamReplayAndLiveEventsHaveNoGapAndNoDuplicate(t *testing.T) {
	for round := range 20 {
		id := uuid.New()
		const total = 200
		var want strings.Builder
		for i := range total {
			fmt.Fprintf(&want, "[%d]", i)
		}
		started, subscribed := make(chan struct{}), make(chan struct{})
		go func() {
			for i := range total {
				aiconversations.PublishStream(id, aiconversations.StreamEvent{Kind: aiconversations.StreamDelta, Text: fmt.Sprintf("[%d]", i)})
				time.Sleep(20 * time.Microsecond) // 发得慢一点，订阅时才真有事件在发
				if i == round {
					close(started)
				}
			}
			<-subscribed
			aiconversations.PublishStreamDone(id, aiconversations.StreamDoneInfo{})
		}()
		<-started
		events, cancel := aiconversations.SubscribeStream(id)
		close(subscribed)
		var got strings.Builder
	read:
		for {
			select {
			case event, open := <-events:
				if !open {
					t.Fatal("subscription closed")
				}
				if event.Kind == aiconversations.StreamDone {
					break read
				}
				got.WriteString(event.Text)
			case <-time.After(5 * time.Second):
				t.Fatal("no done")
			}
		}
		cancel()
		if got.String() != want.String() {
			t.Fatalf("round %d: received text differs from published text (len %d vs %d)", round, got.Len(), want.Len())
		}
	}
}

// 调工具之前的话是过渡语，不进最终回答：晚到的订阅者只收到最近一次工具之后的文字。
func TestStreamToolEventClearsTheReplayedText(t *testing.T) {
	id := uuid.New()
	publish := func(kind, text string) {
		aiconversations.PublishStream(id, aiconversations.StreamEvent{Kind: kind, Text: text})
	}
	publish(aiconversations.StreamDelta, "我先查一下")
	publish(aiconversations.StreamTool, "查业绩")
	publish(aiconversations.StreamDelta, "结果")
	events, cancel := aiconversations.SubscribeStream(id)
	defer cancel()
	if got := nextEvent(t, events); got != (aiconversations.StreamEvent{Kind: aiconversations.StreamDelta, Text: "结果"}) {
		t.Fatalf("first event = %+v, want only the text after the last tool", got)
	}
	assertNoEvent(t, events)
	aiconversations.PublishStreamDone(id, aiconversations.StreamDoneInfo{})
}

// 模型端（ai.StreamKind）和分发端（aiconversations.Stream*）两套事件名靠字符串对接，必须一一相等。
func TestStreamKindsMatchBetweenTheModelAndTheHub(t *testing.T) {
	for _, pair := range [][2]string{
		{string(ai.StreamDelta), aiconversations.StreamDelta},
		{string(ai.StreamTool), aiconversations.StreamTool},
		{string(ai.StreamReset), aiconversations.StreamReset},
		{string(ai.StreamChoices), aiconversations.StreamChoices},
		{string(ai.StreamCard), aiconversations.StreamCard},
	} {
		if pair[0] != pair[1] {
			t.Errorf("ai kind %q != hub kind %q", pair[0], pair[1])
		}
	}
}

// 晚到的订阅者补发的文字和清单带这一轮的 run_id。
func TestStreamSnapshotForLateSubscriberCarriesRunID(t *testing.T) {
	id := uuid.New()
	aiconversations.PublishStream(id, aiconversations.StreamEvent{Kind: aiconversations.StreamDelta, Text: "半句", RunID: "run-1"})
	aiconversations.PublishStream(id, aiconversations.StreamEvent{Kind: aiconversations.StreamPlan, Text: `{"items":[]}`, RunID: "run-1"})
	events, cancel := aiconversations.SubscribeStream(id)
	defer cancel()
	for _, kind := range []string{aiconversations.StreamDelta, aiconversations.StreamPlan} {
		if got := nextEvent(t, events); got.Kind != kind || got.RunID != "run-1" {
			t.Fatalf("snapshot event = %+v, want a %s of run-1", got, kind)
		}
	}
	aiconversations.PublishStreamDone(id, aiconversations.StreamDoneInfo{RunID: "run-1"})
}
