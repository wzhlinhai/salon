package ai

import (
	"encoding/base64"
	"slices"
	"strings"

	openai "github.com/openai/openai-go/v2"
)

// AttachmentPrefix 是对话附件放进模型历史时的固定开头：员工随一句话发的图片和文件，紧跟在那句话后面另起一条 user 消息。
// 它不是员工说的话：不当「当前请求」，也不算直接执行的授权。
const AttachmentPrefix = "【附件】"

// imageTokens 是估算上下文时一张图片算多少 token。
const imageTokens = 1500

// IsAttachment 判断一条消息是不是对话附件。
func IsAttachment(m Message) bool {
	return m.Role == RoleUser && strings.HasPrefix(m.Content, AttachmentPrefix)
}

// hasImages 报告这段历史里有没有随消息发给模型的图片。
func hasImages(messages []Message) bool {
	return slices.ContainsFunc(messages, func(m Message) bool { return len(m.Images) > 0 })
}

// userMessage 把一条 user 消息转成请求格式；没有图片时和以前一样是纯文字，有图片时图片按 data URI 跟在文字后面。
func userMessage(m Message) openai.ChatCompletionMessageParamUnion {
	if len(m.Images) == 0 {
		return openai.UserMessage(m.Content)
	}
	parts := []openai.ChatCompletionContentPartUnionParam{openai.TextContentPart(m.Content)}
	for _, image := range m.Images {
		parts = append(parts, openai.ImageContentPart(openai.ChatCompletionContentPartImageImageURLParam{
			URL: "data:" + image.MediaType + ";base64," + base64.StdEncoding.EncodeToString(image.Data),
		}))
	}
	return openai.UserMessage(parts)
}
