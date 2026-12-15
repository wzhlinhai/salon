// Package cassette 提供离线评测模型响应的录制与重放。
package cassette

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/ops"
)

// Cassette 是按用例和调用顺序保存的模型响应，用于离线重放。
type Cassette struct {
	Version      int    `json:"version"`
	CaseFileHash string `json:"case_file_hash"`
	// Model 是录制时的模型名，回放时用它查单价；旧录像没有这一项。
	Model string                   `json:"model,omitempty"`
	Cases map[string]CaseRecording `json:"cases"`
}

// CaseRecording 是一条用例的全部模型响应、当时的符号引用和可选指纹。
type CaseRecording struct {
	PromptHash  string            `json:"prompt_hash,omitempty"`
	Fingerprint string            `json:"fixture_fingerprint,omitempty"`
	Refs        map[string]string `json:"refs,omitempty"`
	Calls       []RecordedCall    `json:"calls"`
}

// RecordedCall 是一次模型响应的回放校验信息和内容。
type RecordedCall struct {
	Messages int         `json:"messages"`
	Tools    []string    `json:"tools,omitempty"`
	System   string      `json:"system,omitempty"`
	Users    []string    `json:"users,omitempty"`
	Response *ai.Message `json:"response,omitempty"`
	// Usage 是这次响应的模型用量；旧录像没有这一项，回放时用量为空。
	Usage *ai.Usage `json:"usage,omitempty"`
	Error string    `json:"error,omitempty"`
}

// ToolArgRewriter 在重放工具调用前按历史消息调整已解码的参数对象。
type ToolArgRewriter func(toolName string, args any, messages []ai.Message) any

// Recorder 把每个用例的模型响应记录下来。
type Recorder struct {
	mu    sync.Mutex
	model string
	cases map[string]*CaseRecording
}

// NewRecorder 返回一个空的记录器。
func NewRecorder() *Recorder { return &Recorder{cases: map[string]*CaseRecording{}} }

// Model 返回包在 inner 外面的记录模型。
func (r *Recorder) Model(caseID string, refs map[string]string, promptHash, fingerprint string, inner ai.Model) ai.Model {
	return &recordingModel{
		recorder: r, caseID: caseID, inner: inner,
		refs: CloneRefs(refs), promptHash: promptHash, fingerprint: fingerprint,
	}
}

// Cassette 返回记录好的回放文件。
func (r *Recorder) Cassette(caseFileHash string) *Cassette {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := &Cassette{Version: 1, CaseFileHash: caseFileHash, Model: r.model, Cases: map[string]CaseRecording{}}
	for id, recording := range r.cases {
		out.Cases[id] = *recording
	}
	return out
}

type recordingModel struct {
	recorder    *Recorder
	caseID      string
	inner       ai.Model
	refs        map[string]string
	promptHash  string
	fingerprint string
}

func (m *recordingModel) Chat(ctx context.Context, messages []ai.Message, tools []ops.Tool) (ai.Message, error) {
	message, err := m.inner.Chat(ctx, messages, tools)
	system, users := messageContents(messages)
	record := RecordedCall{Messages: len(messages), Tools: ToolNames(tools), System: system, Users: users}
	if err != nil {
		record.Error = err.Error()
	} else {
		copied := message
		record.Response = &copied
		record.Usage = message.Usage
	}
	m.recorder.mu.Lock()
	if name := ai.ModelName(m.inner); name != ai.UnknownModelName {
		m.recorder.model = name
	}
	recording := m.recorder.cases[m.caseID]
	if recording == nil {
		recording = &CaseRecording{PromptHash: m.promptHash, Fingerprint: m.fingerprint, Refs: CloneRefs(m.refs)}
		m.recorder.cases[m.caseID] = recording
	}
	recording.Calls = append(recording.Calls, record)
	m.recorder.mu.Unlock()
	return message, err
}

// ReplayModel 按录制顺序重放一条用例的模型调用，并校验提示词、工具列表与消息内容。
type ReplayModel struct {
	caseID      string
	recording   CaseRecording
	rewrite     map[string]string
	configErr   error
	rewriteTool ToolArgRewriter
	call        int
	err         error
}

// NewReplayModel 构造一条用例的重放模型；currentRefs 用于把录制时的 ID 换成本次 fixture 的 ID。
func NewReplayModel(caseID string, recording CaseRecording, currentRefs map[string]string, configErr error, rewriteTool ToolArgRewriter) *ReplayModel {
	rewrite := map[string]string{}
	for key, oldID := range recording.Refs {
		if newID, ok := currentRefs[key]; ok && oldID != newID {
			rewrite[oldID] = newID
		}
	}
	return &ReplayModel{
		caseID: caseID, recording: recording, rewrite: rewrite,
		configErr: configErr, rewriteTool: rewriteTool,
	}
}

// Chat 返回下一条录制响应，若调用次数、消息或工具列表不符则报错。
func (m *ReplayModel) Chat(_ context.Context, messages []ai.Message, tools []ops.Tool) (ai.Message, error) {
	if m.configErr != nil {
		m.err = m.configErr
		return ai.Message{}, m.err
	}
	if m.call >= len(m.recording.Calls) {
		m.err = fmt.Errorf("replay cassette %s: 模型调用了 %d 次，录制只有 %d 次", m.caseID, m.call+1, len(m.recording.Calls))
		return ai.Message{}, m.err
	}
	record := m.recording.Calls[m.call]
	m.call++
	if record.Messages != len(messages) {
		m.err = fmt.Errorf("replay cassette %s 第 %d 次调用：消息数 %d，录制为 %d", m.caseID, m.call, len(messages), record.Messages)
		return ai.Message{}, m.err
	}
	if names := ToolNames(tools); !slices.Equal(names, record.Tools) {
		m.err = fmt.Errorf("replay cassette %s 第 %d 次调用：工具列表 %v，录制为 %v", m.caseID, m.call, names, record.Tools)
		return ai.Message{}, m.err
	}
	system, users := messageContents(messages)
	if system != rewriteText(record.System, m.rewrite) {
		m.err = fmt.Errorf("replay cassette %s 第 %d 次调用：system 消息不一致", m.caseID, m.call)
		return ai.Message{}, m.err
	}
	recordedUsers := make([]string, len(record.Users))
	for i, user := range record.Users {
		recordedUsers[i] = rewriteText(user, m.rewrite)
	}
	if !slices.Equal(users, recordedUsers) {
		m.err = fmt.Errorf("replay cassette %s 第 %d 次调用：user 消息不一致", m.caseID, m.call)
		return ai.Message{}, m.err
	}
	if record.Error != "" {
		m.err = errors.New(record.Error)
		return ai.Message{}, m.err
	}
	if record.Response == nil {
		m.err = fmt.Errorf("replay cassette %s 第 %d 次调用没有响应", m.caseID, m.call)
		return ai.Message{}, m.err
	}
	message, err := rewriteMessage(*record.Response, m.rewrite, messages, m.rewriteTool)
	if err != nil {
		m.err = fmt.Errorf("replay cassette %s 第 %d 次调用：%w", m.caseID, m.call, err)
		return ai.Message{}, m.err
	}
	message.Usage = record.Usage
	return message, nil
}

// Finish 校验录制中的所有调用都已被消耗完且未出错。
func (m *ReplayModel) Finish() error {
	if m.err != nil {
		return m.err
	}
	if m.call != len(m.recording.Calls) {
		return fmt.Errorf("replay cassette %s: 录制有 %d 次调用，实际只用了 %d 次", m.caseID, len(m.recording.Calls), m.call)
	}
	return nil
}

// Load 读取一份 cassette JSON 文件。
func Load(path string) (*Cassette, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var c Cassette
	if err := json.Unmarshal(raw, &c); err != nil {
		return nil, fmt.Errorf("parse cassette %s: %w", path, err)
	}
	if c.Version != 1 {
		return nil, fmt.Errorf("不支持 cassette 版本 %d", c.Version)
	}
	return &c, nil
}

// Save 写出一份 cassette JSON 文件。
func Save(path string, c *Cassette) error {
	raw, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	return os.WriteFile(path, raw, 0o644)
}

// ToolNames 返回按名称排序的工具名列表。
func ToolNames(tools []ops.Tool) []string {
	out := make([]string, len(tools))
	for i, tool := range tools {
		out[i] = tool.Name
	}
	sort.Strings(out)
	return out
}

// CloneRefs 返回 refs 的浅拷贝。
func CloneRefs(refs map[string]string) map[string]string {
	out := make(map[string]string, len(refs))
	maps.Copy(out, refs)
	return out
}

func messageContents(messages []ai.Message) (string, []string) {
	var system string
	users := []string{}
	for _, message := range messages {
		switch message.Role {
		case ai.RoleSystem:
			if system == "" {
				system = message.Content
			}
		case ai.RoleUser:
			users = append(users, message.Content)
		}
	}
	return system, users
}

func rewriteText(text string, rewrite map[string]string) string {
	if len(rewrite) == 0 {
		return text
	}
	pairs := make([]string, 0, len(rewrite)*2)
	for oldID, newID := range rewrite {
		pairs = append(pairs, oldID, newID)
	}
	return strings.NewReplacer(pairs...).Replace(text)
}

func rewriteMessage(message ai.Message, rewrite map[string]string, messages []ai.Message, rewriteTool ToolArgRewriter) (ai.Message, error) {
	if len(message.ToolCalls) == 0 {
		return message, nil
	}
	out := message
	out.ToolCalls = make([]ai.ToolCall, len(message.ToolCalls))
	copy(out.ToolCalls, message.ToolCalls)
	for i, call := range out.ToolCalls {
		var args any
		if err := json.Unmarshal([]byte(call.Arguments), &args); err != nil {
			return ai.Message{}, fmt.Errorf("工具 %s 参数不是合法 JSON：%w", call.Name, err)
		}
		args = rewriteValue(args, rewrite)
		if rewriteTool != nil {
			args = rewriteTool(call.Name, args, messages)
		}
		raw, err := json.Marshal(args)
		if err != nil {
			return ai.Message{}, fmt.Errorf("工具 %s 参数无法重新编码：%w", call.Name, err)
		}
		out.ToolCalls[i].Arguments = string(raw)
	}
	return out, nil
}

func rewriteValue(value any, rewrite map[string]string) any {
	switch v := value.(type) {
	case string:
		if replaced, ok := rewrite[v]; ok {
			return replaced
		}
		return v
	case []any:
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = rewriteValue(item, rewrite)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(v))
		for key, item := range v {
			out[key] = rewriteValue(item, rewrite)
		}
		return out
	default:
		return value
	}
}
