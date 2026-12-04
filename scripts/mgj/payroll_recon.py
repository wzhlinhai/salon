"""多月工资对账：每月 reset、seed、回放、锁工资月，再和美管加月度提成对比。

员工在报告里一律打码成“员工01、员工02…”，真实姓名到编号的对照不写出；
报告不含顾客姓名和手机号。金额全部按分用 Decimal 计算。
"""

import json
import re
import shlex
import subprocess
from decimal import Decimal, InvalidOperation
from pathlib import Path

from . import money, money_invariants, replay, seed
from .client import ApiError, Client

DEFAULT_THRESHOLD = "50"
DETAIL_LIMIT = 200
DEFAULT_RESET_TIMEOUT = 1800
PHONE_PATTERN = re.compile(r"(?<!\d)1\d{2}[ -]?\d{4}[ -]?\d{4}(?!\d)")

PAYMENT_SPLIT = "支付方式比例"
CARD_DISCOUNT = "卡折扣"
MULTI_STAFF = "多人分业绩"
MANUAL_PRICE = "手工改价"
UNCLASSIFIED = "未能归类"
CATEGORIES = (PAYMENT_SPLIT, CARD_DISCOUNT, MULTI_STAFF, MANUAL_PRICE, UNCLASSIFIED)


def _month_index(month):
    if not replay.MONTH_PATTERN.match(month):
        raise ValueError("月份格式是 YYYY-MM：" + month)
    return int(month[:4]) * 12 + int(month[5:]) - 1


def _month_text(index):
    return f"{index // 12:04d}-{index % 12 + 1:02d}"


def parse_months(text):
    """解析 '2025-10..2026-09'（闭区间）或单个月，返回按时间排列的月份列表。"""
    parts = [part.strip() for part in text.split("..")]
    if len(parts) > 2:
        raise ValueError("--months 只能是 YYYY-MM 或 YYYY-MM..YYYY-MM")
    start = _month_index(parts[0])
    end = _month_index(parts[-1])
    if start > end:
        raise ValueError("--months 起始月晚于结束月：" + text)
    return [_month_text(index) for index in range(start, end + 1)]


def parse_rule_change_months(text):
    """解析逗号分隔的月份列表；空串返回空集合。"""
    months = set()
    for part in (text or "").split(","):
        part = part.strip()
        if part == "":
            continue
        _month_index(part)
        months.add(part)
    return months


def _shorten(text, names):
    """先把已知员工姓名和手机号打码，再截断，避免姓名被截断位置劈开后漏掉。"""
    text = replay._text(text).replace("\n", " ")
    for name in sorted(names, key=len, reverse=True):
        if name:
            text = text.replace(name, "员工**")
    text = PHONE_PATTERN.sub("手机号**", text)
    return text[:DETAIL_LIMIT]


def _described(category, raw, names):
    """失败说明：原因类别 + 打码后的短文本。"""
    return category + "：" + _shorten(raw, names)


def _archive_names(conn):
    """存档里所有月份的员工标签姓名，供失败文本打码用；读不到就算了。"""
    names = set()
    try:
        rows = conn.execute(
            "SELECT DISTINCT employee_label FROM business_employee_commission_monthly "
            "WHERE employee_label IS NOT NULL"
        ).fetchall()
    except Exception:  # noqa: BLE001 - 只是尽力多打码
        return names
    for (label,) in rows:
        parsed = replay.parse_employee_label(label)
        if parsed is not None:
            names.add(parsed["name"])
    return names


def _reset(command, out_dir, month, timeout=DEFAULT_RESET_TIMEOUT):
    """执行重置命令，输出写进日志文件；失败或超时就中止整个对账。"""
    log_dir = Path(out_dir) / "logs"
    log_dir.mkdir(parents=True, exist_ok=True)
    log_path = log_dir / ("reset-" + month + ".log")
    with open(log_path, "w", encoding="utf-8") as log:
        try:
            completed = subprocess.run(
                command, stdout=log, stderr=subprocess.STDOUT, check=False, timeout=timeout
            )
        except subprocess.TimeoutExpired as error:
            raise RuntimeError(
                month + " 的重置命令超过 " + str(timeout) + " 秒仍未结束，日志 " + str(log_path)
            ) from error
    if completed.returncode != 0:
        raise RuntimeError(
            month + " 的重置命令失败，退出码 " + str(completed.returncode)
            + "，日志 " + str(log_path)
        )


def _lock(client, payroll_month):
    """锁工资月；被拒时返回原始 detail，由调用方在最后统一打码。"""
    try:
        client.op("lock_payroll_month", {"month": payroll_month})
    except ApiError as error:
        return {"status": "not_locked", "detail": replay._text(error.detail)}
    return {"status": "locked", "detail": ""}


def _ours_from_payroll(payroll):
    out = {}
    for line in payroll.get("lines") or []:
        name = replay._text((line.get("staff") or {}).get("name")).strip()
        if name == "":
            continue
        if name in out:
            raise RuntimeError("工资表里有重名员工，无法按姓名对应美管加")
        item = replay._change(line.get("item_commission"))
        consume = replay._change(line.get("consume_commission"))
        labor = replay._change(line.get("labor_commission"))
        out[name] = {
            "item": item,
            "consume": consume,
            "labor": labor,
            "sale": replay._change(line.get("sale_commission")),
            "total": item + consume + labor,
        }
    return out


def classify_sources(records):
    """按员工归类单据来源：返回 {员工: {类别: {bills, involved, price_delta}}} 和无法归属的单数。

    涉及业绩是该员工在涉及行里的份额（行金额 ÷ 该行人数，按分）；一张单可以同时属于多个类别，
    所以各类别不相加。已回放的单看支付拆分、多人分业绩、手工改价；没回放的单按失败原因，
    card_discount_mismatch 归卡折扣，其余都是“未能归类”。
    """
    out = {}
    unattributed = 0

    def add(name, category, bill_no, share, delta=None):
        entry = out.setdefault(name, {}).setdefault(
            category,
            {"bills": set(), "involved": Decimal("0.00"), "price_delta": Decimal("0.00")},
        )
        entry["bills"].add(bill_no)
        entry["involved"] += share
        if delta is not None:
            entry["price_delta"] += delta

    for record in records:
        lines = record.get("lines") or []
        if not lines:
            if record["status"] != "replayed":
                unattributed += 1
            continue
        replayed = record["status"] == "replayed"
        split_differs = False
        if replayed:
            source_principal, source_bonus = replay._source_card_split(record)
            our_principal, our_bonus = replay._our_card_split(record)
            split_differs = source_principal + source_bonus != 0 and (
                source_principal != our_principal or source_bonus != our_bonus
            )
        bill_no = record["bill_no"]
        for line in lines:
            staff = line["staff"]
            count = len(staff)
            if count == 0:
                continue
            amount = money.quantize(line["amount"])
            share = money.quantize(amount / count)
            for name in staff:
                if not replayed:
                    category = (
                        CARD_DISCOUNT
                        if record.get("reason") == "card_discount_mismatch"
                        else UNCLASSIFIED
                    )
                    add(name, category, bill_no, share)
                    continue
                if split_differs:
                    add(name, PAYMENT_SPLIT, bill_no, share)
                if count >= 2:
                    add(name, MULTI_STAFF, bill_no, share)
                listed = line.get("list_price")
                if listed is not None and money.quantize(listed) != amount:
                    delta = money.quantize((amount - money.quantize(listed)) / count)
                    add(name, MANUAL_PRICE, bill_no, share, delta)
    return out, unattributed


def _sources_for(categories):
    """把一位员工的类别汇总排成列表；没有任何可归属单据时给一条“未能归类”。"""
    sources = []
    for category in CATEGORIES:
        entry = (categories or {}).get(category)
        if entry is None:
            continue
        source = {
            "category": category,
            "bills": len(entry["bills"]),
            "involved": money.money(entry["involved"]),
        }
        if category == MANUAL_PRICE:
            source["price_delta"] = money.money(entry["price_delta"])
        sources.append(source)
    if not sources:
        sources.append(
            {"category": UNCLASSIFIED, "bills": 0, "involved": "0.00",
             "note": "该员工当月没有可归属的单据行"}
        )
    return sources


def _staff_order(employees_by_month):
    """真实姓名 → 稳定排序键：先按存档里的员工编号，再按姓名。"""
    keys = {}
    for staff in employees_by_month:
        for row in staff:
            number = row["number"]
            key = (0, int(number), "") if number.isdigit() else (1, 0, number)
            if row["name"] not in keys or key < keys[row["name"]]:
                keys[row["name"]] = key
    return keys


def _month_entry(month, rule_change):
    return {
        "month": month,
        "status": "failed",
        "detail": "",
        "rule_change": rule_change,
        "system_month": "",
        "lock": {"status": "", "detail": ""},
        "bills_total": 0,
        "bills_replayed": 0,
        "bills_failed": 0,
        "failure_counts": {},
        "unattributed_bills": 0,
        "rows": [],
        "no_mgj_rows": [],
    }


def _build_rows(source_commission, ours, categories, threshold):
    rows = []
    for name in sorted(source_commission):
        mgj = source_commission.get(name, {}).get("item_commission", Decimal("0.00"))
        ours_total = ours.get(name, {}).get("total", Decimal("0.00"))
        difference = mgj - ours_total
        over = abs(difference) > threshold
        row = {
            "_name": name,
            "mgj": money.money(mgj),
            "ours": money.money(ours_total),
            "difference": money.money(difference),
            "over_threshold": over,
        }
        row["sources"] = _sources_for(categories.get(name)) if over else []
        rows.append(row)
    return rows


def _no_mgj_rows(source_commission, ours):
    """本系统工资表有、美管加当月提成表没有的员工；不计入差额统计。"""
    return [
        {"_name": name, "ours": money.money(ours[name]["total"])}
        for name in sorted(set(ours) - set(source_commission))
    ]


def _total_row(rows):
    mgj = sum((Decimal(row["mgj"]) for row in rows), Decimal("0.00"))
    ours = sum((Decimal(row["ours"]) for row in rows), Decimal("0.00"))
    return {
        "mgj": money.money(mgj),
        "ours": money.money(ours),
        "difference": money.money(mgj - ours),
    }


def run(
    db_path,
    months,
    api,
    account,
    password,
    scheme_path,
    out_dir,
    catalog_path,
    reset_cmd,
    threshold=DEFAULT_THRESHOLD,
    rule_change_months=(),
    reset_timeout=DEFAULT_RESET_TIMEOUT,
    db_container=None,
):
    """逐月 reset、seed、回放、锁工资月、取工资表，写 payroll-recon.json / .md 并返回结果。

    某月出任何异常都只记成该月失败并继续；重置命令失败或超时则停止，后面的月份记为未执行。
    无论哪种情况，已跑完的月份都照常写进报告。
    """
    try:
        threshold = money.quantize(threshold)
        if not threshold.is_finite():
            raise InvalidOperation("not finite")
    except (InvalidOperation, ValueError) as error:
        raise ValueError("--threshold 必须是数字（元）：" + str(threshold)) from error
    if threshold < 0:
        raise ValueError("--threshold 不能是负数")
    command = shlex.split(reset_cmd)
    if not command:
        raise ValueError("--reset-cmd 不能为空")
    rule_change_months = set(rule_change_months)
    out = Path(out_dir)
    out.mkdir(parents=True, exist_ok=True)

    entries = [_month_entry(month, month in rule_change_months) for month in months]
    names_by_month = []
    all_names = set()
    conn = replay._readonly_connect(db_path)
    try:
        all_names |= _archive_names(conn)
        stopped = ""
        for entry in entries:
            month = entry["month"]
            if stopped:
                entry["status"] = "skipped"
                entry["_category"] = "未执行"
                entry["_raw"] = stopped
                continue
            try:
                _reset(command, out, month, reset_timeout)
            except RuntimeError as error:
                stopped = "前面的月份重置失败，没有继续"
                entry["_category"] = "重置失败"
                entry["_raw"] = str(error)
                continue
            records = []
            try:
                employees = replay.monthly_employees(conn, month)
                names_by_month.append(employees["staff"])
                all_names |= {row["name"] for row in employees["staff"]}
                seed.run(api, account, password, catalog_path)
                replay_options = {} if db_container is None else {"db_container": db_container}
                result = replay.run(
                    db_path,
                    month,
                    api,
                    account,
                    password,
                    scheme_path,
                    out / "replay" / month,
                    records_out=records,
                    **replay_options,
                )
                payroll_month = replay._text(result["business_date"])[:7]
                client = Client(api)
                client.login(account, password)
                entry["lock"] = _lock(client, payroll_month)
                payroll = client.op("get_payroll", {"month": payroll_month})
                ours = _ours_from_payroll(payroll)
                all_names |= set(ours)
                categories, unattributed = classify_sources(records)
                rows = _build_rows(employees["commission"], ours, categories, threshold)
                no_mgj_rows = _no_mgj_rows(employees["commission"], ours)
                failure_counts = {
                    reason: value["count"]
                    for reason, value in sorted(result["failure_counts"].items())
                }
                entry.update(
                    {
                        "status": "ok",
                        "system_month": payroll_month,
                        "bills_total": result["bills_total"],
                        "bills_replayed": result["bills_replayed"],
                        "bills_failed": result["bills_failed"],
                        "failure_counts": failure_counts,
                        "unattributed_bills": unattributed,
                        "rows": rows,
                        "no_mgj_rows": no_mgj_rows,
                    }
                )
                if "money_invariants" in result:
                    entry["money_invariants"] = money_invariants.summary(result["money_invariants"])
            except Exception as error:  # noqa: BLE001 - 任何异常只算这个月失败
                entry["status"] = "failed"
                entry["_category"] = type(error).__name__
                entry["_raw"] = str(error)
    finally:
        conn.close()

    row_names = {
        row["_name"]
        for entry in entries
        for row in entry["rows"] + entry["no_mgj_rows"]
    }
    keys = _staff_order(names_by_month)
    ordered = sorted(row_names, key=lambda name: (keys.get(name, (2, 0, name)), name))
    mask = {name: "员工" + format(index, "02d") for index, name in enumerate(ordered, start=1)}
    for entry in entries:
        if entry["status"] != "ok":
            entry["detail"] = _described(
                entry.pop("_category", "未知"), entry.pop("_raw", ""), all_names
            )
        entry.pop("_category", None)
        entry.pop("_raw", None)
        entry["lock"]["detail"] = _shorten(entry["lock"]["detail"], all_names)
        for row in entry["rows"]:
            row["employee"] = mask[row.pop("_name")]
        entry["rows"].sort(key=lambda row: row["employee"])
        for row in entry["no_mgj_rows"]:
            row["employee"] = mask[row.pop("_name")]
        entry["no_mgj_rows"].sort(key=lambda row: row["employee"])
        entry["totals"] = _total_row(entry["rows"])

    result = _summarize(months, entries, threshold, rule_change_months, len(mask))
    (out / "payroll-recon.json").write_text(
        json.dumps(result, ensure_ascii=False, indent=2, sort_keys=True) + "\n",
        encoding="utf-8",
    )
    (out / "payroll-recon.md").write_text(render_report(result), encoding="utf-8")
    return result


def _summarize(months, entries, threshold, rule_change_months, staff_count):
    normal = [e for e in entries if e["status"] == "ok" and not e["rule_change"]]
    rule = [e for e in entries if e["status"] == "ok" and e["rule_change"]]

    def stats(group):
        cells = sum(len(e["rows"]) for e in group)
        over = sum(1 for e in group for row in e["rows"] if row["over_threshold"])
        return {"months": len(group), "cells": cells, "over_threshold": over,
                "within_threshold": cells - over}

    notes = [
        "差额 = 美管加提成 − 本系统提成。美管加取 business_employee_commission_monthly.item_commission；"
        "本系统取工资表该员工的 item + consume + labor 提成（卡销售提成没有回放，不计入）。",
        "回放把所有单建在本系统当前营业日，所以工资月取本系统营业日所在月，不是存档月。",
        "来源类别只说明该员工的哪些单据行带有这类差异，不是提成差额的拆分；一张单可属于多个类别，"
        "各类别不相加。涉及业绩是该员工在涉及行里的份额（行金额 ÷ 该行人数）。",
        "员工按存档里的员工编号排序后编号，真实姓名与编号的对照没有写入报告。",
    ]
    if any(e["lock"]["status"] == "not_locked" for e in entries):
        notes.append(
            "有月份没能锁定工资月（回放的单在今天，当月还没结束时后端不允许锁定），"
            "这些月的本系统提成取自未锁定月的现算工资表，数据和锁定后一致。"
        )
    return {
        "months_requested": list(months),
        "threshold": money.money(threshold),
        "rule_change_months": sorted(rule_change_months),
        "staff_count": staff_count,
        "summary": {
            "compared": stats(normal),
            "rule_change": stats(rule),
            "failed_months": [e["month"] for e in entries if e["status"] != "ok"],
        },
        "months": entries,
        "notes": notes,
    }


def _cell(value):
    return replay._text(value).replace("|", "\\|").replace("\n", " ")


def _month_table(entry):
    lines = [
        "| 员工 | 美管加提成 | 本系统提成 | 差额 | 超过阈值 |",
        "|---|---:|---:|---:|---|",
    ]
    for row in entry["rows"]:
        lines.append(
            f"| {row['employee']} | {row['mgj']} | {row['ours']} | {row['difference']} "
            f"| {'是' if row['over_threshold'] else ''} |"
        )
    totals = entry["totals"]
    lines.append(f"| 合计 | {totals['mgj']} | {totals['ours']} | {totals['difference']} | |")
    return lines


def _source_lines(entry):
    lines = []
    for row in entry["rows"]:
        if not row["over_threshold"]:
            continue
        parts = []
        for source in row["sources"]:
            text = f"{source['category']} {source['bills']} 单，涉及业绩 {source['involved']}"
            if "price_delta" in source:
                text += f"（改价差 {source['price_delta']}）"
            if source.get("note"):
                text += "（" + source["note"] + "）"
            parts.append(text)
        lines.append(
            f"- {entry['month']} {row['employee']} 差额 {row['difference']}：" + "；".join(parts)
        )
    return lines


def _money_line(summary):
    if summary["status"] != "ok":
        return "钱的不变量：巡检没有运行成功。"
    bad = [name + " " + str(count) for name, count in summary["violations"].items() if count]
    return "钱的不变量：" + ("违反 " + str(summary["total_violations"]) + " 项（" + "、".join(bad) + "）；示例见该月回放报告。" if bad else "全部为 0。")


def _month_section(entry):
    lines = ["### " + entry["month"], ""]
    if entry["status"] != "ok":
        lines += [("未执行：" if entry["status"] == "skipped" else "回放未完成：") + _cell(entry["detail"]), ""]
        return lines
    lock = entry["lock"]
    lock_text = "已锁定" if lock["status"] == "locked" else "未能锁定（" + _cell(lock["detail"]) + "）"
    lines.append(
        f"系统工资月 {entry['system_month']}，{lock_text}；单据 {entry['bills_total']}，"
        f"回放 {entry['bills_replayed']}，失败 {entry['bills_failed']}。"
    )
    if entry["failure_counts"]:
        lines.append(
            "失败原因："
            + "、".join(f"{reason} {count}" for reason, count in entry["failure_counts"].items())
            + (f"；其中 {entry['unattributed_bills']} 张单无法归属到员工"
               if entry["unattributed_bills"] else "")
            + "。"
        )
    if "money_invariants" in entry:
        lines.append(_money_line(entry["money_invariants"]))
    lines.append("")
    lines += _month_table(entry)
    sources = _source_lines(entry)
    if sources:
        lines += ["", "超过阈值的来源："] + sources
    lines.append("")
    return lines


def render_report(result):
    """把对账结果渲染成只含打码员工名的 Markdown。"""
    summary = result["summary"]
    compared = summary["compared"]
    lines = [
        "# 工资对账报告",
        "",
        f"月份：{result['months_requested'][0]} 至 {result['months_requested'][-1]}，"
        f"共 {len(result['months_requested'])} 个月；差额阈值 ¥{result['threshold']}；员工 {result['staff_count']} 人（已打码）。",
        "",
        "## 总览",
        "",
        "| 项 | 数量 |",
        "|---|---:|",
        f"| 参与对账的月份 | {compared['months']} |",
        f"| 月 × 员工单元格 | {compared['cells']} |",
        f"| 差额不超过阈值 | {compared['within_threshold']} |",
        f"| 对不上（差额超过阈值） | {compared['over_threshold']} |",
        "",
    ]
    normal = [e for e in result["months"] if not e["rule_change"]]
    lines += ["## 逐月对比", ""]
    for entry in normal:
        lines += _month_section(entry)
    rule = [e for e in result["months"] if e["rule_change"]]
    lines += ["## 规则变化月份", ""]
    if rule:
        rule_stats = summary["rule_change"]
        lines += [
            "这些月美管加中途改过提成规则，不硬对，也不计入上面的“对不上”："
            f"{rule_stats['cells']} 个单元格，其中差额超过阈值 {rule_stats['over_threshold']} 个。",
            "",
        ]
        for entry in rule:
            lines += _month_section(entry)
    else:
        lines += ["没有指定规则变化的月份。", ""]
    no_mgj = [e for e in result["months"] if e["no_mgj_rows"]]
    lines += ["## 美管加没有提成记录", ""]
    if no_mgj:
        lines += [
            "这些员工在本系统工资表里有，但美管加当月提成表里没有（多为已离职、按单据补建的员工）；"
            "不计入差额统计和总览。",
            "",
            "| 月份 | 员工 | 本系统提成 |",
            "|---|---|---:|",
        ]
        for entry in no_mgj:
            for row in entry["no_mgj_rows"]:
                lines.append(f"| {entry['month']} | {row['employee']} | {row['ours']} |")
        lines.append("")
    else:
        lines += ["没有。", ""]
    if summary["failed_months"]:
        lines += ["## 回放未完成的月份", "", "、".join(summary["failed_months"]), ""]
    lines += ["## 说明", ""] + ["- " + note for note in result["notes"]] + [""]
    return "\n".join(lines)
