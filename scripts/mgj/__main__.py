"""python3 -m mgj 的命令行入口。"""

import argparse
import json
import sqlite3
import sys
from pathlib import Path

from . import extract, fixture, load, payroll_recon, real, replay, seed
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
    recon_parser.add_argument("--rule-change-months", default="", help="美管加改过提成规则的月份，逗号分隔")

    real_parser = commands.add_parser("real", help="把存档里本店的基础资料导入开发库（dev.sh reset --real 调用）")
    real_parser.add_argument("--db", type=Path, help="存档路径；默认 MGJ_ARCHIVE，再默认主仓库旁 nice-salon 的 readable.sqlite")
    real_parser.add_argument("--check-archive", action="store_true", help="只检查存档是否存在，不导入")
    real_parser.add_argument("--api")
    real_parser.add_argument("--account")
    real_parser.add_argument("--password")
    real_parser.add_argument("--out", type=Path)
    real_parser.add_argument("--accounts-out", type=Path, help="员工开发账号写到这个 JSON（含密码，只放 .dev/）")

    fixture_parser = commands.add_parser("make-fixture", help="写出合成 SQLite 测试存档")
    fixture_parser.add_argument("path", type=Path)
    fixture_parser.add_argument("--force", action="store_true", help="覆盖已存在的文件")
    fixture_parser.add_argument("--orphan", action="store_true")
    fixture_parser.add_argument("--no-independent", action="store_true")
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
            )
            print(
                json.dumps(
                    {
                        "report": str(Path(args.out) / "replay-report.md"),
                        "result": str(Path(args.out) / "replay-result.json"),
                        "bills_total": result["bills_total"],
                        "bills_replayed": result["bills_replayed"],
                        "bills_failed": result["bills_failed"],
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
        else:
            fixture.build_fixture(
                args.path,
                force=args.force,
                orphan=args.orphan,
                independent=not args.no_independent,
                real=args.real,
            )
            print(json.dumps({"fixture": str(args.path)}, ensure_ascii=False))
    except (ApiError, RuntimeError, OSError, ValueError, sqlite3.Error) as error:
        print(str(error), file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
