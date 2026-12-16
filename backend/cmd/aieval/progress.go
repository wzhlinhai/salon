package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/wzhlinhai/salon/backend/internal/ai"
	"github.com/wzhlinhai/salon/backend/internal/ai/eval"
)

// progressKind 和 progressVersion 标明进度文件的格式；第一行是头，之后每行是一个跑完的任务的 CaseResult。
const (
	progressKind    = "aieval-progress"
	progressVersion = 1
)

// progressHeader 是进度文件第一行：续跑时和本次参数逐项比对，任何一项不同就不能接着跑（StartedAt 除外，续跑沿用它作报告时间）。
// 提示词指纹要等所有任务跑完才有（取各用例指纹的合并），所以头里不记；换了提示词用 git 提交号和下面的逐用例指纹核对挡住。
type progressHeader struct {
	Kind           string           `json:"kind"`
	Version        int              `json:"version"`
	CaseFileHash   string           `json:"case_file_hash"`
	Model          string           `json:"model"`
	BaseURL        string           `json:"base_url"`
	Compaction     ai.CompactConfig `json:"compaction"`
	Repeat         int              `json:"repeat"`
	ConstraintsOff []string         `json:"constraints_off"`
	Filter         string           `json:"filter,omitempty"`
	GitCommit      string           `json:"git_commit"`
	StartedAt      time.Time        `json:"started_at"`
}

// differences 列出进度文件的头（h）和本次参数（want）不同的项，每项一句中文；一致时为空。
func (h progressHeader) differences(want progressHeader) []string {
	var out []string
	text := func(name, have, wanted string) {
		if have != wanted {
			out = append(out, fmt.Sprintf("%s（进度文件 %q，本次 %q）", name, have, wanted))
		}
	}
	if h.Kind != want.Kind || h.Version != want.Version {
		out = append(out, fmt.Sprintf("文件格式（进度文件 %s v%d，本次 %s v%d）", h.Kind, h.Version, want.Kind, want.Version))
	}
	text("用例文件哈希", h.CaseFileHash, want.CaseFileHash)
	text("模型名", h.Model, want.Model)
	text("base URL", h.BaseURL, want.BaseURL)
	if h.Compaction != want.Compaction {
		out = append(out, fmt.Sprintf("上下文压缩配置 AI_CONTEXT_WINDOW（进度文件 %+v，本次 %+v）", h.Compaction, want.Compaction))
	}
	if h.Repeat != want.Repeat {
		out = append(out, fmt.Sprintf("--repeat（进度文件 %d，本次 %d）", h.Repeat, want.Repeat))
	}
	if !slices.Equal(h.ConstraintsOff, want.ConstraintsOff) {
		out = append(out, fmt.Sprintf("关掉的约束 --off/--no-plan（进度文件 [%s]，本次 [%s]）", strings.Join(h.ConstraintsOff, ","), strings.Join(want.ConstraintsOff, ",")))
	}
	text("筛选条件", h.Filter, want.Filter)
	text("git 提交号", h.GitCommit, want.GitCommit)
	return out
}

// checkProgressFlags 在碰模型之前校验 --progress / --resume：--resume 必须配 --progress；
// 进度文件不能和录像同用（录像必须完整一次录出）；不带 --resume 时进度文件已存在且非空就拒绝（防止误覆盖）；带 --resume 时文件必须有内容。
func checkProgressFlags(progress string, resume bool, record, replay string) error {
	if progress == "" {
		if resume {
			return errors.New("--resume 必须和 --progress 一起用")
		}
		return nil
	}
	if record != "" || replay != "" {
		return errors.New("--progress、--resume 不能和 --record、--replay 同用：录像必须完整一次录出")
	}
	info, err := os.Stat(progress)
	exists := err == nil && info.Size() > 0
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if exists && !resume {
		return fmt.Errorf("进度文件 %s 已存在且非空：接着跑请加 --resume，重新跑请换一个文件名（不会覆盖）", progress)
	}
	if !exists && resume {
		return fmt.Errorf("--resume 找不到可续跑的进度文件 %s（不存在或为空）；第一次跑不要加 --resume", progress)
	}
	return nil
}

// progressWriter 往进度文件追加跑完的任务，每行写完 fsync；同一用例已有的结果带着提示词指纹，新结果的指纹不同就拒绝（中途改了提示词或工具集）。
type progressWriter struct {
	mu     sync.Mutex
	file   *os.File
	hashes map[string]string
}

// openJSONLProgress 通用的 jsonl 进度文件打开与续跑逻辑：不续跑时写入头；续跑时读取头、比对差异、截断写了一半的尾行并返回已完成条目。
func openJSONLProgress[H, T any](
	path string,
	resume bool,
	want H,
	kindOf func(H) string,
	wantKind string,
	diffsOf func(H, H) []string,
	badHeaderMsg string,
	corruptLineFmt string,
	mismatchFmt string,
) (*os.File, []T, H, error) {
	var zero H
	if !resume {
		file, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
		if err != nil {
			return nil, nil, zero, err
		}
		if err := appendJSONLLine(file, want); err != nil {
			_ = file.Close()
			return nil, nil, zero, err
		}
		return file, nil, want, nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, zero, err
	}
	header, done, keep, err := readJSONLProgress[H, T](raw, kindOf, wantKind, badHeaderMsg, corruptLineFmt)
	if err != nil {
		return nil, nil, zero, fmt.Errorf("进度文件 %s：%w", path, err)
	}
	if diffs := diffsOf(header, want); len(diffs) > 0 {
		return nil, nil, zero, fmt.Errorf(mismatchFmt, path, strings.Join(diffs, "；"))
	}
	if keep < len(raw) {
		if err := os.Truncate(path, int64(keep)); err != nil {
			return nil, nil, zero, err
		}
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return nil, nil, zero, err
	}
	return file, done, header, nil
}

// readJSONLProgress 解析 jsonl 进度文件内容：头、已完成条目和可保留的字节数。
// 最后一行没有换行结尾或解析不了就是写了一半，丢弃（keep 停在它前面）；中间的坏行报错。
func readJSONLProgress[H, T any](raw []byte, kindOf func(H) string, wantKind, badHeaderMsg, corruptLineFmt string) (header H, done []T, keep int, err error) {
	for pos, first := 0, true; pos < len(raw); first = false {
		end := bytes.IndexByte(raw[pos:], '\n')
		if end < 0 {
			break // 最后一行没写完
		}
		line := raw[pos : pos+end]
		last := pos+end+1 == len(raw)
		if first {
			if err := json.Unmarshal(line, &header); err != nil || kindOf(header) != wantKind {
				return header, nil, 0, errors.New(badHeaderMsg)
			}
		} else {
			var item T
			if err := json.Unmarshal(line, &item); err != nil {
				if last {
					break
				}
				return header, nil, 0, fmt.Errorf(corruptLineFmt, len(done)+2, err)
			}
			done = append(done, item)
		}
		pos += end + 1
		keep = pos
	}
	if keep == 0 {
		return header, nil, 0, errors.New("第一行（头）没有写完整")
	}
	return header, done, keep, nil
}

func appendJSONLLine(file *os.File, value any) error {
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	if _, err := file.Write(append(raw, '\n')); err != nil {
		return err
	}
	return file.Sync()
}

// openProgress 打开进度文件。不续跑时新建并写头；续跑时读头、和本次参数 want 比对（不同就报错说明哪项不同），
// 丢掉最后一行写了一半的坏行（并把文件截到最后一条完整记录之后），返回已完成的结果和文件头里的开始时间。
func openProgress(path string, resume bool, want progressHeader) (*progressWriter, []eval.CaseResult, progressHeader, error) {
	if err := checkProgressFlags(path, resume, "", ""); err != nil {
		return nil, nil, progressHeader{}, err
	}
	want.Kind, want.Version = progressKind, progressVersion
	file, done, header, err := openJSONLProgress[progressHeader, eval.CaseResult](
		path, resume, want,
		func(h progressHeader) string { return h.Kind },
		progressKind,
		func(h, w progressHeader) []string { return h.differences(w) },
		"第一行不是 aieval 进度文件的头",
		"第 %d 行解析失败（不是最后一行，文件被改过）：%w",
		"进度文件 %s 的头和本次参数不一致，不能续跑：%s",
	)
	if err != nil {
		return nil, nil, progressHeader{}, err
	}
	w := &progressWriter{file: file, hashes: map[string]string{}}
	for _, result := range done {
		w.hashes[result.ID] = result.PromptHash
	}
	return w, done, header, nil
}

// Record 落盘一个新跑完的任务；同一用例的提示词指纹和之前记下的不同时报错，不写入。
func (w *progressWriter) Record(result eval.CaseResult) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if before, ok := w.hashes[result.ID]; ok && before != result.PromptHash {
		return fmt.Errorf("提示词指纹和进度文件里这条用例之前的不同（%s → %s）：中途改了提示词或工具集，不能接着跑", shortHash(before), shortHash(result.PromptHash))
	}
	w.hashes[result.ID] = result.PromptHash
	return appendJSONLLine(w.file, result)
}

// Close 关闭进度文件。
func (w *progressWriter) Close() error { return w.file.Close() }

// sanitizeBaseURL 把 base URL 化成可比较的值：只留 scheme、主机和路径，去掉凭据、查询串和片段；没写 scheme 按 https 算。
func sanitizeBaseURL(baseURL string) string {
	if !strings.Contains(baseURL, "://") {
		baseURL = "https://" + baseURL
	}
	parsed, err := url.Parse(baseURL)
	if err != nil {
		return ""
	}
	return parsed.Scheme + "://" + parsed.Host + strings.TrimRight(parsed.Path, "/")
}
