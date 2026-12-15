package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/wzhlinhai/salon/backend/internal/db"
	"github.com/wzhlinhai/salon/backend/internal/db/dbgen"
)

const samplesUsage = "usage: aieval samples export -tenant <租户编号> -store <门店编号> [-status 待审] [-out 文件.jsonl] | aieval samples apply -tenant … -store … -in 文件.jsonl | aieval samples ingest -tenant … -store … [-id 编号,编号 | -all] [-cases internal/ai/eval/cases.json] | aieval samples tag -tenant … -store … -id <样本编号> -tags retrieval_miss,tool_arg_error,… [-trace-id <trace_id>] [-reason 原因] [-note 备注] | aieval samples export-case -tenant … -store … -id <样本编号> [-dimension 维度] [-difficulty 难度] [-out 用例.json] | aieval samples stats -tenant … -store …"

// samplesCommand 是 aieval samples 的入口：线上抽样待审用例的导出、回写、入库和统计（工单 #637）。
// 连接 DATABASE_URL 指向的库（不是 dbtest 的测试库），所以租户和门店都要明确写出；所有读写都在这个租户的行级安全事务里。
func samplesCommand(ctx context.Context, args []string, stdout io.Writer) error {
	if len(args) == 0 {
		return errors.New(samplesUsage)
	}
	fs := flag.NewFlagSet("samples "+args[0], flag.ContinueOnError)
	tenant := fs.String("tenant", "", "租户编号")
	store := fs.String("store", "", "门店编号")
	status := fs.String("status", "待审", "export：导出哪个状态的（待审、待问店主、已入库、不收；空是全部）")
	out := fs.String("out", "", "export：写入的 jsonl 文件，不填写到标准输出")
	in := fs.String("in", "", "apply：审核后的 jsonl 文件")
	ids := fs.String("id", "", "ingest/tag/export-case：样本编号（ingest 支持逗号分隔，tag/export-case 为单个 UUID）")
	all := fs.Bool("all", false, "ingest：入库这个门店全部待审的（没标原因的跳过）")
	cases := fs.String("cases", "internal/ai/eval/cases.json", "ingest：评测用例文件")
	tagsFlag := fs.String("tags", "", "tag：逗号分隔的错误分类标签（retrieval_miss、tool_arg_error、context_truncated、hallucination、loop_or_overstep、permission_boundary）")
	traceIDFlag := fs.String("trace-id", "", "tag：关联的 OTel trace_id")
	reasonFlag := fs.String("reason", "", "tag：同时更新原因（可选）")
	noteFlag := fs.String("note", "", "tag：附加去标识审核备注（可选）")
	dimensionFlag := fs.String("dimension", "", "export-case：覆盖目标评测维度（默认按错误标签推断）")
	difficultyFlag := fs.String("difficulty", "medium", "export-case：用例难度标记（easy/medium/hard）")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	tenantID, err := uuid.Parse(*tenant)
	if err != nil {
		return fmt.Errorf("-tenant 要填租户编号（UUID）：%w", err)
	}
	storeID, err := uuid.Parse(*store)
	if err != nil {
		return fmt.Errorf("-store 要填门店编号（UUID）：%w", err)
	}
	var wanted []uuid.UUID
	var parsedTags []string
	switch args[0] {
	case "export", "apply", "stats":
	case "ingest":
		if (*ids == "") == !*all {
			return errors.New("ingest 要写 -id 或 -all，二选一")
		}
		for _, text := range strings.Split(*ids, ",") {
			if text = strings.TrimSpace(text); text != "" {
				id, err := uuid.Parse(text)
				if err != nil {
					return fmt.Errorf("-id 里的 %q 不是编号：%w", text, err)
				}
				wanted = append(wanted, id)
			}
		}
	case "tag":
		id, err := uuid.Parse(strings.TrimSpace(*ids))
		if err != nil {
			return fmt.Errorf("tag 的 -id 必须是单个样本 UUID：%w", err)
		}
		wanted = []uuid.UUID{id}
		parsedTags, err = parseFailureTags(*tagsFlag)
		if err != nil {
			return err
		}
	case "export-case":
		id, err := uuid.Parse(strings.TrimSpace(*ids))
		if err != nil {
			return fmt.Errorf("export-case 的 -id 必须是单个样本 UUID：%w", err)
		}
		wanted = []uuid.UUID{id}
	default:
		return errors.New(samplesUsage)
	}
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		return errors.New("DATABASE_URL 未设置")
	}
	pool, err := db.NewPool(ctx, dsn)
	if err != nil {
		return fmt.Errorf("连接数据库：%w", err)
	}
	defer pool.Close()
	tx := func(ctx context.Context, fn func(q *dbgen.Queries) error) error {
		return db.InTenant(ctx, pool, tenantID, fn)
	}
	return runSamples(ctx, tx, args[0], storeID, samplesOptions{
		status: *status, out: *out, in: *in, ids: wanted, cases: *cases,
		tags: parsedTags, traceID: *traceIDFlag, reason: *reasonFlag, note: *noteFlag,
		dimension: *dimensionFlag, difficulty: *difficultyFlag,
	}, stdout, time.Now())
}

type samplesOptions struct {
	status, out, in, cases string
	ids                    []uuid.UUID
	tags                   []string
	traceID, reason, note  string
	dimension, difficulty  string
}

// runSamples 执行一个子命令；和连数据库分开，测试里直接用测试库的事务函数调它。
func runSamples(ctx context.Context, tx sampleTx, command string, storeID uuid.UUID, opts samplesOptions, stdout io.Writer, now time.Time) error {
	switch command {
	case "export":
		w := stdout
		if opts.out != "" {
			f, err := os.Create(opts.out)
			if err != nil {
				return err
			}
			defer func() { _ = f.Close() }()
			w = f
		}
		n, err := exportSamples(ctx, tx, storeID, opts.status, w)
		if err != nil {
			return err
		}
		fmt.Fprintf(os.Stderr, "导出 %d 条\n", n)
		return nil
	case "apply":
		f, err := os.Open(opts.in)
		if err != nil {
			return err
		}
		defer func() { _ = f.Close() }()
		n, err := applySamples(ctx, tx, storeID, f, now)
		if err != nil {
			return err
		}
		say(stdout, "回写 %d 条\n", n)
		return nil
	case "ingest":
		result, err := ingestSamples(ctx, tx, storeID, opts.ids, opts.cases, now)
		if err != nil {
			return err
		}
		say(stdout, "入库 %d 条", len(result.Ingested))
		if len(result.Ingested) > 0 {
			say(stdout, "：%s", strings.Join(result.Ingested, "、"))
		}
		say(stdout, "\n没入库 %d 条，跳过没审的 %d 条\n", len(result.Rejected), result.Skipped)
		for _, line := range result.Rejected {
			say(stdout, "%s\n", "  "+line)
		}
		if len(result.Ingested) > 0 {
			say(stdout, "%s\n", "用例文件改了：评测录像要重录（见 backend/README.md「AI 评测」）。")
		}
		return nil
	case "tag":
		if len(opts.ids) != 1 {
			return errors.New("tag 需要通过 -id 指定单个样本编号")
		}
		applied, err := tagSample(ctx, tx, storeID, opts.ids[0], opts.tags, opts.traceID, opts.note, opts.reason, now)
		if err != nil {
			return err
		}
		say(stdout, "已打标签 %s：%s\n", opts.ids[0], strings.Join(applied, ", "))
		return nil
	case "export-case":
		if len(opts.ids) != 1 {
			return errors.New("export-case 需要通过 -id 指定单个样本编号")
		}
		w := stdout
		if opts.out != "" {
			f, err := os.Create(opts.out)
			if err != nil {
				return err
			}
			defer func() { _ = f.Close() }()
			w = f
		}
		_, err := exportGoldenCaseFromSample(ctx, tx, storeID, opts.ids[0], opts.dimension, opts.difficulty, w)
		return err
	case "stats":
		stats, err := statsOf(ctx, tx, storeID)
		if err != nil {
			return err
		}
		stats.write(stdout)
		return nil
	}
	return errors.New(samplesUsage)
}

// say 写一行输出；写不出去（管道断了）没有别的办法，不当错误处理。
func say(w io.Writer, format string, a ...any) { _, _ = fmt.Fprintf(w, format, a...) }
