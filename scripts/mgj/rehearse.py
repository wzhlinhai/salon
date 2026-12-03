"""营业日彩排：把存档里某个周六一整天的事件，按原时刻（加速）发给开发库后端，看 AI 和日结的反应。

前提：开发库已 `dev.sh reset --real`，后端用 `--print-env` 打印的 DEV_CLOCK_START / DEV_CLOCK_SPEED 起好。
脚本不造基础数据，只发当天的事件：员工上下班打卡并入离轮牌、开单（按单据指定与否走 assign_turn）、
团购券核销、结账、开卡、充值，最后到日结时刻跑日结。单据的读取、映射、调用复用 replay.py。
报告（rehearsal.md、rehearsal.json）不含顾客姓名和手机号，员工打码成「员工01…」。
"""

import json
import re
import sqlite3
import time
import urllib.request
from datetime import date as date_type
from datetime import datetime, timedelta, timezone
from decimal import Decimal, InvalidOperation
from pathlib import Path

from . import extract, money, real, replay
from .client import ApiError, Client

TZ = timezone(timedelta(hours=8))
DEFAULT_SPEED = 12
LEAD_MINUTES = 30
PUNCH_MARGIN_MINUTES = 30
SERVICE_MINUTES = 45
CLOSE_DELAY_MINUTES = 5
CLOSE_POLL_MINUTES = 30
CLOSE_LIMIT_HOURS = 12
SAFETY = timedelta(seconds=2)
MAX_SLEEP = 30.0
SETTLE_SECONDS = 120
QUEUE_NAME = "彩排轮牌"
PUNCH_REASON = "营业日彩排"
CLOSE_NOTE = "营业日彩排"
SATURDAY = 5
SATURDAY_WINDOW_DAYS = 84
UNKNOWN_STAFF_DETAIL = "存档员工在系统员工名单里找不到"
PHONE = re.compile(r"1\d{10}")
VALUE_EVENT_TYPES = {"开卡": "open_card", "充值": "recharge_card"}
PRIORITY = {"punch_in": 0, "open_bill": 1, "checkout": 2, "open_card": 3, "recharge_card": 3, "punch_out": 4}

# 日结系统口径的方式编码对应美管加支付方式；团购在系统里合并成一行，平台明细看 channels。
ARCHIVE_TO_SYSTEM = {
    "卡金": "card_principal",
    "赠金": "card_bonus",
    "微信支付": "wechat",
    "支付宝": "alipay",
    "现金": "cash",
    "银联": "unionpay",
    "点评支付": "groupbuy",
    "抖音团购": "groupbuy",
}
SYSTEM_LABELS = {
    "cash": "现金",
    "unionpay": "银联",
    "wechat": "微信",
    "alipay": "支付宝",
    "card_principal": "卡本金",
    "card_bonus": "赠送金",
    "groupbuy": "团购",
}
SALE_METHODS = {name: code for name, code in replay.DIRECT_METHODS.items()}


CLOCK_PATTERN = re.compile(r"^(\d{4}-\d{2}-\d{2}) (\d{2}):(\d{2})(?::(\d{2}))?$")
MAX_UNPARSED_RATIO = 0.05  # 时刻读不出来的单据/事件超过这个比例就报错，不带着缺口彩排


def parse_clock(text):
    """存档时间按门店时区（UTC+8）读成带时区的时刻；'YYYY-MM-DD HH:MM'（存档大多数）和带 ':SS' 的都认，无秒按 :00。"""
    match = CLOCK_PATTERN.match(text.strip())
    if match is None:
        raise ValueError("读不懂存档时刻：" + text)
    day, hour, minute, second = match.groups()
    return datetime.strptime("%s %s:%s:%s" % (day, hour, minute, second or "00"), "%Y-%m-%d %H:%M:%S").replace(tzinfo=TZ)


class SimClock:
    """脚本侧的业务时钟，和后端同一个公式：sim0 + (真实现在 − 真实 t0) × speed。"""

    def __init__(self, sim0, speed, real_now=time.monotonic, sleep=time.sleep):
        self.sim0 = sim0
        self.speed = float(speed)
        self.real_now = real_now
        self.sleep = sleep
        self.real0 = real_now()

    def now(self):
        return self.sim0 + timedelta(seconds=(self.real_now() - self.real0) * self.speed)

    def wait_until(self, target):
        """睡到业务时刻 target；每次最多睡 MAX_SLEEP 真实秒再重算，避免长睡累积偏差。"""
        while True:
            remaining = (target - self.now()).total_seconds()
            if remaining <= 0:
                return
            self.sleep(min(remaining / self.speed, MAX_SLEEP))


def fetch_backend_clock(api, opener=urllib.request.urlopen):
    """读后端 GET /dev/clock，返回 (业务现在, 倍速)；没有这个路径说明后端没带开发时钟。"""
    try:
        with opener(api.rstrip("/") + "/dev/clock", timeout=10) as response:
            body = json.loads(response.read())
    except OSError as error:
        raise RuntimeError("读不到后端的开发时钟（后端要用 --print-env 的变量和 DEV_MODE=1 启动）：" + str(error)) from error
    return datetime.fromisoformat(body["now"]), float(body["speed"])


def _connect(path):
    return sqlite3.connect(extract._readonly_uri(path), uri=True)


def pick_date(conn):
    """默认彩排日：存档最近 12 周内单数最多的周六，同数取最近的；没有周六就报错。"""
    rows = replay._rows(
        conn,
        "SELECT substr(occurred_at, 1, 10), count(*) FROM archive_visits "
        "WHERE occurred_at IS NOT NULL AND occurred_at <> '' GROUP BY 1",
    )
    days = {}
    for day, count in rows:
        try:
            days[datetime.strptime(day, "%Y-%m-%d").date()] = count
        except ValueError:
            continue
    if not days:
        raise RuntimeError("存档里没有单据")
    cutoff = max(days) - timedelta(days=SATURDAY_WINDOW_DAYS)
    saturdays = [(count, day) for day, count in days.items() if day.weekday() == SATURDAY and day >= cutoff]
    if not saturdays:
        raise RuntimeError("存档最近 12 周内没有周六的单据；用 --date 指定")
    return max(saturdays)[1].isoformat()


def load_customer_names(conn, day):
    """当天单据上的顾客姓名，只用来在报告里抹掉。"""
    rows = replay._rows(conn, "SELECT customer_name FROM archive_visits WHERE occurred_at LIKE ?", (day + "%",))
    return [replay._text(row[0]).strip() for row in rows]


def load_value_events(conn, day):
    """当天的开卡、充值事件；存档没有这张表就当没有。"""
    try:
        rows = replay._rows(
            conn,
            "SELECT customer_id, customer_name, occurred_at, event_type, bill_no, card_type, "
            "amount, actual_income, payment_methods FROM archive_member_value_events "
            "WHERE occurred_at LIKE ? AND event_type IN ('开卡', '充值') ORDER BY occurred_at, bill_no",
            (day + "%",),
        )
    except RuntimeError as error:
        if "no such table" in str(error):
            return []
        raise
    events = []
    for customer_id, name, occurred_at, event_type, bill_no, card_type, amount, income, methods in rows:
        events.append(
            {
                "customer_id": replay._id_text(customer_id),
                "customer_name": replay._text(name).strip(),
                "occurred_at": replay._text(occurred_at).strip(),
                "event_type": event_type,
                "ref": replay._text(bill_no).strip(),
                "card_type": replay._text(card_type).strip(),
                "amount": replay._optional_amount(amount),
                "actual_income": replay._optional_amount(income),
                "payment_methods": replay._text(methods),
            }
        )
    return events


def sale_method(text):
    """从存档支付方式文本里取第一个能识别的现场收款方式，识别不出按现金；返回 (编码, 是否默认)。"""
    found = [(text.find(name), code) for name, code in SALE_METHODS.items() if name in text]
    if found:
        return min(found)[1], False
    return "cash", True


def card_amounts(event):
    """开卡/充值：本金取实收，赠送取总额超出实收的部分。"""
    amount = event["amount"] or Decimal("0.00")
    income = event["actual_income"] if event["actual_income"] is not None else amount
    return money.quantize(income), money.quantize(max(amount - income, Decimal("0.00")))


def bill_staff(bill):
    """单据上出现的员工名，按首次出现排序。"""
    items, _mixed = replay.match_staff(replay.parse_items(bill["items"]), replay.parse_staff(bill["staff"]))
    names = []
    for line in items:
        for name in line["staff"]:
            if name not in names:
                names.append(name)
    return names, items


def build_events(bills, value_events, service_minutes=SERVICE_MINUTES, skipped=None):
    """把当天单据和开卡充值事件排成按时刻的事件序列；只读存档，不需要后端。

    每张单拆成开单（单据时刻前 service_minutes 分钟）和结账（单据时刻）；员工在第一次开单前、
    最后一次结账后各 PUNCH_MARGIN_MINUTES 分钟上下班打卡。解析不了员工的单据也保留，开单时会记录失败。
    """
    events = []
    span = {}
    skipped = [] if skipped is None else skipped
    for bill in bills:
        try:
            checkout_at = parse_clock(bill["occurred_at"])
        except ValueError:
            skipped.append(bill["bill_no"])
            continue
        open_at = checkout_at - timedelta(minutes=service_minutes)
        events.append({"at": open_at, "kind": "open_bill", "ref": bill["bill_no"], "bill": bill})
        events.append({"at": checkout_at, "kind": "checkout", "ref": bill["bill_no"], "bill": bill})
        try:
            names, _items = bill_staff(bill)
        except replay.ReplayError:
            names = []
        for name in names:
            first, last = span.get(name, (open_at, checkout_at))
            span[name] = (min(first, open_at), max(last, checkout_at))
    for name, (first, last) in span.items():
        margin = timedelta(minutes=PUNCH_MARGIN_MINUTES)
        events.append({"at": first - margin, "kind": "punch_in", "ref": name, "staff": name})
        events.append({"at": last + margin, "kind": "punch_out", "ref": name, "staff": name})
    for event in value_events:
        kind = VALUE_EVENT_TYPES[event["event_type"]]
        try:
            parse_clock(event["occurred_at"])
        except ValueError:
            skipped.append(event["ref"])
            continue
        events.append({"at": parse_clock(event["occurred_at"]), "kind": kind, "ref": event["ref"], "value": event})
    total = len(bills) + len(value_events)
    if total and len(skipped) / total > MAX_UNPARSED_RATIO:
        raise RuntimeError(
            "有 %d / %d 张单据或开卡充值的时刻读不出来（超过 %d%%），先查存档的 occurred_at 格式：%s"
            % (len(skipped), total, MAX_UNPARSED_RATIO * 100, "、".join(skipped[:5]))
        )
    events.sort(key=lambda e: (e["at"], PRIORITY[e["kind"]], e["ref"]))
    for index, event in enumerate(events, start=1):
        event["seq"] = index
    return events


def clock_env(events, speed):
    """应该怎样起后端：START 取最早事件前 LEAD_MINUTES 分钟（向下取整到分钟）。"""
    if not events:
        raise RuntimeError("这一天没有任何事件")
    start = events[0]["at"] - timedelta(minutes=LEAD_MINUTES)
    start = start.replace(second=0, microsecond=0)
    return {"DEV_CLOCK_START": start.isoformat(), "DEV_CLOCK_SPEED": str(speed)}


def archive_totals(bills, value_events):
    """美管加当天按系统口径的合计：单据支付行 + 开卡充值的实收（按其支付方式）。"""
    totals = {code: Decimal("0.00") for code in SYSTEM_LABELS}
    platforms = {}
    for bill in bills:
        for row in bill["payments"]:
            code = ARCHIVE_TO_SYSTEM.get(row["method"])
            if code is None or row["amount"] is None:
                continue
            totals[code] += money.quantize(row["amount"])
            if code == "groupbuy":
                platforms[row["method"]] = platforms.get(row["method"], Decimal("0.00")) + money.quantize(row["amount"])
    for event in value_events:
        principal, _bonus = card_amounts(event)
        code, _default = sale_method(event["payment_methods"])
        totals[code] += principal
    return totals, platforms


MIN_NAME_CHARS = 2  # 单字顾客名替换会误伤正文，不参与替换
LATE_MINUTES = 1  # 事件实际发出比原时刻晚超过这么多业务分钟，报告里标出


class Masker:
    """员工打码成「员工01…」，并把任何文本里的员工名、顾客名和手机号抹掉。"""

    def __init__(self, customer_names=()):
        self.staff = {}
        self.customers = sorted({n for n in customer_names if n and len(n) >= MIN_NAME_CHARS}, key=len, reverse=True)

    def staff_label(self, name):
        if name not in self.staff:
            self.staff[name] = "员工%02d" % (len(self.staff) + 1)
        return self.staff[name]

    def text(self, value):
        value = replay._text(value)
        for name in sorted(self.staff, key=len, reverse=True):
            value = value.replace(name, self.staff[name])
        for name in self.customers:
            value = value.replace(name, "[顾客]")
        return PHONE.sub("[手机号]", value)


class Rehearsal:
    """一次彩排的运行状态：后端客户端、名称到编号的映射、逐事件结果和失败记录。"""

    def __init__(self, client, clock, masker, context, queue_id, card_types):
        self.client = client
        self.clock = clock
        self.masker = masker
        self.context = context
        self.queue_id = queue_id
        self.card_types = card_types
        self.bills = {}
        self.cards = {}
        self.failures = []
        self.log = []
        self.skipped_opens = 0
        self.released_turns = 0

    def fail(self, event, error, kind=None):
        if isinstance(error, ApiError):
            status, detail = error.status, replay._text(error.detail)
        elif isinstance(error, replay.ReplayError):
            status, detail = error.reason, error.detail
            if error.reason == "unknown_staff":  # replay.prepare_bill 的 detail 带存档员工名，这个名字 Masker 可能没登记
                detail = UNKNOWN_STAFF_DETAIL
        else:
            status, detail = type(error).__name__, str(error)
        self.failures.append(
            {
                "at": self.clock.now().isoformat(),
                "kind": kind or event["kind"],
                "ref": self.masker.text(event["ref"]),
                "status": status,
                "detail": self.masker.text(detail),
            }
        )

    def staff_id(self, name):
        employee = self.context["staff_by_name"].get(name)
        if employee is None:
            raise replay.ReplayError("unknown_staff", UNKNOWN_STAFF_DETAIL)
        return employee["id"]

    def customer_cards(self, customer_id):
        if customer_id not in self.cards:
            self.cards[customer_id] = self.client.op("list_customer_cards", {"customer_id": customer_id}).get("items") or []
        return self.cards[customer_id]

    def find_card(self, customer_id, card_type):
        cards = [card for card in self.customer_cards(customer_id) if card.get("status", "active") == "active"]
        named = [card for card in cards if card_type and card.get("card_type_name") == card_type]
        pool = named or ([] if card_type else cards)
        if len(pool) != 1:
            raise replay.ReplayError("unknown_card", card_type or "卡种为空")
        return pool[0]["id"]

    def punch(self, event, joining):
        staff_id = self.staff_id(event["staff"])
        self.client.op(
            "add_punch", {"staff_id": staff_id, "at": event["at"].isoformat(), "reason": PUNCH_REASON}
        )
        self.client.op(
            "join_rotation" if joining else "leave_rotation", {"queue_id": self.queue_id, "staff_id": staff_id}
        )

    def open_bill(self, event):
        bill = event["bill"]
        record = replay.new_record(bill)
        self.bills[bill["bill_no"]] = {"record": record}
        try:
            if bill["customer_kind"] == "会员" and any(row["method"] in replay.CARD_METHODS for row in bill["payments"]):
                self.context["card_map"][(bill["customer_id"], bill["card_type"])] = self.member_card(bill)
            prepared = replay.prepare_bill(bill, self.context, record)
            order = replay.open_bill_order(self.client, prepared, self.context, record)
        except Exception as error:  # noqa: BLE001 - 单张单的失败只记录
            replay.failure_record(record, error)
            self.fail(event, error)
            return
        self.bills[bill["bill_no"]].update(prepared=prepared, order=order)
        # 轮牌失败不影响这张单的成交，只记一笔 assign_turn 失败。轮牌占用的人一律是单上第一位服务员工
        # （存档里实际做的人），和结账时被推进轮牌的人是同一个；点客与否只决定 designated。
        try:
            names, _items = bill_staff(bill)
            if not names:
                raise replay.ReplayError("no_service_staff", "单上没有服务员工，不接轮牌")
            turn = {
                "order_id": order["id"],
                "queue_id": self.queue_id,
                "designated": prepared["designated"],
                "staff_id": self.staff_id(names[0]),
            }
            self.client.op("assign_turn", turn)
            self.bills[bill["bill_no"]]["turn_staff"] = turn["staff_id"]
        except Exception as error:  # noqa: BLE001
            self.fail(event, error, "assign_turn")

    def member_card(self, bill):
        """会员单的卡：顾客在开发库里的那张同名卡；没有映射就让 prepare_bill 报 unknown_customer。"""
        customer_id = self.context["customer_map"].get(bill["customer_id"])
        if customer_id is None or bill["card_type"] == "":
            return None
        return self.find_card(customer_id, bill["card_type"])

    def checkout(self, event):
        bill = event["bill"]
        state = self.bills.get(bill["bill_no"])
        if state is None or "order" not in state:
            self.failures.append(
                {
                    "at": self.clock.now().isoformat(),
                    "kind": "checkout",
                    "ref": bill["bill_no"],
                    "status": "skipped",
                    "detail": "开单没成功，跳过结账",
                }
            )
            return
        try:
            replay.checkout_bill_order(self.client, bill, state["prepared"], state["order"], self.context, state["record"])
        except Exception as error:  # noqa: BLE001
            replay.failure_record(state["record"], error)
            self.fail(event, error)
            self.release_turn(event, state)

    def release_turn(self, event, state):
        """结账没成的单：撤销这张单占的轮牌（不算一轮），员工回到等待，后面的单才接得上（#479）。"""
        staff_id = state.get("turn_staff")
        if staff_id is None:
            return
        try:
            self.client.op("release_turn", {"queue_id": self.queue_id, "staff_id": staff_id})
            self.released_turns += 1
        except Exception as error:  # noqa: BLE001
            self.fail(event, error, "release_turn")

    def card_sale(self, event):
        value = event["value"]
        customer_id = self.context["customer_map"].get(value["customer_id"])
        if customer_id is None:
            raise replay.ReplayError("unknown_customer", "来源顾客未映射")
        principal, bonus = card_amounts(value)
        method, _default = sale_method(value["payment_methods"])
        top_up = {
            "principal": money.money(principal),
            "bonus": money.money(bonus),
            "sales_staff_ids": [self.context["owner_id"]],
            # 纯赠送（本金 0）没有收款，后端不接受金额 0 的收款行。
            "payments": [{"method": method, "amount": money.money(principal)}] if principal > 0 else [],
        }
        if event["kind"] == "open_card":
            type_id = self.card_types.get(value["card_type"])
            if type_id is None:
                raise replay.ReplayError("unknown_card_type", value["card_type"] or "卡种为空")
            if any(card.get("card_type_name") == value["card_type"] for card in self.customer_cards(customer_id)):
                # 存档导入时这张卡已经在了：不重复开，后面的刷卡和充值落在导入的卡上
                self.skipped_opens += 1
                return
            self.client.op("open_card", {"customer_id": customer_id, "card_type_id": type_id, **top_up})
            self.cards.pop(customer_id, None)
        else:
            card_id = self.find_card(customer_id, value["card_type"])
            self.client.op("recharge_card", {"card_id": card_id, **top_up})

    def emit(self, event):
        entry = {
            "seq": event["seq"],
            "at": event["at"].isoformat(),
            "kind": event["kind"],
            "ref": self.masker.staff_label(event["ref"]) if "staff" in event else event["ref"],
            "emitted_at": self.clock.now().isoformat(),
        }
        before = len(self.failures)
        try:
            if event["kind"] == "punch_in":
                self.punch(event, True)
            elif event["kind"] == "punch_out":
                self.punch(event, False)
            elif event["kind"] == "open_bill":
                self.open_bill(event)
            elif event["kind"] == "checkout":
                self.checkout(event)
            else:
                self.card_sale(event)
        except Exception as error:  # noqa: BLE001 - 单个事件失败不中断彩排
            self.fail(event, error)
        entry["ok"] = len(self.failures) == before
        self.log.append(entry)


def _staff_rows(client):
    rows = client.op("list_staff").get("staff") or []
    return {row["name"]: row for row in rows if row.get("active", True)}


def _customer_map(client):
    """dev.sh reset --real 导入的顾客：来源顾客编号 → 开发库顾客编号。"""
    batch = real._committed_batch(client, "import.xlsx")
    if batch is None:
        return {}
    detail = client.op("get_import_batch", {"batch_id": batch})
    return {
        row["source_key"]: row["entity_id"]
        for row in detail.get("rows") or []
        if row.get("kind") == "customer" and row.get("entity_id") and row.get("source_key")
    }


def setup(client, scheme, day_staff):
    """彩排前的设置（不造基础数据）：岗位、项目岗位、类别、门店设置、提成方案、轮牌队列。"""
    settings = client.op("get_settings", {})
    today = replay._text(settings.get("business_date")).strip()
    if today == "":
        raise RuntimeError("get_settings 没有返回 business_date")
    positions = replay.setup_positions(client)
    items = replay.setup_items(client, positions)
    items, categories = replay.setup_categories(client, scheme.get("categories") or [], items, positions)
    staff_by_name = _staff_rows(client)
    replay.apply_settings(client, scheme.get("settings") or {}, today)
    normalized = replay.resolve_scheme(
        scheme.get("commission") or {},
        {name: row["id"] for name, row in staff_by_name.items()},
        {name: item["id"] for name, item in items.items()},
        positions,
        {name: category["id"] for name, category in categories.items()},
    )
    client.op("save_commission_scheme", {"effective_from": today, "scheme": normalized})
    queues = client.op("list_rotation_queues").get("entries") or []
    queue = next((q for q in queues if q.get("active", True)), None)
    if queue is None:
        queue = client.op("create_rotation_queue", {"name": QUEUE_NAME})
    members = [staff_by_name[name]["id"] for name in day_staff if name in staff_by_name]
    client.op("set_queue_members", {"queue_id": queue["id"], "staff_ids": members})
    return {
        "today": today,
        "items_by_name": items,
        "staff_by_name": staff_by_name,
        "queue_id": queue["id"],
        "card_types": {t["name"]: t["id"] for t in client.op("list_card_types").get("items") or []},
    }


def _load_accounts(path):
    if path is None or not Path(path).exists():
        return []
    return json.loads(Path(path).read_text(encoding="utf-8"))


def collect_ai(api, client, accounts, masker, day, client_factory):
    """读 AI 的产出：各员工的提醒（每人自己登录读）、可见草稿、门店 AI 运行。不含正文和顾客信息。"""
    reminders = []
    drafts = {}
    readers = [("老板", client)]
    notes = []
    for account in accounts:
        try:
            other = client_factory(api)
            other.login(account["account"], account["password"])
        except (ApiError, OSError, KeyError) as error:
            notes.append("员工账号登录失败：" + masker.staff_label(account.get("name", "")) + " " + masker.text(error))
            continue
        readers.append((masker.staff_label(account["name"]), other))
    for label, reader in readers:
        for item in reader.op("list_my_reminders").get("items") or []:
            reminders.append(
                {
                    "recipient": label,
                    "tier": item.get("tier"),
                    "subject_kind": item.get("subject_kind"),
                    "sent_at": item.get("sent_at"),
                    "read": item.get("read_at") is not None,
                    "replies": len(item.get("replies") or []),
                }
            )
        for draft in reader.op("list_drafts").get("drafts") or []:
            drafts[draft["id"]] = {
                "operation": draft.get("operation"),
                "status": draft.get("status"),
                "created_at": draft.get("created_at"),
            }
    runs = client.op("list_ai_runs", {"scope": "store", "limit": 200}).get("runs") or []
    by_status = {}
    failed = []
    for run in runs:
        by_status[run.get("status")] = by_status.get(run.get("status"), 0) + 1
        if run.get("last_error"):
            failed.append({"updated_at": run.get("updated_at"), "error": masker.text(run["last_error"])})
    reminders = [r for r in reminders if _hour_day(r["sent_at"]) >= day]
    return {
        "reminders": reminders,
        "drafts": sorted(drafts.values(), key=lambda d: replay._text(d["created_at"])),
        "ai_runs": {"count": len(runs), "by_status": by_status, "failed": failed},
        "notes": notes,
    }


def _hour_day(text):
    try:
        return datetime.fromisoformat(replay._text(text).replace("Z", "+00:00")).astimezone(TZ).date().isoformat()
    except ValueError:
        return ""


def _hour(text):
    try:
        return datetime.fromisoformat(replay._text(text).replace("Z", "+00:00")).astimezone(TZ).strftime("%H:00")
    except ValueError:
        return "未知"


def hourly(bills, records, ai):
    """每个整点：单据数（存档）、结成功数、AI 提醒数按类型。"""
    table = {}

    def row(hour):
        return table.setdefault(hour, {"hour": hour, "bills": 0, "replayed": 0, "reminders": {}})

    for bill in bills:
        try:
            hour = parse_clock(bill["occurred_at"]).strftime("%H:00")
        except ValueError:
            hour = "未知"
        row(hour)["bills"] += 1
        if records.get(bill["bill_no"], {}).get("status") == "replayed":
            row(hour)["replayed"] += 1
    for reminder in ai["reminders"]:
        hour = _hour(reminder["sent_at"])
        kinds = row(hour)["reminders"]
        kinds[reminder["tier"]] = kinds.get(reminder["tier"], 0) + 1
    return [table[hour] for hour in sorted(table)]


def figures_by_method(figures):
    out = {}
    for line in (figures.get("on_site") or []) + (figures.get("non_site") or []):
        try:
            out[line["method"]] = money.quantize(line["amount"])
        except (InvalidOperation, KeyError, TypeError):
            continue
    return out


def close_day(client, clock, day, close_delay):
    """等到营业日换日后跑日结：实际到账取系统应收，只验证数，不制造差异。"""
    next_day = datetime.combine(date_type.fromisoformat(day) + timedelta(days=1), datetime.min.time(), tzinfo=TZ)
    clock.wait_until(next_day + timedelta(minutes=close_delay))
    limit = next_day + timedelta(hours=CLOSE_LIMIT_HOURS)
    while True:
        current = replay._text(client.op("get_settings", {}).get("business_date")).strip()
        if current > day:
            break
        if clock.now() >= limit:
            raise RuntimeError("营业日 " + current + " 一直没有换日，日结做不了")
        clock.wait_until(clock.now() + timedelta(minutes=CLOSE_POLL_MINUTES))
    figures = client.op("preview_day_close", {"date": day})
    system = figures_by_method(figures)
    zero = Decimal("0.00")
    closed = client.op(
        "close_day",
        {
            "date": day,
            "cash_counted": money.money(system.get("cash", zero)),
            "unionpay_actual": money.money(system.get("unionpay", zero)),
            "wechat_actual": money.money(system.get("wechat", zero)),
            "alipay_actual": money.money(system.get("alipay", zero)),
            "note": CLOSE_NOTE,
        },
    )
    return figures, closed


def failure_summary(failures):
    """失败的调用按 (kind, 状态, 文字) 计数，次数降序，同数按首次出现的先后。"""
    counts = {}
    for item in failures:
        key = (item["kind"], str(item["status"]), item["detail"])
        counts[key] = counts.get(key, 0) + 1
    rows = [{"kind": k[0], "status": k[1], "detail": k[2], "count": n} for k, n in counts.items()]
    return sorted(rows, key=lambda row: -row["count"])


def settled_bills(bills, records):
    """结账成功的单（replay 记录的 status 为 replayed）。"""
    return [bill for bill in bills if records.get(bill["bill_no"], {}).get("status") == "replayed"]


# 口径和 replay._our_payment_totals 一致：卡取后端拆好的 principal/bonus，团购只取 our_groupbuy
# （所以支付行里 method 为 groupbuy 的行不计，免得重复）。
def settled_system_totals(bills, records):
    """结账成功的单在系统里的各方式合计：取结账返回的支付行（卡拆本金和赠送金）和团购核销，不查全天数据。"""
    totals = {code: Decimal("0.00") for code in SYSTEM_LABELS}
    for bill in bills:
        record = records[bill["bill_no"]]
        for payment in record.get("our_payments") or []:
            method = payment.get("method")
            if method == "card":
                card = payment.get("card") or {}
                totals["card_principal"] += money.quantize(card.get("principal", "0"))
                totals["card_bonus"] += money.quantize(card.get("bonus", "0"))
            elif method in totals and method != "groupbuy":
                totals[method] += money.quantize(payment.get("amount", "0"))
        for groupbuy in record.get("our_groupbuy") or []:
            totals["groupbuy"] += money.quantize(groupbuy.get("amount", "0"))
    return totals


def compare(archive, system):
    rows = []
    for code, label in SYSTEM_LABELS.items():
        ours = system.get(code, Decimal("0.00"))
        rows.append(
            {
                "method": code,
                "label": label,
                "archive": money.money(archive[code]),
                "system": money.money(ours),
                "difference": money.money(ours - archive[code]),
            }
        )
    return rows


def late_events(log, late_minutes):
    """实际发出时刻比原时刻晚超过 late_minutes 个业务分钟的事件。"""
    late = []
    for entry in log:
        lag = (datetime.fromisoformat(entry["emitted_at"]) - datetime.fromisoformat(entry["at"])).total_seconds() / 60
        if lag > late_minutes:
            late.append({"seq": entry["seq"], "kind": entry["kind"], "at": entry["at"], "lag_minutes": round(lag, 1)})
    return late


def late_notes(late, show=5):
    if not late:
        return []
    head = "；".join("#%d %s 晚 %s 分钟" % (e["seq"], e["kind"], e["lag_minutes"]) for e in late[:show])
    return ["有 %d 个事件比原时刻晚发超过 %d 个业务分钟（后端或网络慢）：%s。" % (len(late), LATE_MINUTES, head)]


def render(result):
    lines = ["# 营业日彩排报告", ""]
    lines.append("彩排日：%s；倍速 %s；事件 %d 个，失败 %d 个。" % (result["date"], result["speed"], len(result["events"]), len(result["failures"])))
    lines += ["", "## 每个整点", "", "| 整点 | 存档单数 | 结成功 | AI 提醒（类型×条数） |", "| --- | --- | --- | --- |"]
    for row in result["hourly"]:
        reminders = "、".join("%s×%d" % (kind, count) for kind, count in sorted(row["reminders"].items())) or "无"
        lines.append("| %s | %d | %d | %s |" % (row["hour"], row["bills"], row["replayed"], reminders))
    lines += ["", "## AI 提醒", ""]
    for item in result["reminders"]:
        lines.append("- %s：%s（%s），收件人 %s%s" % (item["sent_at"], item["tier"], item["subject_kind"], item["recipient"], "，已读" if item["read"] else ""))
    if not result["reminders"]:
        lines.append("没有。")
    lines += ["", "## AI 草稿", ""]
    for item in result["drafts"]:
        lines.append("- %s：%s（%s）" % (item["created_at"], item["operation"], item["status"]))
    if not result["drafts"]:
        lines.append("没有。")
    runs = result["ai_runs"]
    lines += ["", "## AI 运行", "", "门店收件箱 %d 次运行：%s。" % (runs["count"], "、".join("%s %d" % kv for kv in sorted(runs["by_status"].items(), key=str)) or "无")]
    for item in runs["failed"]:
        lines.append("- 失败：%s %s" % (item["updated_at"], item["error"]))
    lines += ["", "## 失败汇总", "", "| 调用 | 状态 | 文字 | 次数 |", "| --- | --- | --- | --- |"]
    for row in result["failure_summary"]:
        lines.append("| %s | %s | %s | %d |" % (row["kind"], row["status"], row["detail"].replace("|", "/"), row["count"]))
    if not result["failure_summary"]:
        lines.append("| 无 | | | 0 |")
    lines += ["", "## 失败的调用", ""]
    for item in result["failures"]:
        lines.append("- %s %s %s：%s %s" % (item["at"], item["kind"], item["ref"], item["status"], item["detail"]))
    if not result["failures"]:
        lines.append("没有。")
    lines += ["", "## 日结", ""]
    day_close = result["day_close"]
    if day_close is None:
        lines.append("日结没有完成：" + result["day_close_error"])
    else:
        lines.append("日结版本 %s，营业日 %s。" % (day_close["version"], day_close["business_date"]))
    lines += ["", "## 和美管加当天合计对比（系统口径）", "", "| 方式 | 美管加 | 系统 | 差额 |", "| --- | --- | --- | --- |"]
    for row in result["comparison"]:
        lines.append("| %s | %s | %s | %s |" % (row["label"], row["archive"], row["system"], row["difference"]))
    lines.append("")
    lines.append("全部一致。" if result["totals_match"] else "有差额，见上表。")
    lines += ["", "## 只算结账成功的单（%d 张）" % result["settled_count"], "", "| 方式 | 美管加 | 系统 | 差额 |", "| --- | --- | --- | --- |"]
    for row in result["settled_comparison"]:
        lines.append("| %s | %s | %s | %s |" % (row["label"], row["archive"], row["system"], row["difference"]))
    lines.append("")
    lines.append("全部一致。" if result["settled_totals_match"] else "有差额，见上表。")
    if result["notes"]:
        lines += ["", "## 备注", ""] + ["- " + note for note in result["notes"]]
    return "\n".join(lines) + "\n"


def run(
    db_path,
    api,
    account,
    password,
    scheme_path,
    out_dir,
    date=None,
    speed=DEFAULT_SPEED,
    accounts_path=None,
    *,
    clock=None,
    client_factory=Client,
    sleep=time.sleep,
    settle_seconds=SETTLE_SECONDS,
    service_minutes=SERVICE_MINUTES,
    close_delay=CLOSE_DELAY_MINUTES,
):
    """按存档彩排一天；clock 给定时用它（测试），否则从后端 /dev/clock 同步。"""
    with open(scheme_path, encoding="utf-8") as source:
        scheme = json.load(source)
    out = Path(out_dir)
    out.mkdir(parents=True, exist_ok=True)
    conn = _connect(db_path)
    try:
        day = date or pick_date(conn)
        bills = replay.load_month_bills(conn, day)
        value_events = load_value_events(conn, day)
        customer_names = load_customer_names(conn, day)
    finally:
        conn.close()
    unparsed = []
    events = build_events(bills, value_events, service_minutes, unparsed)
    if not events:
        raise RuntimeError(day + " 没有事件可彩排")
    if clock is None:
        sim_now, backend_speed = fetch_backend_clock(api)
        clock = SimClock(sim_now, backend_speed, sleep=sleep)
    if abs(clock.speed - float(speed)) > 1e-9:
        raise RuntimeError("--speed %s 和后端时钟倍速 %s 不一致；后端要按 --print-env 重起" % (speed, clock.speed))
    if clock.now() > events[0]["at"]:
        raise RuntimeError("后端业务时钟已经过了第一个事件的时刻；按 --print-env 重起后端再跑")

    client = client_factory(api)
    client.login(account, password)
    names = []
    for event in events:
        if "staff" in event and event["staff"] not in names:
            names.append(event["staff"])
    masker = Masker(customer_names + [e["customer_name"] for e in value_events])
    for name in names:
        masker.staff_label(name)
    prepared = setup(client, scheme, names)
    for name in sorted(row["name"] for row in client.op("list_staff").get("staff") or []):
        masker.staff_label(name)
    context = {
        "customer_map": _customer_map(client),
        "card_map": {},
        "items_by_name": prepared["items_by_name"],
        "staff_by_name": prepared["staff_by_name"],
        "deals": {},
        "deals_by_name": replay.load_groupbuy_deals(client),
        "owner_id": _owner_id(account, prepared["staff_by_name"]),
    }
    rehearsal = Rehearsal(client, clock, masker, context, prepared["queue_id"], prepared["card_types"])
    for event in events:
        clock.wait_until(event["at"] + SAFETY)
        rehearsal.emit(event)

    day_close = day_close_error = None
    figures = {}
    try:
        figures, day_close = close_day(client, clock, day, close_delay)
    except (ApiError, RuntimeError) as error:
        day_close_error = masker.text(error)
        rehearsal.failures.append({"at": clock.now().isoformat(), "kind": "close_day", "ref": day, "status": "failed", "detail": day_close_error})
    sleep(settle_seconds)
    ai = collect_ai(api, client, _load_accounts(accounts_path), masker, day, client_factory)

    late = late_events(rehearsal.log, LATE_MINUTES)
    archive, platforms = archive_totals(bills, value_events)
    rows = compare(archive, figures_by_method(figures))
    records = {number: state["record"] for number, state in rehearsal.bills.items()}
    settled = settled_bills(bills, records)
    settled_archive, _settled_platforms = archive_totals(settled, [])
    settled_rows = compare(settled_archive, settled_system_totals(settled, records))
    result = {
        "date": day,
        "speed": speed,
        "clock_env": clock_env(events, speed),
        "events": rehearsal.log,
        "hourly": hourly(bills, records, ai),
        "reminders": ai["reminders"],
        "drafts": ai["drafts"],
        "ai_runs": ai["ai_runs"],
        "failures": rehearsal.failures,
        "failure_summary": failure_summary(rehearsal.failures),
        "day_close": None
        if day_close is None
        else {"version": day_close.get("version"), "business_date": day_close.get("business_date"), "differences": day_close.get("differences")},
        "day_close_error": day_close_error,
        "comparison": rows,
        "archive_groupbuy_platforms": {k: money.money(v) for k, v in platforms.items()},
        "totals_match": day_close is not None and all(Decimal(r["difference"]) == 0 for r in rows),
        "settled_count": len(settled),
        "settled_comparison": settled_rows,
        "settled_totals_match": all(Decimal(r["difference"]) == 0 for r in settled_rows),
        "late_events": late,
        "unparsed_time": unparsed,
        "notes": ai["notes"]
        + late_notes(late)
        + (
            ["有 %d 张单据或开卡充值的时刻读不出来，已跳过，系统合计会因此和美管加有差额：%s。" % (len(unparsed), "、".join(unparsed[:5]))]
            if unparsed
            else []
        )
        + [
            "卡余额是存档截止日导入的最终余额，不是彩排当天的余额；结账报「卡余额不足」属彩排口径，不是系统问题。",
            "开卡前已有同卡种的卡（存档导入）就跳过开卡，共跳过 %d 次；开卡前的刷卡用的是导入时的最终余额，不是当天开卡时的余额。"
            % rehearsal.skipped_opens,
            "结账没成的单撤销了它占的轮牌（不算一轮、员工回到等待），共撤销 %d 次；撤销的是这名员工手上整段服务。"
            % rehearsal.released_turns,
            "员工考勤在存档里没有，打卡由当天各人第一张单前 %d 分钟、最后一张单后 %d 分钟推出；单据只有一个时刻，按它结账、提前 %d 分钟开单。"
            % (PUNCH_MARGIN_MINUTES, PUNCH_MARGIN_MINUTES, service_minutes)
        ],
    }
    (out / "rehearsal.json").write_text(json.dumps(result, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")
    (out / "rehearsal.md").write_text(render(result), encoding="utf-8")
    return result


def _owner_id(account, staff_by_name):
    """开卡充值的销售员工：登录账号对应的员工。"""
    for row in staff_by_name.values():
        if row.get("login_account") == account:
            return row["id"]
    raise RuntimeError("找不到账号 " + account + " 对应的员工，开卡充值没有销售员工")


def print_env(db_path, date=None, speed=DEFAULT_SPEED, service_minutes=SERVICE_MINUTES):
    """只读存档，返回 (彩排日, 两行环境变量文本)。"""
    conn = _connect(db_path)
    try:
        day = date or pick_date(conn)
        bills = replay.load_month_bills(conn, day)
        value_events = load_value_events(conn, day)
    finally:
        conn.close()
    env = clock_env(build_events(bills, value_events, service_minutes), speed)
    return day, "\n".join(key + "=" + value for key, value in env.items())
