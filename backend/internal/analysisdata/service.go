package analysisdata

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/wzhlinhai/salon/backend/internal/analysis"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
	"github.com/wzhlinhai/salon/backend/internal/ops"
	"github.com/wzhlinhai/salon/backend/internal/perm"
	"github.com/wzhlinhai/salon/backend/internal/settings"
)

// ToolName 是 AI 工具名。
const ToolName = "analyze_data"

// Executor 是隔离执行器的客户端（*analysis.Client）；测试和评测换成假的。
type Executor interface {
	Run(ctx context.Context, files map[string][]byte, code string) (analysis.Result, error)
}

// Config 是一次员工对话里 analyze_data 的依赖：Tx 在本租户的事务里执行，导数据和存图都用它。
type Config struct {
	Exec                              Executor
	Tx                                func(ctx context.Context, fn func(q *dbgen.Queries) error) error
	TenantID, StoreID, ConversationID uuid.UUID
	// RunID 是这一轮的编号（收件箱事件编号）：分析记下它，回答存进对话时只挂同一轮的。
	RunID uuid.UUID
	Now   func() time.Time
}

// Service 是一次员工对话里的 analyze_data 工具：选数据集、导出、交给执行器、存图。
type Service struct{ cfg Config }

// New 返回这次对话的 analyze_data 工具。
func New(cfg Config) *Service { return &Service{cfg: cfg} }

type input struct {
	Datasets []string `json:"datasets"`
	Code     string   `json:"code"`
}

// Tool 返回给调用者的工具定义：调用者没有 report.view 或一个数据集都不能用时没有；说明里只列调用者能用的数据集。
func (s *Service) Tool(caller ops.Caller) (ops.Tool, bool) {
	if !caller.Has(perm.ReportView) {
		return ops.Tool{}, false
	}
	available := Available(caller)
	if len(available) == 0 {
		return ops.Tool{}, false
	}
	names := make([]string, len(available))
	var desc strings.Builder
	desc.WriteString("分析本店的去标识数据：选数据集、写一段 Python（3.12，有 pandas、numpy、matplotlib），在隔离容器里跑，拿回打印的文字和图。" +
		"固定报表答不了的问题（同比、复购、分群、趋势）才用它；能用现成报表和查询工具回答的不要用它。\n" +
		fmt.Sprintf("所选数据集以同名 CSV 放在当前目录（orders.csv 等），UTF-8、有表头，营业日窗口是近 %d 个月（项目、员工、顾客、卡不按日期截取）；金额单位元，时间北京时间，空值是空串，布尔是 true/false。", WindowMonths) +
		"数据里没有顾客姓名、手机号、生日、地址和任何备注类文字，顾客只有 customer_id；要知道某位顾客是谁，另用顾客工具查。\n" +
		"用 print 输出结果（最多 16 KB，超出被截断，所以先在代码里汇总再打印）；画图用 matplotlib 保存成当前目录下的 PNG，文件名就是图的标题（如 plt.savefig(\"染发顾客复购率.png\")），不要 plt.show()，最多 4 张图；图会直接显示给员工，你看不到图本身。" +
		"没有网络，不能读写其他位置；每次运行互相独立，状态不保留。一次对话最多运行 5 次。\n可用数据集：\n")
	for i, d := range available {
		names[i] = d.Name
		fmt.Fprintf(&desc, "- %s：%s。列：%s\n", d.Name, d.Title, strings.Join(d.Columns, "、"))
	}
	return ops.Tool{
		Name: ToolName, Description: strings.TrimSpace(desc.String()),
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"datasets": map[string]any{
					"type": "array", "minItems": 1, "maxItems": len(names), "uniqueItems": true,
					"items":       map[string]any{"type": "string", "enum": names},
					"description": "要用的数据集，只选代码里真用到的",
				},
				"code": map[string]any{"type": "string", "minLength": 1, "description": "Python 代码"},
			},
			"required": []string{"datasets", "code"},
		},
	}, true
}

// Call 执行一次 analyze_data：校验权限和数据集、导出 CSV、交给执行器、把图存进对话，返回给模型的 JSON。
// 调用者没有 report.view 按工具不存在处理；数据集不存在或没有权限是业务规则错误，文字里列出可用的数据集。
func (s *Service) Call(ctx context.Context, caller ops.Caller, args string) (json.RawMessage, error) {
	if !caller.Has(perm.ReportView) || len(Available(caller)) == 0 {
		return nil, ops.ErrUnknownOperation
	}
	var in input
	if err := json.Unmarshal([]byte(args), &in); err != nil {
		return nil, &ops.ToolError{Messages: []string{err.Error()}}
	}
	if strings.TrimSpace(in.Code) == "" {
		return nil, ops.Rule("代码不能为空")
	}
	if len(in.Datasets) == 0 {
		return nil, ops.Rule("至少选一个数据集")
	}
	chosen, err := s.choose(caller, in.Datasets)
	if err != nil {
		return nil, err
	}
	files, err := s.export(ctx, caller, chosen)
	if err != nil {
		return nil, err
	}
	res, err := s.cfg.Exec.Run(ctx, files, in.Code)
	switch {
	case errors.Is(err, analysis.ErrUnavailable):
		slog.Warn("analyze_data: executor unavailable", "err", err, "store_id", s.cfg.StoreID)
		return nil, ops.Rule("数据分析暂时不可用（执行器没有响应），请稍后再试；这次先用现有报表和查询工具回答，并告诉员工分析功能暂时不可用")
	case errors.Is(err, analysis.ErrInvalidInput):
		return nil, ops.Rule(err.Error())
	case err != nil:
		return nil, err
	}
	return s.result(ctx, chosen, in.Code, res)
}

// choose 检查每个数据集存在、调用者有权限，返回按请求顺序、去重后的数据集。
func (s *Service) choose(caller ops.Caller, names []string) ([]Dataset, error) {
	available := Available(caller)
	allowed := make([]string, len(available))
	for i, d := range available {
		allowed[i] = d.Name
	}
	var chosen []Dataset
	seen := map[string]bool{}
	for _, name := range names {
		if seen[name] {
			continue
		}
		seen[name] = true
		d, ok := Find(name)
		if !ok {
			return nil, ops.Rule("没有这个数据集：" + name + "；可用的数据集：" + strings.Join(allowed, "、"))
		}
		if !d.Allowed(caller) {
			return nil, ops.Rule("没有权限使用数据集：" + name + "；可用的数据集：" + strings.Join(allowed, "、"))
		}
		chosen = append(chosen, d)
	}
	return chosen, nil
}

// export 在同一个租户事务里把数据集导成 CSV：本店、近 24 个月、按营业日。
func (s *Service) export(ctx context.Context, caller ops.Caller, chosen []Dataset) (map[string][]byte, error) {
	files := map[string][]byte{}
	err := s.cfg.Tx(ctx, func(q *dbgen.Queries) error {
		today, err := settings.BusinessDate(ctx, q, caller.StoreID, s.cfg.Now())
		if err != nil {
			return err
		}
		from := today.AddDate(0, -WindowMonths, 0)
		for _, d := range chosen {
			data, err := CSV(ctx, q, d, caller.StoreID, from, today)
			if err != nil {
				return err
			}
			files[d.File()] = data
		}
		return nil
	})
	return files, err
}

// toolResult 是交给模型的结果：脚本出错、超时都在 exit_code、timed_out 和 output 里，不是工具错误。
type toolResult struct {
	ExitCode  int    `json:"exit_code"`
	Output    string `json:"output"`
	Truncated bool   `json:"truncated,omitempty"`
	TimedOut  bool   `json:"timed_out,omitempty"`
	Images    string `json:"images,omitempty"`
}

// result 把这次分析（代码、数据集、文字输出）连同图存进对话，返回给模型的 JSON：文字输出照给，图只给「生成了 N 张图：标题…」。
// 分析记录和图在同一个事务里，要么都存要么都不存；存不下来时文字照给，并告诉模型员工看不到图。
func (s *Service) result(ctx context.Context, chosen []Dataset, code string, res analysis.Result) (json.RawMessage, error) {
	out := toolResult{ExitCode: res.ExitCode, Output: ops.WrapFreeText(ops.FreeTextStaff, res.Output), Truncated: res.Truncated, TimedOut: res.TimedOut}
	titles, saveErr := s.save(ctx, chosen, code, res)
	switch {
	case saveErr != nil:
		slog.Warn("analyze_data: save analysis failed", "err", saveErr, "conversation_id", s.cfg.ConversationID)
		if len(res.Images) > 0 {
			out.Images = "图没有保存成功，员工看不到；请只用文字回答，并告诉员工图没有生成"
		}
	case len(titles) > 0:
		out.Images = fmt.Sprintf("生成了 %d 张图：%s（已显示给员工，你看不到图本身）", len(titles), strings.Join(titles, "、"))
	}
	return json.Marshal(out)
}

// save 把分析记录和它的图存进对话（同一个事务），返回每张图的标题（去掉 .png）。
func (s *Service) save(ctx context.Context, chosen []Dataset, code string, res analysis.Result) ([]string, error) {
	names := make([]string, len(chosen))
	for i, d := range chosen {
		names[i] = d.Name
	}
	titles := make([]string, len(res.Images))
	now := pgtype.Timestamptz{Time: s.cfg.Now(), Valid: true}
	err := s.cfg.Tx(ctx, func(q *dbgen.Queries) error {
		analysisID, err := q.InsertAIAnalysis(ctx, dbgen.InsertAIAnalysisParams{
			TenantID: s.cfg.TenantID, StoreID: s.cfg.StoreID, ConversationID: s.cfg.ConversationID, RunID: s.cfg.RunID,
			Datasets: names, Code: code, Output: res.Output, ExitCode: int32(res.ExitCode), TimedOut: res.TimedOut, Truncated: res.Truncated, CreatedAt: now,
		})
		if err != nil {
			return err
		}
		for i, img := range res.Images {
			titles[i] = strings.TrimSuffix(img.Name, ".png")
			if titles[i] == "" {
				titles[i] = "图" + fmt.Sprint(i+1)
			}
			if _, err := q.InsertAIAnalysisImage(ctx, dbgen.InsertAIAnalysisImageParams{
				TenantID: s.cfg.TenantID, StoreID: s.cfg.StoreID, ConversationID: s.cfg.ConversationID, AnalysisID: &analysisID, Title: titles[i], Png: img.PNG, CreatedAt: now,
			}); err != nil {
				return err
			}
		}
		return nil
	})
	return titles, err
}
