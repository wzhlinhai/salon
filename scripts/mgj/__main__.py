"""python3 -m mgj 的命令行入口。"""

import argparse
import json
import os
import sqlite3
import sys
from pathlib import Path

from . import ai_lists, extract, fixture, history, load, loadtest, money_invariants, payroll_recon, real, rehearse, replay, seed
from .client import ApiError


def _parser():
    parser = argparse.ArgumentParser(prog="python3 -m mgj")
    commands = parser.add_subparsers(dest="command", required=True)

    extract_parser = commands.add_parser("extract", help="读取只读存档并写出目录、Excel、提取报告")
    extract_parser.add_argument("--db", required=True, type=Path)
    extract_parser.add_argument("--out", required=True, type=Path)

    seed_parser = commands.add_parser("seed", help="把目录中的项目和卡类型幂等地写入后端")
    seed_parser.add_argument("--api", required=True)
    seed_parser.add_argument("--account", required=True)
    seed_parser.add_argument("--password", required=True)
    seed_parser.add_argument("--catalog", required=True, type=Path)

    load_parser = commands.add_parser("load", help="上传中间 Excel、预览、按需提交并写核对报告")
    load_parser.add_argument("--api", required=True)
    load_parser.add_argument("--account", required=True)
    load_parser.add_argument("--password", required=True)
    load_parser.add_argument("--xlsx", required=True, type=Path)
    load_parser.add_argument("--out", required=True, type=Path)
    load_parser.add_argument("--commit", action="store_true")

    replay_parser = commands.add_parser("replay", help="回放一个月的单据并写对比报告")
    replay_parser.add_argument("--db", required=True, type=Path)
    replay_parser.add_argument("--month", required=True)
    replay_parser.add_argument("--api", required=True)
    replay_parser.add_argument("--account", required=True)
    replay_parser.add_argument("--password", required=True)
    replay_parser.add_argument("--scheme", required=True, type=Path)
    replay_parser.add_argument("--out", required=True, type=Path)
    replay_parser.add_argument("--limit", type=int, help="只回放前 N 张单，便于调试")
    replay_parser.add_argument("--db-container", help="开发库容器名；回放后据此巡检钱的不变量，默认 salon-dev-db-$DEV_DB_PORT")
    replay_parser.add_argument("--no-money-check", action="store_true", help="回放后不巡检钱的不变量")

    recon_parser = commands.add_parser(
        "payroll-recon", help="多月回放并和美管加月度提成对账（每月先 reset）"
    )
    recon_parser.add_argument("--db", required=True, type=Path)
    recon_parser.add_argument("--months", required=True, help="YYYY-MM..YYYY-MM（闭区间）或单个月")
    recon_parser.add_argument("--api", required=True)
    recon_parser.add_argument("--account", required=True)
    recon_parser.add_argument("--password", required=True)
    recon_parser.add_argument("--scheme", required=True, type=Path)
    recon_parser.add_argument("--catalog", required=True, type=Path, help="每月 reset 后先 seed 的目录文件")
    recon_parser.add_argument("--reset-cmd", required=True, help="每个月开始前执行的重置命令，例如 'scripts/dev.sh reset'")
    recon_parser.add_argument("--out", required=True, type=Path)
    recon_parser.add_argument("--threshold", default=payroll_recon.DEFAULT_THRESHOLD, help="差额阈值（元），默认 50")
    recon_parser.add_argument("--reset-timeout", type=int, default=payroll_recon.DEFAULT_RESET_TIMEOUT, help="重置命令的超时秒数，默认 1800")
    recon_parser.add_argument("--db-container", help="开发库容器名；每月回放后据此巡检钱的不变量，默认 salon-dev-db-$DEV_DB_PORT")
    recon_parser.add_argument("--no-money-check", action="store_true", help="回放后不巡检钱的不变量")
    recon_parser.add_argument("--rule-change-months", default="", help="美管加改过提成规则的月份，逗号分隔")

    money_parser = commands.add_parser("money-invariants", help="只读巡检开发库里钱的不变量（卡余额、日结、收款、欠款）；有违反时退出码 1")
    money_parser.add_argument("--db-container", help="开发库容器名；默认 salon-dev-db-$DEV_DB_PORT")
    money_parser.add_argument("--out", type=Path, help="写 money-invariants.md / .json 到这个目录")
    money_parser.add_argument("--examples", type=int, default=money_invariants.DEFAULT_EXAMPLES, help="每条最多列几个示例，默认 5")

    rehearse_parser = commands.add_parser("rehearse", help="按存档某个周六彩排一个营业日（后端要带开发时钟），或 --print-env 打印后端环境变量")
    rehearse_parser.add_argument("--db", required=True, type=Path)
    rehearse_parser.add_argument("--date", help="彩排日 YYYY-MM-DD；不给就挑存档最近 12 周内单数最多的周六")
    rehearse_parser.add_argument("--speed", type=float, default=rehearse.DEFAULT_SPEED, help="倍速，默认 12（1 小时压成 5 分钟）；要和后端 DEV_CLOCK_SPEED 一致")
    rehearse_parser.add_argument("--print-env", action="store_true", help="只打印后端该用的 DEV_CLOCK_START / DEV_CLOCK_SPEED 两行")
    rehearse_parser.add_argument("--api")
    rehearse_parser.add_argument("--account")
    rehearse_parser.add_argument("--password")
    rehearse_parser.add_argument("--scheme", type=Path, help="提成方案，同 replay")
    rehearse_parser.add_argument("--out", type=Path)
    rehearse_parser.add_argument("--accounts-file", type=Path, help="员工开发账号 JSON，读各人的 AI 提醒；默认 .dev/real-accounts.json，没有就只读老板的")
    rehearse_parser.add_argument("--service-minutes", type=int, default=rehearse.SERVICE_MINUTES, help="单据时刻前多少分钟开单，默认 45")

    load_test = commands.add_parser("loadtest", help="按存档最忙 15 分钟的密度×放大系数压本机后端，或 --peak-only 只统计高峰窗口")
    load_test.add_argument("--db", required=True, type=Path)
    load_test.add_argument("--peak-only", action="store_true", help="只统计近 12 个月最忙的 15 分钟，不压测")
    load_test.add_argument("--api")
    load_test.add_argument("--account")
    load_test.add_argument("--password")
    load_test.add_argument("--scheme", type=Path, help="提成方案，同 replay（准备轮牌队列和项目岗位用）")
    load_test.add_argument("--out", type=Path)
    load_test.add_argument("--factor", type=float, default=loadtest.DEFAULT_FACTOR, help="放大系数，默认 3")
    load_test.add_argument("--duration", type=float, default=loadtest.DEFAULT_DURATION, help="压测分钟数，默认 15")
    load_test.add_argument("--workers", type=int, default=loadtest.DEFAULT_WORKERS, help="并发线程数，默认 16")
    load_test.add_argument("--search-per-bill", type=int, default=loadtest.DEFAULT_SEARCH_PER_BILL, help="每张单查顾客次数，默认 3")
    load_test.add_argument("--rotation-per-bill", type=int, default=loadtest.DEFAULT_ROTATION_PER_BILL, help="每张单查轮牌次数，默认 10")
    load_test.add_argument("--seed", type=int, default=1)
    load_test.add_argument("--db-container", help="开发库容器名；默认 salon-dev-db-$DEV_DB_PORT")

    real_parser = commands.add_parser("real", help="把存档里本店的基础资料导入开发库（dev.sh reset --real 调用）")
    real_parser.add_argument("--db", type=Path, help="存档路径；默认 MGJ_ARCHIVE，再默认主仓库旁 nice-salon 的 readable.sqlite")
    real_parser.add_argument("--check-archive", action="store_true", help="只检查存档是否存在，不导入")
    real_parser.add_argument("--api")
    real_parser.add_argument("--account")
    real_parser.add_argument("--password")
    real_parser.add_argument("--out", type=Path)
    real_parser.add_argument("--accounts-out", type=Path, help="员工开发账号写到这个 JSON（含密码，只放 .dev/）")

    visits_parser = commands.add_parser("visits", help="把存档近 6 个月的到店记录补进开发库（直接写库，开发专用；dev.sh reset --real 调用）")
    visits_parser.add_argument("--db", type=Path, help="存档路径；默认同 real")
    visits_parser.add_argument("--api", required=True)
    visits_parser.add_argument("--account", required=True)
    visits_parser.add_argument("--password", required=True)
    visits_parser.add_argument("--container", help="开发库容器名；默认 salon-dev-db-$DEV_DB_PORT（55432）")
    visits_parser.add_argument("--with-payments", action="store_true", help="同时补写模拟现场收款、客次、业绩和匹配金额的日结（不碰卡余额和卡流水）")

    lists_parser = commands.add_parser("ai-lists", help="触发门店 AI 回访清单并导出四类名单（含顾客真名，只放 .dev/ 下）")
    lists_parser.add_argument("--api", required=True)
    lists_parser.add_argument("--account", required=True)
    lists_parser.add_argument("--password", required=True)
    lists_parser.add_argument("--out", required=True, type=Path)
    lists_parser.add_argument("--accounts-file", type=Path, help="员工开发账号 JSON；默认 .dev/real-accounts.json，没有就跳过员工提醒")
    lists_parser.add_argument("--max-per-list", type=int, default=ai_lists.MAX_PER_LIST, help="每类名单最多导出多少条，默认 150")
    lists_parser.add_argument("--wait-minutes", type=float, default=ai_lists.WAIT_MINUTES, help="等 AI 回访清单跑完的分钟数，默认 10")
    lists_parser.add_argument("--no-trigger", action="store_true", help="不触发回访清单，只读现有数据")

    fixture_parser = commands.add_parser("make-fixture", help="写出合成 SQLite 测试存档")
    fixture_parser.add_argument("path", type=Path)
    fixture_parser.add_argument("--force", action="store_true", help="覆盖已存在的文件")
    fixture_parser.add_argument("--orphan", action="store_true")
    fixture_parser.add_argument("--no-independent", action="store_true")
    fixture_parser.add_argument("--rehearsal", action="store_true", help="再加一个周六营业日和开卡充值事件（彩排测试用）")
    fixture_parser.add_argument("--real", action="store_true", help="再加门店名、员工、岗位、级别、分类、来源等 real 用的表")
    return parser


def main(argv=None):
    args = _parser().parse_args(argv)
    try:
        if args.command == "extract":
            report = extract.run(args.db, args.out)
            print(json.dumps({"out": str(args.out), **report["counts"], "skipped": report["skipped"]}, ensure_ascii=False))
        elif args.command == "seed":
            summary = seed.run(args.api, args.account, args.password, args.catalog)
            print(json.dumps(summary, ensure_ascii=False))
        elif args.command == "load":
            report, detail = load.run(
                args.api, args.account, args.password, args.xlsx, args.out, args.commit
            )
            print(
                json.dumps(
                    {
                        "report": str(Path(args.out) / "import-report.md"),
                        "batch_id": detail.get("id"),
                        "status": detail.get("status"),
                        "lines": len(report.splitlines()),
                    },
                    ensure_ascii=False,
                )
            )
        elif args.command == "money-invariants":
            container = args.db_container or history.default_container(os.environ)
            result = money_invariants.check_container(container, args.examples)
            if args.out is not None:
                args.out.mkdir(parents=True, exist_ok=True)
                (args.out / "money-invariants.md").write_text(money_invariants.render_report(result), encoding="utf-8")
                (args.out / "money-invariants.json").write_text(
                    json.dumps(result, ensure_ascii=False, indent=2, sort_keys=True) + "\n", encoding="utf-8"
                )
            print(money_invariants.render_report(result))
            if result["status"] != "ok" or result["total_violations"]:
                return 1
        elif args.command == "replay":
            result = replay.run(
                args.db,
                args.month,
                args.api,
                args.account,
                args.password,
                args.scheme,
                args.out,
                args.limit,
                db_container=None if args.no_money_check else args.db_container or history.default_container(os.environ),
            )
            print(
                json.dumps(
                    {
                        "report": str(Path(args.out) / "replay-report.md"),
                        "result": str(Path(args.out) / "replay-result.json"),
                        "bills_total": result["bills_total"],
                        "bills_replayed": result["bills_replayed"],
                        "bills_failed": result["bills_failed"],
                        "money_invariants": (result.get("money_invariants") or {}).get("total_violations", "未检查"),
                    },
                    ensure_ascii=False,
                )
            )
        elif args.command == "rehearse":
            if args.print_env:
                day, text = rehearse.print_env(args.db, args.date, args.speed, args.service_minutes)
                print(text)
            else:
                for name in ("api", "account", "password", "scheme", "out"):
                    if getattr(args, name) is None:
                        raise ValueError("彩排需要 --" + name)
                accounts = args.accounts_file or Path(__file__).resolve().parents[2] / ".dev" / "real-accounts.json"
                result = rehearse.run(
                    args.db, args.api, args.account, args.password, args.scheme, args.out,
                    args.date, args.speed, accounts, service_minutes=args.service_minutes,
                )
                print(
                    json.dumps(
                        {
                            "report": str(Path(args.out) / "rehearsal.md"),
                            "result": str(Path(args.out) / "rehearsal.json"),
                            "date": result["date"],
                            "events": len(result["events"]),
                            "failures": len(result["failures"]),
                            "totals_match": result["totals_match"],
                        },
                        ensure_ascii=False,
                    )
                )
        elif args.command == "loadtest":
            if args.peak_only:
                print(json.dumps(loadtest.peak_only(args.db, args.out), ensure_ascii=False, indent=2))
            else:
                for name in ("api", "account", "password", "scheme", "out"):
                    if getattr(args, name) is None:
                        raise ValueError("压测需要 --" + name)
                result = loadtest.run(
                    args.db, args.api, args.account, args.password, args.scheme, args.out,
                    args.factor, args.duration, args.workers, args.search_per_bill, args.rotation_per_bill,
                    args.seed, args.db_container,
                )
                print(
                    json.dumps(
                        {
                            "report": str(Path(args.out) / "loadtest.md"),
                            "result": str(Path(args.out) / "loadtest.json"),
                            "bills": result["bills"],
                            "slow_endpoints": result["slow_endpoints"],
                            "warning": loadtest.RESET_HINT,
                        },
                        ensure_ascii=False,
                    )
                )
        elif args.command == "payroll-recon":
            result = payroll_recon.run(
                args.db,
                payroll_recon.parse_months(args.months),
                args.api,
                args.account,
                args.password,
                args.scheme,
                args.out,
                args.catalog,
                args.reset_cmd,
                args.threshold,
                payroll_recon.parse_rule_change_months(args.rule_change_months),
                args.reset_timeout,
                db_container=None if args.no_money_check else args.db_container or history.default_container(os.environ),
            )
            summary = result["summary"]
            print(
                json.dumps(
                    {
                        "report": str(Path(args.out) / "payroll-recon.md"),
                        "result": str(Path(args.out) / "payroll-recon.json"),
                        "compared": summary["compared"],
                        "rule_change": summary["rule_change"],
                        "failed_months": summary["failed_months"],
                        "warning": "只有 payroll-recon.md/json 可外发；"
                        + str(Path(args.out) / "replay")
                        + " 下的单月报告含真实员工名，只留本机，不能整个目录外发",
                    },
                    ensure_ascii=False,
                )
            )
            if summary["failed_months"]:
                return 1
        elif args.command == "real":
            db = args.db if args.db is not None else real.default_archive()
            real.check_archive(db)
            if args.check_archive:
                print(f"存档：{db}")
            else:
                for name in ("api", "account", "password", "out", "accounts_out"):
                    if getattr(args, name) is None:
                        raise RuntimeError("real 缺少参数 --" + name.replace("_", "-"))
                summary = real.run(
                    db, args.api, args.account, args.password, args.out, args.accounts_out
                )
                print(real.format_summary(summary))
        elif args.command == "visits":
            db = args.db if args.db is not None else real.default_archive()
            container = args.container or history.default_container(os.environ)
            summary = history.run(db, args.api, args.account, args.password, container, with_payments=args.with_payments)
            print(history.format_summary(summary))
        elif args.command == "ai-lists":
            accounts = args.accounts_file or Path(__file__).resolve().parents[2] / ".dev" / "real-accounts.json"
            summary = ai_lists.run(
                args.api, args.account, args.password, args.out, accounts,
                max_per_list=args.max_per_list, wait_minutes=args.wait_minutes, trigger_run=not args.no_trigger,
            )
            print(json.dumps(summary, ensure_ascii=False))
            if summary["restore_failed"] is not None:
                return 1
        else:
            fixture.build_fixture(
                args.path,
                force=args.force,
                orphan=args.orphan,
                independent=not args.no_independent,
                real=args.real,
                rehearsal=args.rehearsal,
            )
            print(json.dumps({"fixture": str(args.path)}, ensure_ascii=False))
    except (ApiError, RuntimeError, OSError, ValueError, sqlite3.Error) as error:
        print(str(error), file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
