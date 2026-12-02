// Package mcpfp 算外部 MCP 工具的指纹：后端核对工具名单，假 MCP 服务（cmd/fakemcp）打印配置，用的是同一个函数。
// 单独成包是为了假服务的二进制不用背上整个 internal/ai 的依赖。
package mcpfp

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
)

// Len 是指纹的十六进制长度。
const Len = 16

// Of 返回一个外部工具的指纹：工具名、说明和参数 schema 规范化（JSON 解码再编码，键排序）后 sha256 的前 Len 位十六进制。
func Of(name, description string, schema any) string {
	raw, err := json.Marshal(schema)
	var normalized any
	if err == nil && json.Unmarshal(raw, &normalized) == nil {
		schema = normalized
	}
	canonical, _ := json.Marshal(struct {
		Name        string `json:"name"`
		Description string `json:"description"`
		Schema      any    `json:"schema"`
	}{name, description, schema})
	sum := sha256.Sum256(canonical)
	return hex.EncodeToString(sum[:])[:Len]
}
