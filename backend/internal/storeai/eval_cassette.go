package storeai

import (
	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/ai/cassette"
)

// EvalCassette 是门店 AI 评测按用例和调用顺序保存的模型响应。
type EvalCassette = cassette.Cassette

// EvalCaseRecording 是一条用例的全部模型响应和录制时的符号引用。
type EvalCaseRecording = cassette.CaseRecording

// EvalRecordedCall 是一次模型调用的回放校验信息和响应。
type EvalRecordedCall = cassette.RecordedCall

// EvalRecorder 记录每个用例的模型调用。
type EvalRecorder struct {
	inner *cassette.Recorder
}

// NewEvalRecorder 返回一个空的记录器。
func NewEvalRecorder() *EvalRecorder { return &EvalRecorder{inner: cassette.NewRecorder()} }

// Model 把 inner 包成记录模型。
func (r *EvalRecorder) Model(caseID string, refs map[string]string, inner ai.Model) ai.Model {
	return r.inner.Model(caseID, refs, "", "", inner)
}

// Cassette 返回记录好的 cassette。
func (r *EvalRecorder) Cassette(caseFileHash string) *EvalCassette {
	return r.inner.Cassette(caseFileHash)
}

// EvalReplay 按用例 id 和调用顺序重放 cassette。
type EvalReplay struct {
	cassette *EvalCassette
}

// NewEvalReplay 返回一份 cassette 的重放器。
func NewEvalReplay(c *EvalCassette) *EvalReplay { return &EvalReplay{cassette: c} }

// Model 返回一条用例的重放模型；currentRefs 用于把录制时的 ID 换成本次 fixture 的 ID。
func (r *EvalReplay) Model(caseID string, currentRefs map[string]string) ai.Model {
	return cassette.NewReplayModel(caseID, r.cassette.Cases[caseID], currentRefs, nil, nil)
}

// LoadEvalCassette 读取一份 cassette JSON 文件。
func LoadEvalCassette(path string) (*EvalCassette, error) { return cassette.Load(path) }

// SaveEvalCassette 写出一份 cassette JSON 文件。
func SaveEvalCassette(path string, c *EvalCassette) error { return cassette.Save(path, c) }
