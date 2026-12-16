package slotfill

import (
	"encoding/json"
	"slices"

	"github.com/google/uuid"
)

// StoredFillCard 是随助手消息保存的卡片，只有内嵌的 FillCard 给前端。
type StoredFillCard struct {
	FillCard
	legacy  bool
	Payload json.RawMessage `json:"payload,omitempty" hidden:"true"`
}

// DecodeCard 按出卡工具读取旧消息。旧卡即使不是开单也可能带空 slots。
func DecodeCard(raw json.RawMessage) (StoredFillCard, error) {
	var c StoredFillCard
	if err := json.Unmarshal(raw, &c); err != nil {
		return c, err
	}
	if c.Payload == nil {
		var old map[string]json.RawMessage
		if err := json.Unmarshal(raw, &old); err != nil {
			return c, err
		}
		c.legacy = true
		c.Payload = old[codecs[c.Op].legacy]
	}
	return c, nil
}

// LegacyChoice 在 ApplySelections 成功后判断该路径是否刚从旧卡候选中选出。
func (c *StoredFillCard) LegacyChoice(path string) bool {
	return c != nil && c.legacy && slices.ContainsFunc(c.Fields, func(f FillField) bool { return f.Path == path })
}

// Targets 让每个工具只开放实际可选的路径。摘要键单独指定，避免带入叫法、手机号和备注。
type Targets struct {
	refs   map[string]**uuid.UUID
	ids    map[string]string
	gender *string
}

// ID 绑定可选编号，key 非空时也写入模型摘要。
func (t *Targets) ID(path, key string, id **uuid.UUID) {
	t.refs[path] = id
	if key != "" && *id != nil {
		t.ids[key] = (*id).String()
	}
}

// Ref 绑定载荷中已有的引用。
func (t *Targets) Ref(path, key string, r *FillRef) {
	if r != nil {
		t.ID(path, key, &r.ID)
	}
}

// Gender 绑定性别选项，只有开单摘要需要带入性别。
func (t *Targets) Gender(value *string, summarize bool) {
	t.gender = value
	if summarize && (*value == "male" || *value == "female") {
		t.ids["gender"] = *value
	}
}

type codec struct {
	legacy string
	decode func(json.RawMessage) (any, Targets, error)
}

var codecs = map[string]codec{}

// RegisterCard 仅在填槽工具包初始化时调用。历史摘要只依赖这里的解码器，无需依赖业务操作包。
func RegisterCard[T any](op, legacy string, bind func(*T, *Targets)) {
	if _, exists := codecs[op]; exists {
		panic("重复的点选工具 " + op)
	}
	codecs[op] = codec{legacy, func(raw json.RawMessage) (any, Targets, error) {
		var s T
		t := Targets{refs: map[string]**uuid.UUID{}, ids: map[string]string{}}
		if err := json.Unmarshal(raw, &s); err != nil {
			return nil, t, err
		}
		bind(&s, &t)
		return &s, t, nil
	}}
}

// SelectedIDs 只提取已确定的编号和枚举，损坏或未知工具的卡片不进入模型历史。
func (c StoredFillCard) SelectedIDs() map[string]string {
	handler, ok := codecs[c.Op]
	if !ok {
		return nil
	}
	_, t, err := handler.decode(c.Payload)
	if err != nil {
		return nil
	}
	return t.ids
}

// ApplySelections 要求每个待选路径恰好出现一次，全部匹配后才替换载荷。
func (c *StoredFillCard) ApplySelections(picks map[string]string) bool {
	handler, ok := codecs[c.Op]
	if !ok || len(picks) != len(c.Fields) {
		return false
	}
	slots, t, err := handler.decode(c.Payload)
	if err != nil {
		return false
	}
	seen := map[string]bool{}
	for _, f := range c.Fields {
		value, ok := picks[f.Path]
		if !ok || seen[f.Path] {
			return false
		}
		seen[f.Path] = true
		valid := false
		for _, candidate := range f.Candidates {
			if candidate.ID == value {
				valid = true
				break
			}
		}
		if !valid {
			return false
		}
		if f.Path == "gender" && t.gender != nil && (value == "female" || value == "male") {
			*t.gender = value
			continue
		}
		target := t.refs[f.Path]
		id, err := uuid.Parse(value)
		if target == nil || err != nil {
			return false
		}
		*target = &id
	}
	raw, err := json.Marshal(slots)
	if err != nil {
		return false
	}
	c.Payload = raw
	return true
}
