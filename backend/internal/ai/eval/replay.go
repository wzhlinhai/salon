package eval

import (
	"fmt"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/ai/cassette"
	"github.com/wzhlinhai/salon/backend/internal/ops"
)

// Cassette 是按用例和调用顺序保存的模型响应，用于离线重放。
type Cassette = cassette.Cassette

// CaseRecording 是一条用例的全部模型响应、当时的符号引用和指纹。
type CaseRecording = cassette.CaseRecording

// RecordedCall 是一次模型响应的回放校验信息和内容。
type RecordedCall = cassette.RecordedCall

// Recorder 把每个用例的模型响应记录下来。
type Recorder struct {
	inner *cassette.Recorder
}

// NewRecorder 返回一个空的记录器。
func NewRecorder() *Recorder { return &Recorder{inner: cassette.NewRecorder()} }

// Model 返回包在 inner 外面的记录模型；用例和 fixture 提供提示词、fixture 指纹和符号引用。
func (r *Recorder) Model(c Case, f *Fixture, inner ai.Model) ai.Model {
	return r.inner.Model(c.ID, f.Refs, promptFingerprint(f, c.Role), f.Fingerprint, inner)
}

// Cassette 返回记录好的回放文件。
func (r *Recorder) Cassette(caseFileHash string) *Cassette {
	return r.inner.Cassette(caseFileHash)
}

// Replay 按用例 id 和调用顺序重放一份 cassette。
type Replay struct {
	cassette *Cassette
}

// NewReplay 返回一份 cassette 的重放器。
func NewReplay(c *Cassette) *Replay { return &Replay{cassette: c} }

// Model 返回一条用例的重放模型；用例和 fixture 用于校验提示词、fixture 指纹并映射 ID。
func (r *Replay) Model(c Case, f *Fixture) ai.Model {
	return newReplayModel(c.ID, r.cassette.Cases[c.ID], f.Refs, promptFingerprint(f, c.Role), f.Fingerprint)
}

func newReplayModel(caseID string, recording CaseRecording, currentRefs map[string]string, promptHash, fingerprint string) *cassette.ReplayModel {
	return cassette.NewReplayModel(caseID, recording, currentRefs, replayConfigError(caseID, recording, promptHash, fingerprint), rewriteDraftID)
}

func replayConfigError(caseID string, recording CaseRecording, promptHash, fingerprint string) error {
	if recording.PromptHash != promptHash {
		return fmt.Errorf("replay cassette %s: 提示词指纹不一致（录制 %s，当前 %s）", caseID, shortFingerprint(recording.PromptHash), shortFingerprint(promptHash))
	}
	if recording.Fingerprint != fingerprint {
		return fmt.Errorf("replay cassette %s: fixture 指纹不一致（录制 %s，当前 %s）", caseID, shortFingerprint(recording.Fingerprint), shortFingerprint(fingerprint))
	}
	return nil
}

func rewriteDraftID(toolName string, args any, messages []ai.Message) any {
	if toolName == "update_draft_params" {
		if draft := lastDraft(messages); draft != nil {
			if object, ok := args.(map[string]any); ok {
				object["id"] = draft["id"]
			}
		}
	}
	return args
}

// LoadCassette 读取一份 cassette JSON 文件。
func LoadCassette(path string) (*Cassette, error) { return cassette.Load(path) }

// SaveCassette 写出一份 cassette JSON 文件。
func SaveCassette(path string, c *Cassette) error { return cassette.Save(path, c) }

func toolNames(tools []ops.Tool) []string { return cassette.ToolNames(tools) }

func cloneRefs(refs map[string]string) map[string]string { return cassette.CloneRefs(refs) }

func shortFingerprint(value string) string {
	if len(value) > 12 {
		return value[:12]
	}
	return value
}
