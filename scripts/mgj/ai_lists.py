"""触发门店 AI 的回访清单，并把四类名单连同依据导出，给店主逐条标「对 / 不该提 / 漏了谁」（#431）。

导出里有顾客真名，只放 .dev/ 下，不提交、不外发。
只读现有业务操作；触发回访清单的办法是把设置 ai_revisit_list_at 临时改成最近的一分钟，跑完再改回。
"""

import csv
import json
import signal
import subprocess
import sys
import time
from datetime import datetime, timedelta, timezone
from pathlib import Path

from . import rehearse, replay, xlsx
from .client import ApiError, Client

MAX_PER_LIST = 150
WAIT_MINUTES = 10.0
PAGE = 100
POLL_SECONDS = 5.0
LEAD_SECONDS = 90
SETTING_KEY = "ai_revisit_list_at"
PERIODIC_KEY = "revisit_list"
RESULT_LIMIT = 200
SCAN_RUNS = 30
SHANGHAI = timezone(timedelta(hours=8))

LIST_AI = "AI 回访清单"
LIST_DUE = "该回来了"
LIST_BALANCE = "卡里有余额"
LIST_STAFF = "交给负责员工的提醒"
LISTS = (LIST_AI, LIST_DUE, LIST_BALANCE, LIST_STAFF)

REASON_LABELS = {"card_balance": "卡里还有余量", "lapsed": "好久没来"}
HEADERS = [
    "顾客", "名单类别", "AI 给的理由", "AI 调用结果", "依据：上次到店日", "依据：平时间隔天数",
    "依据：卡余额", "依据：次卡余次", "依据：负责员工", "对 / 不该提 / 漏了谁",
]
LABEL_COLUMN = HEADERS[-1]
MISSING_EVIDENCE = "查不到依据"


def _text(value):
    return replay._text(value)


def backend_now(api):
    """后端业务时钟的现在；没带开发时钟就用本机的上海时间。"""
    try:
        now, _speed = rehearse.fetch_backend_clock(api)
        return now
    except RuntimeError:
        return datetime.now(SHANGHAI)


def _periodic_key(payload):
    if not isinstance(payload, dict):
        return None
    if payload.get("periodic_key"):
        return payload["periodic_key"]
    return _periodic_key(payload.get("payload"))


def is_revisit_run(detail):
    return any(_periodic_key(event.get("payload")) == PERIODIC_KEY for event in detail.get("events") or [])


def run_finished(detail):
    run = detail.get("run") or {}
    events = [event for event in detail.get("events") or [] if _periodic_key(event.get("payload")) == PERIODIC_KEY]
    if events and all(event.get("status") in ("done", "failed") for event in events):
        return True
    return run.get("status") == "closed"


def _setting(client):
    listing = client.op("get_settings", {})
    for item in listing.get("settings") or []:
        if item.get("key") == SETTING_KEY:
            return listing, item
    raise RuntimeError("get_settings 里没有 " + SETTING_KEY)


class Terminated(BaseException):
    """收到 SIGTERM：转成异常，让 finally 有机会把设置改回去。"""


def _on_term(_signum, _frame):
    raise Terminated("收到 SIGTERM")


def _event_day(text):
    try:
        return datetime.fromisoformat(_text(text).replace("Z", "+00:00")).astimezone(SHANGHAI).date()
    except ValueError:
        return None


def revisit_failures(details):
    """回访清单运行里失败的事件或最近错误，写成备注。"""
    notes = []
    for detail in details:
        error = (detail.get("run") or {}).get("last_error")
        failed = [event for event in detail.get("events") or [] if event.get("status") == "failed"]
        if error or failed:
            reason = error or "；".join(_text(event.get("last_error")) for event in failed)
            notes.append("回访清单运行失败（%s）：%s" % ((detail.get("run") or {}).get("id"), _brief(reason, 200)))
    return notes


def trigger(client, api, wait_minutes=WAIT_MINUTES, now_fn=None, sleep=time.sleep, monotonic=time.monotonic, poll=POLL_SECONDS):
    """把回访清单时刻改到最近的一分钟，等新运行出现并结束，最后无论如何改回原值；返回 (运行详情列表, 备注, 没改回的原值)。

    每个营业日只能触发一次：当天已出过回访清单，下一次会被推到明天。
    """
    now_fn = now_fn or (lambda: backend_now(api))
    listing, setting = _setting(client)
    original = None if setting.get("is_default") else setting.get("value")
    now = now_fn()
    target = now + timedelta(seconds=LEAD_SECONDS)
    if (now + timedelta(seconds=LEAD_SECONDS + wait_minutes * 60)).date() != now.date():
        raise RuntimeError("离午夜太近（要留出提前量加 %g 分钟等待），排不到今天；明早再跑" % wait_minutes)
    for detail in existing_revisit_runs(client):
        if any(_event_day(event.get("created_at")) == now.date() for event in detail.get("events") or []):
            raise RuntimeError("今天已经出过回访清单：每个营业日只能触发一次，再改时刻也会被推到明天；明天再跑，或 reset 后重来")
    known = {run["id"] for run in client.op("list_ai_runs", {"scope": "store", "limit": RESULT_LIMIT}).get("runs") or []}
    clock = target.strftime("%H:%M")
    notes = []
    found = []
    changed = False
    try:
        previous = signal.signal(signal.SIGTERM, _on_term)
    except ValueError:
        previous = None
    try:
        changed = True
        client.op("change_setting", {"key": SETTING_KEY, "value": clock, "effective_from": listing["business_date"]})
        deadline = monotonic() + wait_minutes * 60
        while monotonic() < deadline:
            sleep(poll)
            runs = client.op("list_ai_runs", {"scope": "store", "limit": RESULT_LIMIT}).get("runs") or []
            found = []
            for run in runs:
                if run["id"] in known:
                    continue
                detail = client.op("get_ai_run", {"scope": "store", "id": run["id"]})
                if is_revisit_run(detail):
                    found.append(detail)
            if found and all(run_finished(detail) for detail in found):
                notes += revisit_failures(found)
                return found, notes, restore(client, original, changed, notes)
        raise RuntimeError(
            "等了 %g 分钟没看到回访清单运行结束：后端要用 AI_AGENT=on 和模型密钥启动，ai_revisit_per_staff 要大于 0；"
            "另外每个营业日只能触发一次，当天已出过清单时下一次会被推到明天" % wait_minutes
        )
    except BaseException:
        restore(client, original, changed, notes)
        raise
    finally:
        if previous is not None:
            signal.signal(signal.SIGTERM, previous)


def restore(client, original, changed, notes):
    """把 ai_revisit_list_at 改回原值；失败不抛，醒目打印原值并返回它（没失败返回 None）。重新读营业日，避免跨日后 effective_from 过期。"""
    if not changed:
        return None
    try:
        day = client.op("get_settings", {})["business_date"]
        client.op("change_setting", {"key": SETTING_KEY, "value": original, "effective_from": day})
        return None
    except BaseException as error:  # noqa: BLE001 -- 含 KeyboardInterrupt、坏 JSON：改回失败必须留下原值
        message = "!!! 没能把 %s 改回原值（原值 %s，没有就是默认值），请手工改回：%s" % (SETTING_KEY, "默认值" if original is None else original, error)
        notes.append(message)
        print(message, file=sys.stderr)
        return {"value": original}


def existing_revisit_runs(client):
    """不触发时，从最近的门店运行里找回访清单那几次。"""
    runs = client.op("list_ai_runs", {"scope": "store", "limit": SCAN_RUNS}).get("runs") or []
    details = []
    for run in runs:
        detail = client.op("get_ai_run", {"scope": "store", "id": run["id"]})
        if is_revisit_run(detail):
            details.append(detail)
    return details


def assign_calls(detail):
    """一次运行里全部 assign_revisit 调用：[(参数字典, 工具结果文字)]。"""
    steps = detail.get("steps") or []
    results = {step.get("tool_call_id"): _text(step.get("text")) for step in steps if step.get("role") == "tool"}
    calls = []
    for step in steps:
        if step.get("role") != "assistant":
            continue
        for call in step.get("tool_calls") or []:
            if call.get("name") != "assign_revisit":
                continue
            try:
                arguments = json.loads(call.get("arguments") or "{}")
            except ValueError:
                arguments = {}
            if isinstance(arguments, dict):
                calls.append((arguments, results.get(call.get("id"), "")))
    return calls


def _brief(text, limit=80):
    text = " ".join(_text(text).split())
    return text if len(text) <= limit else text[:limit] + "…"


def _overview(client, customer_id, cache):
    if customer_id not in cache:
        items = client.op("list_customer_overview", {"customer_id": customer_id, "limit": 1}).get("items") or []
        cache[customer_id] = items[0] if items else None
    return cache[customer_id]


def _name(item):
    if not item:
        return "（查不到这位顾客）"
    return _text((item.get("customer") or {}).get("name")) or "（未留姓名）"


def _evidence(item, staff_names=None):
    """依据四列加负责员工：上次到店日、平时间隔天数、卡余额、次卡余次、员工。"""
    if not item:
        return [MISSING_EVIDENCE, "", "", "", "、".join(staff_names or [])]
    staff = staff_names if staff_names is not None else [_text(ref.get("name")) for ref in item.get("last_visit_staff") or []]
    return [
        _text(item.get("last_visit_date")),
        _text(item.get("cycle_days")),
        _text(item.get("stored_balance")),
        _text(item.get("count_remaining")),
        "、".join(staff),
    ]


def _row(name, kind, reason, result, evidence):
    return [name, kind, reason, result, *evidence, ""]


def ai_rows(client, details, staff_names, cache, limit):
    rows = []
    for detail in details:
        for arguments, result in assign_calls(detail):
            if len(rows) >= limit:
                return rows
            customer_id = _text(arguments.get("customer_id"))
            item = _overview(client, customer_id, cache) if customer_id else None
            label = REASON_LABELS.get(_text(arguments.get("reason")), _text(arguments.get("reason")))
            reason = label + ("：" + _text(arguments.get("script")) if arguments.get("script") else "")
            assigned = staff_names.get(_text(arguments.get("staff_id")))
            rows.append(_row(_name(item), LIST_AI, reason, _brief(result), _evidence(item, [assigned] if assigned else None)))
    return rows


def overview_rows(client, segment, kind, sort, limit):
    rows = []
    offset = 0
    while len(rows) < limit:
        page = client.op(
            "list_customer_overview", {"segment": segment, "sort": sort, "limit": min(PAGE, limit - len(rows)), "offset": offset}
        )
        items = page.get("items") or []
        for item in items:
            if kind == LIST_DUE:
                reason = "该回来了：已超出平时间隔 %s 天，距上次到店 %s 天" % (_text(item.get("overdue_days")), _text(item.get("days_since_last_visit")))
            else:
                reason = "卡里有余额：储值 %s、次卡 %s 次（系统没有「快用完」的线，这里是所有有余额的顾客）" % (
                    _text(item.get("stored_balance")), _text(item.get("count_remaining")))
            rows.append(_row(_name(item), kind, reason, "", _evidence(item)))
        offset += len(items)
        if len(items) < PAGE or offset >= int(page.get("total") or 0):
            break
    return rows[:limit]


def staff_rows(api, client, accounts, cache, limit, client_factory):
    """每位员工登录读自己的回访提醒（list_my_revisits）；没有开发账号的员工跳过并计数。"""
    readers = [("老板", client)]
    for account in accounts:
        try:
            other = client_factory(api)
            other.login(account["account"], account["password"])
        except (ApiError, OSError, KeyError):
            continue
        readers.append((_text(account.get("name")), other))
    active = [row for row in client.op("list_staff").get("staff") or [] if row.get("active", True)]
    rows = []
    for label, reader in readers:
        for entry in reader.op("list_my_revisits").get("items") or []:
            if len(rows) >= limit:
                break
            item = _overview(client, _text(entry.get("customer_id")), cache)
            reason = REASON_LABELS.get(_text(entry.get("reason")), _text(entry.get("reason")))
            if entry.get("script"):
                reason += "：" + _text(entry["script"])
            result = "状态 %s%s" % (_text(entry.get("status")), "，顾客反应 " + _text(entry["reaction"]) if entry.get("reaction") else "")
            evidence = _evidence(item, [label])
            rows.append(_row(_text(entry.get("customer_name")) or _name(item), LIST_STAFF, reason, result, evidence))
    return rows, max(len(active) - len(readers), 0)


def write_outputs(out_dir, lists):
    """xlsx 每类一张表；csv 把四类合在一起。"""
    out_dir = Path(out_dir)
    out_dir.mkdir(parents=True, exist_ok=True)
    xlsx.write_workbook(out_dir / "ai-lists.xlsx", [(name, HEADERS, lists[name]) for name in LISTS])
    with (out_dir / "ai-lists.csv").open("w", encoding="utf-8-sig", newline="") as handle:
        writer = csv.writer(handle)
        writer.writerow(HEADERS)
        for name in LISTS:
            writer.writerows(lists[name])


def _load_accounts(path):
    if path is None or not Path(path).exists():
        return []
    return json.loads(Path(path).read_text(encoding="utf-8"))


def dev_roots():
    """允许放导出的 .dev 目录：本工作树的，加主仓库的（git common dir 的上一级）。"""
    here = Path(__file__).resolve().parent
    roots = [here.parent.parent / ".dev"]
    try:
        common = subprocess.run(
            ["git", "rev-parse", "--path-format=absolute", "--git-common-dir"], cwd=here, capture_output=True, text=True, check=True
        ).stdout.strip()
        if common:
            roots.append(Path(common).parent / ".dev")
    except (OSError, subprocess.CalledProcessError):
        pass
    return [root.resolve() for root in roots]


def check_out_dir(out_dir):
    """导出含顾客真名：只准写在仓库的 .dev/ 下。"""
    target = Path(out_dir).resolve()
    for root in dev_roots():
        if target == root or root in target.parents:
            return target
    raise RuntimeError("--out 必须在仓库 .dev/ 下（导出含顾客真名，不能放到会被提交的地方）：" + str(out_dir))


def run(api, account, password, out_dir, accounts_path=None, max_per_list=MAX_PER_LIST, wait_minutes=WAIT_MINUTES,
        trigger_run=True, client_factory=None, trigger_fn=None):
    check_out_dir(out_dir)
    client_factory = client_factory or Client
    client = client_factory(api)
    client.login(account, password)
    notes = []
    restore_failed = None
    if trigger_run:
        details, notes, restore_failed = (trigger_fn or trigger)(client, api, wait_minutes)
    else:
        details = existing_revisit_runs(client)
    staff_names = {row["id"]: _text(row.get("name")) for row in client.op("list_staff").get("staff") or []}
    cache = {}
    accounts = _load_accounts(accounts_path)
    lists = {
        LIST_AI: ai_rows(client, details, staff_names, cache, max_per_list),
        LIST_DUE: overview_rows(client, "due", LIST_DUE, "overdue", max_per_list),
        LIST_BALANCE: overview_rows(client, "balance", LIST_BALANCE, "last_visit", max_per_list),
    }
    lists[LIST_STAFF], staff_without_account = staff_rows(api, client, accounts, cache, max_per_list, client_factory)
    write_outputs(out_dir, lists)
    return {
        "out": str(out_dir),
        "revisit_runs": len(details),
        "rows": {name: len(lists[name]) for name in LISTS},
        "staff_without_account": staff_without_account,
        "evidence_missing": sum(1 for rows in lists.values() for row in rows if row[4] == MISSING_EVIDENCE),
        "restore_failed": restore_failed,
        "notes": notes,
        "warning": "导出含顾客真名，只留本机 .dev/ 下，不要提交或外发",
    }
