"""把存档近 6 个月的到店记录补进开发库，让回访、久未到店、卡快用完有真实底数可算（#431，开发专用）。

默认只写 checkouts、orders、order_items、order_item_positions、零金额 day_closes（外加一个空规则的 settings_snapshots 行供 orders 引用），
不写 order_payments、performance_entries、guest_visits、card_ledger、card_count_ledger，所以收款、业绩、提成、客数和卡余额都不变。
显式传 --with-payments 时额外导入散客单（按后端开单口径建无手机号的未建档 customers 行）、团购核销（groupbuy_deals、
coupon_redemptions，点评支付→meituan、抖音团购→douyin）、模拟收款（order_payments）、客次（guest_visits）、
业绩（performance_entries）、匹配金额的日结实收，并清理近 6 个月真实新客在 import_batch_records 里的 customer 标记，
仍绝不碰 card_ledger、card_count_ledger、cards、red_packets，保证导入的真实卡余额不受影响。
直接经开发库容器的 psql 在一个事务里插入，不走后端业务操作（业务操作只能写当天的单）。

输出只有条数和日期，不写顾客或员工姓名、手机号。
"""

import json
import sqlite3
import subprocess
import uuid
from collections import Counter
from datetime import date, datetime, timedelta
from decimal import Decimal, ROUND_HALF_UP

from . import extract, money, rehearse, replay
from .client import Client

MONTHS = 6
# 存档最后一张单平移到「当前营业日的前天」：不碰昨天和今天，免得日结简报看到「昨天有营业没日结」。
LAG_DAYS = 2
BATCH_ROWS = 400
NAMESPACE = uuid.UUID("5d0c7a52-3f8e-4d57-9a0e-431a0b1c9e11")
TZ_SUFFIX = "+08:00"
SNAPSHOT_DIGEST_SQL = "md5('{}'::jsonb::text)"
SLOT_LIMIT = 3

# 默认模式只写这几张表；history 测试断言默认脚本里不出现别的 INSERT/UPDATE/DELETE 目标。
WRITTEN_TABLES = ("settings_snapshots", "checkouts", "orders", "order_items", "order_item_positions", "day_closes")
WRITTEN_TABLES_WITH_PAYMENTS = (
    "settings_snapshots", "customers", "checkouts", "orders", "order_items", "order_item_positions",
    "groupbuy_deals", "coupon_redemptions", "order_payments", "guest_visits", "performance_entries", "day_closes",
)
DAY_CLOSE_NOTE = "历史到店导入（开发库，金额为零）"
DAY_CLOSE_PAYMENTS_NOTE = "历史到店导入（开发库，含模拟收款）"
ON_SITE_METHODS = (("cash", "现金"), ("unionpay", "银联"), ("wechat", "微信"), ("alipay", "支付宝"))
NON_SITE_METHODS = (
    ("card_principal", "卡本金"), ("card_bonus", "卡赠送金"), ("count", "扣次"),
    ("red_packet", "红包"), ("debt", "挂账"), ("groupbuy", "团购"),
)
PAYMENT_KEYWORDS = (("现金", "cash"), ("银联", "unionpay"), ("微信", "wechat"), ("支付宝", "alipay"))
GROUPBUY_KEYWORDS = (("点评支付", "meituan"), ("抖音团购", "douyin"))
GROUPBUY_DEAL_NAMES = {"meituan": "历史团购（美团/点评）", "douyin": "历史团购（抖音）"}
CUSTOMER_COLUMNS = ("tenant_id", "store_id", "id", "gender", "created_by", "created_at")
DAY_CLOSE_COLUMNS = (
    "tenant_id", "store_id", "business_date", "version", "system", "differences",
    "cash_counted", "unionpay_actual", "wechat_actual", "alipay_actual", "note", "created_by",
)
CHECKOUT_COLUMNS = ("tenant_id", "store_id", "id", "business_date", "checked_out_by", "at")
ORDER_COLUMNS = (
    "tenant_id", "store_id", "id", "customer_id", "gender", "designated", "status",
    "settings_snapshot_id", "business_date", "opened_by", "opened_at", "checkout_id",
)
ITEM_COLUMNS = (
    "tenant_id", "store_id", "id", "order_id", "item_id", "item_name", "price", "price_source",
    "added_by", "added_at", "item_kind", "category_id", "category_ratio",
)
POSITION_COLUMNS = ("tenant_id", "store_id", "order_item_id", "slot", "position_id", "required", "staff_id")
GROUPBUY_DEAL_COLUMNS = (
    "tenant_id", "store_id", "id", "platform", "name", "purchase_price", "item_id", "active", "created_by", "created_at",
)
COUPON_REDEMPTION_COLUMNS = (
    "tenant_id", "store_id", "id", "platform", "coupon_code", "idempotency_key", "status", "redeemed_at",
    "redeemed_by", "order_id", "created_at", "deal_id", "purchase_price", "store_price", "linked_at", "order_payment_id",
)
PAYMENT_COLUMNS = ("tenant_id", "store_id", "id", "checkout_id", "order_id", "method", "amount", "coupon_redemption_id")
GUEST_VISIT_COLUMNS = (
    "tenant_id", "store_id", "business_date", "order_id", "checkout_id",
    "settings_snapshot_id", "staff_id", "share", "designated", "gender",
)
PERFORMANCE_COLUMNS = (
    "tenant_id", "store_id", "kind", "business_date", "order_id", "order_item_id", "checkout_id",
    "settings_snapshot_id", "slot", "position_id", "staff_id", "method", "paid_amount",
    "commission_paid_amount", "ratio", "category_ratio", "amount", "commission_amount", "member",
)

CONTEXT_SQL = """
SELECT json_build_object(
  'stores', (SELECT coalesce(json_agg(json_build_object('tenant_id', tenant_id, 'id', id)), '[]'::json) FROM stores),
  'orders', (SELECT count(*) FROM orders),
  'customers', (SELECT coalesce(json_object_agg(r.source_key, r.entity_id), '{}'::json)
                FROM import_batch_rows r JOIN import_batches b ON b.id = r.batch_id
                WHERE r.kind = 'customer' AND r.entity_id IS NOT NULL AND b.status = 'committed'),
  'customers_with_phone', (SELECT coalesce(json_agg(id), '[]'::json)
                           FROM customers WHERE phone IS NOT NULL AND merged_into IS NULL),
  'staff', (SELECT coalesce(json_agg(json_build_object('id', id, 'name', name, 'active', active, 'position_id', position_id, 'login_account', login_account)), '[]'::json) FROM staff),
  'items', (SELECT coalesce(json_agg(json_build_object('id', i.id, 'name', i.name, 'kind', i.kind, 'active', i.active,
                  'category_id', i.category_id, 'ratio', c.performance_ratio)), '[]'::json)
            FROM items i LEFT JOIN item_categories c ON c.tenant_id = i.tenant_id AND c.id = i.category_id),
  'positions', (SELECT coalesce(json_agg(json_build_object('id', id, 'name', name, 'active', active)), '[]'::json) FROM positions)
)
"""


class HistoryError(RuntimeError):
    """导入前的检查没过。"""


class Psql:
    """经 docker exec 在开发库容器里跑 psql。"""

    def __init__(self, container):
        self.container = container

    def _run(self, args, text):
        command = ["docker", "exec", "-i", self.container, "psql", "-U", "postgres", "-d", "postgres", "-v", "ON_ERROR_STOP=1", *args]
        try:
            done = subprocess.run(command, input=text, capture_output=True, text=True, check=False)
        except OSError as error:
            raise HistoryError("跑不起 docker：" + str(error)) from error
        if done.returncode != 0:
            raise HistoryError("psql 失败（容器 " + self.container + "）：" + done.stderr.strip()[:400])
        return done.stdout

    def query_json(self, sql):
        return json.loads(self._run(["-tA"], sql).strip())

    def execute(self, script):
        return self._run(["--single-transaction", "-f", "-"], script)


def default_container(env):
    """开发库容器名，和 scripts/dev.sh 一致：salon-dev-db-$DEV_DB_PORT（默认 55432）。"""
    return "salon-dev-db-" + (env.get("DEV_DB_PORT") or "55432")


def months_back(day, months):
    """往前推整数个日历月，日号超出该月天数时取月末。"""
    index = day.year * 12 + (day.month - 1) - months
    year, month = divmod(index, 12)
    month += 1
    first_next = date(year + (month == 12), month % 12 + 1, 1)
    last = (first_next - timedelta(days=1)).day
    return date(year, month, min(day.day, last))


def parse_when(text):
    """'2026-09-01 10:00:00'、'2026-09-01 10:00' 或带 T 的写法；读不出来返回 None。"""
    text = extract._text(text).strip().replace("T", " ")
    for length, fmt in ((19, "%Y-%m-%d %H:%M:%S"), (16, "%Y-%m-%d %H:%M"), (10, "%Y-%m-%d")):
        try:
            return datetime.strptime(text[:length], fmt)
        except ValueError:
            continue
    return None


def business_date_of(when, day_end="00:00"):
    """时刻所属营业日：当天营业日结束时间之前的时刻算前一天（同后端 settings.businessDate）。"""
    if when.strftime("%H:%M") < day_end:
        return (when - timedelta(days=1)).date()
    return when.date()


def groupbuy_platform(text):
    """从存档 payment_methods 识别团购平台（点评支付→meituan，抖音团购→douyin），不是团购返回 None。"""
    raw = extract._text(text)
    found = [(raw.find(word), platform) for word, platform in GROUPBUY_KEYWORDS if word in raw]
    if found:
        return min(found)[1]
    return None


def payment_method(text):
    """把存档 payment_methods 映射成不碰卡流水的收款方式；点评支付/抖音团购归 groupbuy，卡/红包/空/其他一律归 wechat。"""
    if groupbuy_platform(text) is not None:
        return "groupbuy"
    raw = extract._text(text)
    found = [(raw.find(word), code) for word, code in PAYMENT_KEYWORDS if word in raw]
    if found:
        return min(found)[1]
    return "wechat"


def read_member_first_visits(conn, day_end="00:00"):
    """读 archive_members 的 first_visit_at（缺表或缺列时返回空字典），映射 source_customer_id -> 营业日。"""
    columns = {row[1] for row in conn.execute("PRAGMA table_info(archive_members)").fetchall()}
    if "first_visit_at" not in columns:
        return {}
    rows = replay._rows(conn, "SELECT customer_id, first_visit_at FROM archive_members WHERE first_visit_at IS NOT NULL")
    first_visits = {}
    for source_id, raw_when in rows:
        cid = extract._id_text(source_id)
        when = parse_when(raw_when)
        if cid != "" and when is not None:
            first_visits[cid] = business_date_of(when, day_end)
    return first_visits


def read_bills(conn, day_end="00:00"):
    """读 archive_visits 的全部单据（只读），按时间排序；时间读不出的单计数后丢掉。"""
    rows = replay._rows(
        conn,
        "SELECT bill_no, occurred_at, customer_kind, customer_id, gender, items, staff, designated, payment_methods "
        "FROM archive_visits ORDER BY occurred_at, bill_no",
    )
    bills = []
    bad_time = 0
    for row in rows:
        when = parse_when(row[1])
        if when is None:
            bad_time += 1
            continue
        bills.append(
            {
                "bill_no": extract._id_text(row[0]),
                "when": when,
                "bdate": business_date_of(when, day_end),
                "customer_kind": extract._text(row[2]).strip(),
                "customer_id": extract._id_text(row[3]),
                "gender": row[4],
                "items": row[5],
                "staff": row[6],
                "designated": row[7],
                "payment_methods": extract._text(row[8]).strip(),
            }
        )
    return bills, bad_time


def window(bills):
    """(窗口内的单, 存档最后一天, 窗口起始日)：以存档最后一张单为止往前 MONTHS 个月，起始日含。"""
    if not bills:
        raise HistoryError("存档里没有到店单据")
    last = max(bill["bdate"] for bill in bills)
    start = months_back(last, MONTHS)
    return [bill for bill in bills if bill["bdate"] >= start], last, start


def _uid(*parts):
    return str(uuid.uuid5(NAMESPACE, "/".join(parts)))


def _name_index(rows):
    """名称到行：同名多行时优先唯一的在职/启用行，仍然不唯一的记为 None（歧义）。"""
    grouped = {}
    for row in rows:
        grouped.setdefault(row["name"], []).append(row)
    index = {}
    for name, group in grouped.items():
        if len(group) > 1:
            group = [row for row in group if row.get("active", True)]
        index[name] = group[0] if len(group) == 1 else None
    return index


def _stamp(moment):
    return moment.strftime("%Y-%m-%d %H:%M:%S") + TZ_SUFFIX


def plan(bills, context, business_today, with_payments=False, member_first_visits=None):
    """把窗口内的单据对应到开发库的实体，算出平移后的行；纯计算，不连任何库。

    business_today 是后端当前营业日（date）；存档最后一天平移到它的前 LAG_DAYS 天。
    """
    counts = Counter()
    counts["archive_bills"] = len(bills)
    seen = set()
    unique = []
    for bill in bills:
        if bill["bill_no"] == "":
            counts["skipped_bill_no_empty"] += 1
        elif bill["bill_no"] in seen:
            counts["skipped_bill_no_duplicate"] += 1
        else:
            seen.add(bill["bill_no"])
            unique.append(bill)
    bills = unique
    in_window, last, start = window(bills)
    shift = (business_today - timedelta(days=LAG_DAYS)) - last
    counts["window_bills"] = len(in_window)
    counts["before_window"] = len(bills) - len(in_window)
    stores = context["stores"]
    if len(stores) != 1:
        raise HistoryError("开发库里应该正好一家门店，实际 %d 家" % len(stores))
    tenant_id, store_id = stores[0]["tenant_id"], stores[0]["id"]
    owner = [row for row in context["staff"] if row.get("login_account") == "boss"]
    if len(owner) != 1:
        raise HistoryError("找不到老板账号 boss 对应的员工")
    owner_id = owner[0]["id"]
    staff_by_name = _name_index(context["staff"])
    item_by_name = _name_index(context["items"])
    positions = sorted(
        (row for row in context["positions"] if row.get("active", True)), key=lambda row: row["name"]
    )
    if not positions:
        raise HistoryError("开发库里没有岗位，order_item_positions 要有岗位")
    fallback_position = positions[0]["id"]
    visits = []
    for bill in in_window:
        try:
            items, _mixed = replay.match_staff(replay.parse_items(bill["items"]), replay.parse_staff(bill["staff"]))
        except replay.ReplayError:
            counts["skipped_unparsable_bill"] += 1
            continue
        source_customer = bill["customer_id"]
        walkin = False
        if bill["customer_kind"] != "会员" or source_customer == "":
            if not with_payments:
                counts["skipped_no_customer"] += 1
                continue
            walkin = True
            customer_id = _uid("walkin_customer", bill["bill_no"])
        else:
            customer_id = context["customers"].get(source_customer)
            if customer_id is None:
                counts["skipped_customer_unmapped"] += 1
                continue
        gender, defaulted = replay._gender(bill["gender"])
        counts["gender_defaulted"] += int(defaulted)
        when = bill["when"] + timedelta(days=shift.days)
        order_id = _uid("order", bill["bill_no"])
        lines = []
        for line in items:
            name = extract._truncate(line["name"])
            item = item_by_name.get(name)
            if item is None:
                counts["skipped_item_line_unmatched" if name not in item_by_name else "skipped_item_line_ambiguous"] += 1
                continue
            slots = []
            for staff_name in line["staff"]:
                if len(slots) == SLOT_LIMIT:
                    break
                member = staff_by_name.get(staff_name)
                if member is None:
                    counts["staff_ambiguous" if staff_name in staff_by_name else "staff_unmatched"] += 1
                    continue
                # 对不上的员工不占位：槽位从 1 连续，第一位匹配上的是 required。
                slot = len(slots) + 1
                slots.append(
                    {"slot": slot, "staff_id": member["id"], "position_id": member.get("position_id") or fallback_position, "required": slot == 1}
                )
            line_index = len(lines)
            lines.append(
                {
                    "id": _uid("item", bill["bill_no"], str(line_index)),
                    "item_id": item["id"],
                    "item_name": item["name"],
                    "price": money.money(line["amount"]),
                    "kind": item["kind"],
                    "category_id": item.get("category_id"),
                    "ratio": item.get("ratio") if item.get("ratio") is not None else 100,
                    "added_at": when + timedelta(seconds=line_index),
                    "slots": slots,
                }
            )
        if not lines:
            counts["skipped_no_item_matched"] += 1
            continue
        counts["imported_bills"] += 1
        if walkin:
            counts["imported_walkin_bills"] += 1
        counts["imported_lines"] += len(lines)
        counts["lines_without_staff"] += sum(1 for line in lines if not line["slots"])
        gb_platform = groupbuy_platform(bill.get("payment_methods"))
        if with_payments and gb_platform:
            counts["groupbuy_" + gb_platform + "_bills"] += 1
        visits.append(
            {
                "bill_no": bill["bill_no"],
                "order_id": order_id,
                "checkout_id": _uid("checkout", bill["bill_no"]),
                "customer_id": customer_id,
                "walkin": walkin,
                "gender": gender,
                "designated": replay._flag(bill["designated"]),
                "business_date": bill["bdate"] + shift,
                "at": when,
                "payment_method": payment_method(bill.get("payment_methods")),
                "groupbuy_platform": gb_platform,
                "lines": lines,
            }
        )
    new_member_ids = []
    if with_payments and member_first_visits:
        with_phone = set(context["customers_with_phone"]) if "customers_with_phone" in context else None
        matched = set()
        for source_id, first_bdate in member_first_visits.items():
            if first_bdate < start:
                continue
            cid = context["customers"].get(source_id)
            if cid is None:
                continue
            if with_phone is not None and cid not in with_phone:
                continue
            matched.add(cid)
        new_member_ids = sorted(matched)
        counts["new_member_cohort"] = len(new_member_ids)
    return {
        "tenant_id": tenant_id,
        "store_id": store_id,
        "owner_id": owner_id,
        "shift_days": shift.days,
        "archive_last_day": last,
        "window_start": start,
        "first_day": min((v["business_date"] for v in visits), default=None),
        "last_day": max((v["business_date"] for v in visits), default=None),
        "with_payments": bool(with_payments),
        "visits": visits,
        "new_member_customer_ids": new_member_ids,
        "counts": dict(counts),
    }


def _text(value):
    return "'" + str(value).replace("'", "''") + "'"


def _insert(table, columns, rows):
    statements = []
    for start in range(0, len(rows), BATCH_ROWS):
        chunk = rows[start : start + BATCH_ROWS]
        statements.append(
            "INSERT INTO " + table + " (" + ", ".join(columns) + ") VALUES\n"
            + ",\n".join("  (" + ", ".join(row) + ")" for row in chunk)
            + ";"
        )
    return statements


def _perf_amount(paid_fen, ratio, category_ratio):
    paid = Decimal(paid_fen) / Decimal(100)
    amount = (paid * Decimal(ratio) * Decimal(category_ratio) / Decimal(10000)).quantize(
        money.CENT, rounding=ROUND_HALF_UP
    )
    return format(paid, ".2f"), format(amount, ".2f")


def _first_staff_id(visit):
    for line in visit["lines"]:
        for slot in line["slots"]:
            return slot["staff_id"]
    return None


def _empty_day_totals():
    totals = {code: Decimal("0.00") for code, _ in ON_SITE_METHODS}
    for code, _ in NON_SITE_METHODS:
        totals[code] = Decimal("0.00")
    return totals


def _day_close_payloads(day, method_totals, checkout_count):
    on_site = [
        {"method": code, "label": label, "amount": money.money(method_totals[code])}
        for code, label in ON_SITE_METHODS
    ]
    non_site = [
        {"method": code, "label": label, "amount": money.money(method_totals.get(code, Decimal("0.00")))}
        for code, label in NON_SITE_METHODS
    ]
    system = {
        "business_date": day.isoformat(),
        "on_site": on_site,
        "non_site": non_site,
        "unrecorded": {"amount": "0.00", "count": 0},
        "guest_visits": "%d.0000" % checkout_count,
        "checkout_count": checkout_count,
        "void_count": 0,
        "channels": [],
    }
    differences = [
        {
            "method": code,
            "label": label,
            "system": money.money(method_totals[code]),
            "actual": money.money(method_totals[code]),
            "difference": "0.00",
        }
        for code, label in ON_SITE_METHODS
    ]
    return (
        _text(json.dumps(system, ensure_ascii=False)) + "::jsonb",
        _text(json.dumps(differences, ensure_ascii=False)) + "::jsonb",
    )


def table_rows(result, with_payments=None):
    """各表要插的行（值已写成 SQL 文本），列顺序同对应的 *_COLUMNS。"""
    if with_payments is None:
        with_payments = bool(result.get("with_payments", False))
    tenant, store, owner = (_text(result["tenant_id"]), _text(result["store_id"]), _text(result["owner_id"]))
    customers, checkouts, orders, items, positions = [], [], [], [], []
    groupbuy_deals, redemptions, payments, guest_visits, performances = [], [], [], [], []
    deal_ids = {}
    day_totals = {}
    day_checkouts = Counter()
    for visit in result["visits"]:
        at = _text(_stamp(visit["at"]))
        day_date = visit["business_date"]
        day = _text(day_date.isoformat())
        walkin = bool(visit.get("walkin", False))
        if with_payments and walkin:
            customers.append([tenant, store, _text(visit["customer_id"]), _text(visit["gender"]), owner, at])
        checkouts.append([tenant, store, _text(visit["checkout_id"]), day, owner, at])
        orders.append(
            [
                tenant, store, _text(visit["order_id"]), _text(visit["customer_id"]), _text(visit["gender"]),
                "true" if visit["designated"] else "false", "'paid'", ":'snapshot_id'", day, owner, at,
                _text(visit["checkout_id"]),
            ]
        )
        method = visit.get("payment_method") or "wechat"
        gb_platform = visit.get("groupbuy_platform")
        if method == "groupbuy" and not gb_platform:
            method = "wechat"
        member_sql = "false" if walkin else "true"
        bill_fen = 0
        for line in visit["lines"]:
            items.append(
                [
                    tenant, store, _text(line["id"]), _text(visit["order_id"]), _text(line["item_id"]),
                    _text(line["item_name"]), str(line["price"]), "'standard'", owner, _text(_stamp(line["added_at"])),
                    _text(line["kind"]), _text(line["category_id"]) if line["category_id"] else "NULL", str(int(line["ratio"])),
                ]
            )
            for slot in line["slots"]:
                positions.append(
                    [
                        tenant, store, _text(line["id"]), str(slot["slot"]), _text(slot["position_id"]),
                        "true" if slot["required"] else "false", _text(slot["staff_id"]),
                    ]
                )
            if with_payments:
                line_fen = int(money.quantize(line["price"]) * 100)
                bill_fen += line_fen
                if line_fen > 0:
                    category_ratio = int(line["ratio"])
                    if line["slots"]:
                        n = len(line["slots"])
                        base, rem = divmod(line_fen, n)
                        for index, slot in enumerate(line["slots"]):
                            share_fen = base + (rem if index == 0 else 0)
                            if share_fen <= 0:
                                continue
                            paid_str, amount_str = _perf_amount(share_fen, 100, category_ratio)
                            performances.append(
                                [
                                    tenant, store, "'item'", day, _text(visit["order_id"]), _text(line["id"]),
                                    _text(visit["checkout_id"]), ":'snapshot_id'", str(slot["slot"]),
                                    _text(slot["position_id"]), _text(slot["staff_id"]), _text(method),
                                    paid_str, paid_str, "100", str(category_ratio), amount_str, amount_str, member_sql,
                                ]
                            )
                    else:
                        paid_str, amount_str = _perf_amount(line_fen, 100, category_ratio)
                        performances.append(
                            [
                                tenant, store, "'item'", day, _text(visit["order_id"]), _text(line["id"]),
                                _text(visit["checkout_id"]), ":'snapshot_id'", "NULL",
                                "NULL", "NULL", _text(method),
                                paid_str, paid_str, "100", str(category_ratio), amount_str, amount_str, member_sql,
                            ]
                        )
        if with_payments:
            day_checkouts[day_date] += 1
            totals = day_totals.setdefault(day_date, _empty_day_totals())
            if bill_fen > 0:
                bill_amount = Decimal(bill_fen) / Decimal(100)
                amount_str = format(bill_amount, ".2f")
                totals[method] += bill_amount
                redemption_sql = "NULL"
                if method == "groupbuy":
                    if gb_platform not in deal_ids:
                        deal_id = _uid("groupbuy_deal", gb_platform)
                        deal_ids[gb_platform] = deal_id
                        deal_name = GROUPBUY_DEAL_NAMES.get(gb_platform, "历史团购（" + gb_platform + "）")
                        groupbuy_deals.append(
                            [
                                tenant, store, _text(deal_id), _text(gb_platform), _text(deal_name),
                                "0.00", _text(visit["lines"][0]["item_id"]), "false", owner, at,
                            ]
                        )
                    redemption_id = _uid("coupon_redemption", visit["bill_no"])
                    redemption_sql = _text(redemption_id)
                    redemptions.append(
                        [
                            tenant, store, redemption_sql, _text(gb_platform), _text("HIST-" + visit["bill_no"]),
                            _text("mgj-history:" + visit["bill_no"]), "'redeemed'", at, owner,
                            _text(visit["order_id"]), at, _text(deal_ids[gb_platform]),
                            amount_str, amount_str, at, "NULL",
                        ]
                    )
                payments.append(
                    [
                        tenant, store, _text(_uid("payment", visit["bill_no"])), _text(visit["checkout_id"]),
                        _text(visit["order_id"]), _text(method), amount_str, redemption_sql,
                    ]
                )
            staff_id = _first_staff_id(visit)
            guest_visits.append(
                [
                    tenant, store, day, _text(visit["order_id"]), _text(visit["checkout_id"]),
                    ":'snapshot_id'", _text(staff_id) if staff_id else "NULL", "1.0000",
                    "true" if visit["designated"] else "false", _text(visit["gender"]),
                ]
            )
    days = sorted({visit["business_date"] for visit in result["visits"]})
    if not with_payments:
        closes = [
            [tenant, store, _text(day.isoformat()), "1", "'{}'::jsonb", "'[]'::jsonb", "0", "0", "0", "0", _text(DAY_CLOSE_NOTE), owner]
            for day in days
        ]
        return {"checkouts": checkouts, "orders": orders, "order_items": items, "order_item_positions": positions, "day_closes": closes}
    closes = []
    for day in days:
        totals = day_totals.get(day, _empty_day_totals())
        system_sql, diff_sql = _day_close_payloads(day, totals, day_checkouts[day])
        closes.append(
            [
                tenant, store, _text(day.isoformat()), "1", system_sql, diff_sql,
                money.money(totals["cash"]), money.money(totals["unionpay"]),
                money.money(totals["wechat"]), money.money(totals["alipay"]),
                _text(DAY_CLOSE_PAYMENTS_NOTE), owner,
            ]
        )
    return {
        "customers": customers,
        "checkouts": checkouts,
        "orders": orders,
        "order_items": items,
        "order_item_positions": positions,
        "groupbuy_deals": groupbuy_deals,
        "coupon_redemptions": redemptions,
        "order_payments": payments,
        "guest_visits": guest_visits,
        "performance_entries": performances,
        "day_closes": closes,
    }


def build_sql(result, with_payments=None):
    """生成一份 psql 脚本：先建（或沿用）空规则快照，再插各表；整份在 --single-transaction 里跑。

    默认每个历史营业日写一条金额为零的日结（version 1），让日结列表不把它们当成「有营业没日结」；
    with_payments=True 时同时写入散客未建档顾客、团购核销、模拟收款、客次、业绩、匹配金额的日结，
    并清理近 6 个月真实新客的 import_batch_records(kind='customer') 标记。
    """
    if with_payments is None:
        with_payments = bool(result.get("with_payments", False))
    tenant, store = _text(result["tenant_id"]), _text(result["store_id"])
    rows = table_rows(result, with_payments=with_payments)
    written = WRITTEN_TABLES_WITH_PAYMENTS if with_payments else WRITTEN_TABLES
    parts = [
        "-- mgj visits：开发库到店记录导入（#431）；只写 " + "、".join(written),
        "INSERT INTO settings_snapshots (tenant_id, store_id, rules, digest) VALUES ("
        + tenant + ", " + store + ", '{}'::jsonb, " + SNAPSHOT_DIGEST_SQL + ") ON CONFLICT (store_id, digest) DO NOTHING;",
        "SELECT id AS snapshot_id FROM settings_snapshots WHERE store_id = " + store
        + " AND digest = " + SNAPSHOT_DIGEST_SQL + " \\gset",
    ]
    if with_payments and rows["customers"]:
        parts += _insert("customers", CUSTOMER_COLUMNS, rows["customers"])
    parts += _insert("checkouts", CHECKOUT_COLUMNS, rows["checkouts"])
    parts += _insert("orders", ORDER_COLUMNS, rows["orders"])
    parts += _insert("order_items", ITEM_COLUMNS, rows["order_items"])
    parts += _insert("order_item_positions", POSITION_COLUMNS, rows["order_item_positions"])
    if with_payments:
        if rows["groupbuy_deals"]:
            parts += _insert("groupbuy_deals", GROUPBUY_DEAL_COLUMNS, rows["groupbuy_deals"])
        if rows["coupon_redemptions"]:
            parts += _insert("coupon_redemptions", COUPON_REDEMPTION_COLUMNS, rows["coupon_redemptions"])
        parts += _insert("order_payments", PAYMENT_COLUMNS, rows["order_payments"])
        if rows["coupon_redemptions"]:
            parts.append(
                "UPDATE coupon_redemptions r SET order_payment_id = p.id FROM order_payments p "
                "WHERE r.tenant_id = " + tenant + " AND r.store_id = " + store
                + " AND p.tenant_id = r.tenant_id AND p.store_id = r.store_id "
                "AND p.coupon_redemption_id = r.id AND r.order_payment_id IS NULL;"
            )
        parts += _insert("guest_visits", GUEST_VISIT_COLUMNS, rows["guest_visits"])
        parts += _insert("performance_entries", PERFORMANCE_COLUMNS, rows["performance_entries"])
    parts += _insert("day_closes", DAY_CLOSE_COLUMNS, rows["day_closes"])
    new_member_ids = result.get("new_member_customer_ids") or []
    if with_payments and new_member_ids:
        for start in range(0, len(new_member_ids), BATCH_ROWS):
            chunk = new_member_ids[start : start + BATCH_ROWS]
            id_list = ", ".join(_text(cid) for cid in chunk)
            parts.append(
                "DELETE FROM import_batch_records WHERE tenant_id = " + tenant + " AND store_id = " + store
                + " AND kind = 'customer' AND entity_id IN ("
                "SELECT id FROM customers WHERE tenant_id = " + tenant + " AND store_id = " + store
                + " AND phone IS NOT NULL AND merged_into IS NULL AND id IN (" + id_list + "));"
            )
    return "\n".join(parts) + "\n"


def check_fresh(context):
    """库里已经有单据（导入过，或已经营业）就拒绝：不做增量。"""
    if int(context["orders"]) > 0:
        raise HistoryError(
            "开发库里已有 %d 张单，可能已经导入过到店记录；不做增量，先 scripts/dev.sh reset --real 再导入" % int(context["orders"])
        )


def summarize(result):
    return {
        "shift_days": result["shift_days"],
        "archive_last_day": result["archive_last_day"].isoformat(),
        "window_start": result["window_start"].isoformat(),
        "imported_first_day": result["first_day"].isoformat() if result["first_day"] else None,
        "imported_last_day": result["last_day"].isoformat() if result["last_day"] else None,
        "counts": result["counts"],
    }


def run(db_path, api, account, password, container, psql=None, client=None, clock_probe=None, with_payments=False):
    """读存档、读开发库映射、生成并执行插入脚本，返回摘要（只含条数和日期）。"""
    from .real import check_archive

    db_path = check_archive(db_path)
    try:
        (clock_probe or rehearse.fetch_backend_clock)(api)
    except (RuntimeError, OSError, ValueError, KeyError):
        pass
    else:
        raise HistoryError("后端带着开发时钟：彩排库不要导入历史到店（平移后的历史会和彩排当天重叠）")
    psql = psql or Psql(container)
    client = client or Client(api)
    client.login(account, password)
    listing = client.op("get_settings", {})
    business_today = date.fromisoformat(str(listing.get("business_date", ""))[:10])
    # 营业日结束时间取今天生效的值，历史上改过的不追溯（开发库刚建，没有改过）。
    day_end = "00:00"
    for setting in listing.get("settings") or []:
        if setting.get("key") == "business_day_end" and setting.get("value"):
            day_end = str(setting["value"])
    context = psql.query_json(CONTEXT_SQL)
    check_fresh(context)
    conn = sqlite3.connect(extract._readonly_uri(db_path), uri=True)
    try:
        bills, bad_time = read_bills(conn, day_end)
        member_first_visits = read_member_first_visits(conn, day_end) if with_payments else None
    finally:
        conn.close()
    result = plan(bills, context, business_today, with_payments=with_payments, member_first_visits=member_first_visits)
    result["counts"]["skipped_bad_time"] = bad_time
    if not result["visits"]:
        raise HistoryError("近 %d 个月没有一张单能对应到开发库里的顾客和项目：%s" % (MONTHS, json.dumps(result["counts"], ensure_ascii=False)))
    if with_payments:
        rows = table_rows(result, with_payments=True)
        result["counts"]["walkin_customer_rows"] = len(rows["customers"])
        result["counts"]["groupbuy_deal_rows"] = len(rows["groupbuy_deals"])
        result["counts"]["coupon_redemption_rows"] = len(rows["coupon_redemptions"])
        result["counts"]["payment_rows"] = len(rows["order_payments"])
        result["counts"]["guest_visit_rows"] = len(rows["guest_visits"])
        result["counts"]["performance_rows"] = len(rows["performance_entries"])
    psql.execute(build_sql(result, with_payments=with_payments))
    return summarize(result)


def format_summary(summary):
    lines = [
        "存档最后一天 %s，近 %d 个月从 %s 起；日期整体平移 %+d 天，导入范围 %s 至 %s"
        % (summary["archive_last_day"], MONTHS, summary["window_start"], summary["shift_days"], summary["imported_first_day"], summary["imported_last_day"])
    ]
    lines.append("counts: " + json.dumps(summary["counts"], ensure_ascii=False, sort_keys=True))
    return "\n".join(lines)
