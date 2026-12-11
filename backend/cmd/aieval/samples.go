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

const samplesUsage = "usage: aieval samples export -tenant <租户编号> -store <门店编号> [-status 待审] [-out 文件.jsonl] | aieval samples apply -tenant … -store … -in 文件.jsonl | aieval samples ingest -tenant … -store … [-id 编号,编号 | -all] [-cases internal/ai/eval/cases.json] | aieval samples stats -tenant … -store …"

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
	ids := fs.String("id", "", "ingest：要入库的待审用例编号，逗号分隔")
	all := fs.Bool("all", false, "ingest：入库这个门店全部待审的（没标原因的跳过）")
	cases := fs.String("cases", "internal/ai/eval/cases.json", "ingest：评测用例文件")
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
	return runSamples(ctx, tx, args[0], storeID, samplesOptions{status: *status, out: *out, in: *in, ids: wanted, cases: *cases}, stdout, time.Now())
}

type samplesOptions struct {
	status, out, in, cases string
	ids                    []uuid.UUID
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
