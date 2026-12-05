// Package analysis 是数据分析隔离执行器（ADR-0016）的协议和后端客户端：
// 后端把 CSV 文件和一段 Python 代码经 unix socket 交给常驻的执行器容器（cmd/analysisexec），拿回退出码、输出和图。
// 这个包只用标准库，执行器的静态二进制也引用它，保证两边用同一套上限。
package analysis

import (
	"bytes"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

// 输入和输出的上限，客户端和执行器各检查一遍。
const (
	MaxFiles       = 20        // 一次最多交给执行器的文件数
	MaxFileBytes   = 20 << 20  // 单个文件大小
	MaxTotalBytes  = 50 << 20  // 所有文件合计大小
	MaxCodeBytes   = 100 << 10 // 代码大小
	MaxOutputBytes = 16 << 10  // 返回给调用者的输出（stdout 和 stderr 合计，含说明）
	MaxImages      = 4         // 返回的图张数
	MaxImageBytes  = 1 << 20   // 单张图大小
)

// ErrUnavailable 表示执行器连不上或没有正常应答：调用者应当告诉用户分析暂时不可用。
var ErrUnavailable = errors.New("数据分析执行器不可用")

// ErrInvalidInput 表示交给执行器的文件或代码超出上限、文件名不合规。
var ErrInvalidInput = errors.New("数据分析输入不合规")

var fileName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// MaxImageNameBytes 是图名的长度上限。
const MaxImageNameBytes = 64

// ValidImageName 报告图名能不能原样返回：不超过 64 字节、合法 UTF-8、不含路径分隔符、控制字符和 Unicode 格式字符（如从右到左覆盖 U+202E；中文名可以）。
func ValidImageName(name string) bool {
	if name == "" || len(name) > MaxImageNameBytes || !utf8.ValidString(name) || strings.ContainsAny(name, `/\`) {
		return false
	}
	return !strings.ContainsFunc(name, func(r rune) bool { return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) })
}

// Image 是运行时在工作目录下生成的一张 PNG 图。
type Image struct {
	Name string `json:"name"`
	PNG  []byte `json:"png"`
}

// Result 是一次运行的结果。进程被信号杀死时 ExitCode 为 -1；超过墙钟期限的 TimedOut 为 true。
// 脚本非零退出不算错误，调用者从 ExitCode 和 Output 看结果。
type Result struct {
	ExitCode  int     `json:"exit_code"`
	Output    string  `json:"output"`
	Truncated bool    `json:"truncated"`
	TimedOut  bool    `json:"timed_out"`
	Images    []Image `json:"images"`
}

// Request 是 POST /run 的请求体；文件内容在 JSON 里是 base64。
type Request struct {
	Files map[string][]byte `json:"files"`
	Code  string            `json:"code"`
}

// ValidateInput 检查文件数、文件名、文件和代码的大小；文件名只允许字母数字和 . _ -，不以点开头，不含路径。
func ValidateInput(files map[string][]byte, code string) error {
	if strings.TrimSpace(code) == "" {
		return fmt.Errorf("%w：代码为空", ErrInvalidInput)
	}
	if len(code) > MaxCodeBytes {
		return fmt.Errorf("%w：代码超过 %d 字节", ErrInvalidInput, MaxCodeBytes)
	}
	if len(files) > MaxFiles {
		return fmt.Errorf("%w：文件超过 %d 个", ErrInvalidInput, MaxFiles)
	}
	total := 0
	for name, data := range files {
		if !fileName.MatchString(name) {
			return fmt.Errorf("%w：文件名 %q 不合规", ErrInvalidInput, name)
		}
		if len(data) > MaxFileBytes {
			return fmt.Errorf("%w：文件 %s 超过 %d 字节", ErrInvalidInput, name, MaxFileBytes)
		}
		total += len(data)
	}
	if total > MaxTotalBytes {
		return fmt.Errorf("%w：文件合计超过 %d 字节", ErrInvalidInput, MaxTotalBytes)
	}
	return nil
}

const maxNotes = 6

const truncatedMarker = "\n…（输出已截断）"

var pngMagic = []byte("\x89PNG\r\n\x1a\n")

// Clamp 把一次运行的结果收到上限内并保持幂等：notes 是调用方已有的说明（例如执行器没读进来的超大图），
// 图按名字排序，名字不合规（过长、含路径分隔符或控制字符）、不是 PNG、超过 1 MB 或第 5 张起的丢弃并各加一行说明；说明和输出合计不超过 16 KB，
// 超出就截输出（在字符边界上）并标 Truncated。
func Clamp(r Result, notes []string) Result {
	sort.SliceStable(r.Images, func(i, j int) bool { return r.Images[i].Name < r.Images[j].Name })
	kept := make([]Image, 0, MaxImages)
	var dropped []string
	for _, img := range r.Images {
		switch {
		case !ValidImageName(img.Name):
			dropped = append(dropped, "有一张图的名字不合规，已丢弃") // 名字不可信，不放进说明
		case !bytes.HasPrefix(img.PNG, pngMagic):
			dropped = append(dropped, fmt.Sprintf("图 %s 不是 PNG，已丢弃", img.Name))
		case len(img.PNG) > MaxImageBytes:
			dropped = append(dropped, fmt.Sprintf("图 %s 超过 %d 字节，已丢弃", img.Name, MaxImageBytes))
		case len(kept) >= MaxImages:
			dropped = append(dropped, fmt.Sprintf("图 %s 超出最多 %d 张，已丢弃", img.Name, MaxImages))
		default:
			kept = append(kept, img)
		}
	}
	r.Images = kept
	// 说明条数设上限，免得一堆被丢弃的图把输出挤光。
	notes = append(notes, dropped...)
	if len(notes) > maxNotes {
		more := len(notes) - maxNotes
		notes = append(slices.Clone(notes[:maxNotes]), fmt.Sprintf("另有 %d 条说明省略", more))
	}
	suffix := ""
	for _, n := range notes {
		suffix += "\n[" + n + "]"
	}
	out := strings.ToValidUTF8(r.Output, "�")
	if len(out)+len(suffix) > MaxOutputBytes {
		budget := max(MaxOutputBytes-len(suffix)-len(truncatedMarker), 0)
		if budget < len(out) {
			for budget > 0 && !utf8.RuneStart(out[budget]) {
				budget--
			}
			out = out[:budget]
		}
		out += truncatedMarker
		r.Truncated = true
	}
	r.Output = out + suffix
	return r
}
