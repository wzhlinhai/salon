"""高峰压测：从存档找出近 12 个月最忙的 15 分钟，按密度乘放大系数并发调开发库后端，报告各接口延迟、连接数和锁。

只打本机后端（api 主机必须是 localhost / 127.0.0.1）。每次压测会在开发库留下大量单据，跑完要 `dev.sh reset --real`；脚本不自己重置。
单据、加项目、团购核销复用 replay.py 的函数和同一批操作；轮牌队列和提成方案的准备复用 rehearse.setup。
报告（loadtest.json、loadtest.md）只含计数、毫秒和被抹掉顾客名与手机号的错误摘要。
"""

import json
import math
import random
import re
import os
import subprocess
import threading
import time
import urllib.parse
from collections import Counter, deque
from concurrent.futures import ThreadPoolExecutor
from datetime import timedelta
from decimal import Decimal
from pathlib import Path

from . import money, rehearse, replay
from .client import ApiError, Client

WINDOW_MINUTES = 15
ARCHIVE_DAYS = 365
LOCAL_HOSTS = ("localhost", "127.0.0.1")
DEFAULT_FACTOR = 3.0
DEFAULT_DURATION = 15.0
DEFAULT_WORKERS = 16
# 前台收银台接客前通常搜一两次顾客（名字片段、手机后四位），查错了再搜一次。
DEFAULT_SEARCH_PER_BILL = 3
# 前台平板和员工手机都在看轮牌，按每张单从开单到结账约 45 分钟里每 5 分钟刷新一次估：约 10 次。
DEFAULT_ROTATION_PER_BILL = 10
DEFAULT_ITEM_POOL = 40
DEFAULT_CARD_SAMPLE = 60
SEARCH_POOL = 600
MAX_UNPARSED = 0.05
MIN_CARD_BALANCE = Decimal("300")
SLOW_MS = 1000
ERROR_LIMIT = 120
SAMPLE_INTERVAL = 1.0
LOCK_ERRORS = re.compile(r"lock timeout|55P03|could not obtain lock|锁等待|锁超时", re.IGNORECASE)
DEADLOCK_ERRORS = re.compile(r"deadlock|40P01|死锁", re.IGNORECASE)
PHONE = re.compile(r"1\d{2}(?:[\s-]*\d){8}")
INTERNAL_ERROR = re.compile(r"^HTTP 500\b")
CLIENT_TIMEOUT = re.compile(r"^HTTP 0\b|timed out|TimeoutError", re.IGNORECASE)
STATS_FLUSH_SECONDS = 11.0
PROBE_SQL = (
    "SELECT (SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() "
    "AND pid <> pg_backend_pid() AND backend_type = 'client backend'), "
    "(SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() "
    "AND pid <> pg_backend_pid() AND wait_event_type = 'Lock'), "
    "(SELECT deadlocks FROM pg_stat_database WHERE datname = current_database()), "
    "current_setting('max_connections')::int"
)
RESET_HINT = "压测在开发库里留下了大量单据、顾客消费和团购核销记录；压测后必须执行 scripts/dev.sh reset --real，再做别的事。"


def check_local(api):
    """只允许本机后端，防止误打线上。报错只写主机名，不回显完整地址。"""
    host = urllib.parse.urlparse(api).hostname
    if host not in LOCAL_HOSTS:
        raise ValueError("压测只允许指向本机（localhost 或 127.0.0.1），拒绝：" + (host or "无法解析主机"))


# ---------------------------------------------------------------- 存档：高峰窗口


def _classify(bill):
    methods = {row["method"] for row in bill["payments"]}
    if methods & set(replay.CARD_METHODS):
        return "card"
    if methods & set(replay.GROUPBUY_METHODS):
        return "groupbuy"
    return "direct"


def _lines(bill):
    try:
        return max(1, len(replay.parse_items(bill["items"])))
    except Exception:  # noqa: BLE001 - 解析不了的单据按一行算
        return 1


def _redeems(bill):
    return sum(1 for row in bill["payments"] if row["method"] in replay.GROUPBUY_METHODS and row["amount"] is not None)


def peak_window(conn):
    """近 12 个月（以存档最后一张单为止）最忙的 15 分钟，只返回计数。

    口径：滑动窗口，窗口起点取每张单自己的时刻，区间 [t, t+15 分钟)；单数最多者胜，并列取最近的。
    存档每张单只有一个时刻，开单数和结账数都按它算（同一个数）。
    """
    stamped = []
    all_bills = replay.load_month_bills(conn, "")
    unparsed = 0
    for bill in all_bills:
        try:
            stamped.append((rehearse.parse_clock(bill["occurred_at"]), bill))
        except ValueError:
            unparsed += 1
    if not all_bills:
        raise RuntimeError("存档里没有单据")
    if unparsed > MAX_UNPARSED * len(all_bills) or not stamped:
        raise RuntimeError(
            "存档里 %d / %d 张单的时间解析不了（超过 %d%%）；occurred_at 要是 'YYYY-MM-DD HH:MM' 或 'YYYY-MM-DD HH:MM:SS'"
            % (unparsed, len(all_bills), round(MAX_UNPARSED * 100))
        )
    stamped.sort(key=lambda pair: pair[0])
    last = stamped[-1][0]
    first = last - timedelta(days=ARCHIVE_DAYS)
    stamped = [pair for pair in stamped if pair[0] > first]
    width = timedelta(minutes=WINDOW_MINUTES)
    best_count, best_start, end = 0, 0, 0
    for start, (moment, _bill) in enumerate(stamped):
        end = max(end, start)
        while end < len(stamped) and stamped[end][0] < moment + width:
            end += 1
        if end - start >= best_count:
            best_count, best_start, best_end = end - start, start, end
    chosen = [bill for _moment, bill in stamped[best_start:best_end]]
    hourly = {"open_order": Counter(), "checkout": Counter(), "groupbuy_redeem": Counter()}
    for moment, bill in stamped:
        hour = "%02d" % moment.hour
        hourly["open_order"][hour] += 1
        hourly["checkout"][hour] += 1
        hourly["groupbuy_redeem"][hour] += _redeems(bill)
    mix = Counter(_classify(bill) for bill in chosen)
    platforms = Counter(row["method"] for bill in chosen for row in bill["payments"] if row["method"] in replay.GROUPBUY_METHODS)
    return {
        "bills_total": len(all_bills),
        "bills_unparsed_time": unparsed,
        "archive_from": first.date().isoformat(),
        "archive_to": last.date().isoformat(),
        "window_minutes": WINDOW_MINUTES,
        "window_start": stamped[best_start][0].isoformat(),
        "counts": {
            "open_order": len(chosen),
            "add_order_item": sum(_lines(bill) for bill in chosen),
            "checkout": len(chosen),
            "groupbuy_redeem": sum(_redeems(bill) for bill in chosen),
        },
        "mix": {kind: mix.get(kind, 0) for kind in ("card", "groupbuy", "direct")},
        "platforms": dict(platforms),
        "lines_per_bill": sorted(_lines(bill) for bill in chosen),
        "hourly": {key: {"%02d" % h: counter.get("%02d" % h, 0) for h in range(24)} for key, counter in hourly.items()},
    }


def peak_from_archive(db_path):
    conn = rehearse._connect(db_path)
    try:
        return peak_window(conn)
    finally:
        conn.close()


# ---------------------------------------------------------------- 统计


def percentile(values, quantile):
    """最近秩法：排序后取第 ceil(q×n) 个；空序列返回 None。"""
    if not values:
        return None
    ordered = sorted(values)
    return ordered[max(0, math.ceil(quantile * len(ordered)) - 1)]


def summarize(samples):
    values = [ms for ms, _error in samples]
    return {
        "count": len(values),
        "errors": sum(1 for _ms, error in samples if error),
        "p50": percentile(values, 0.50),
        "p95": percentile(values, 0.95),
        "p99": percentile(values, 0.99),
        "max": max(values) if values else None,
    }


class Recorder:
    """线程安全地记下每次接口调用的耗时（毫秒）和错误文本。"""

    def __init__(self, clock=time.perf_counter):
        self.clock = clock
        self.lock = threading.Lock()
        self.samples = {}

    def add(self, name, ms, error):
        with self.lock:
            self.samples.setdefault(name, []).append((ms, error))


class TimedClient:
    """包一层 Client：每个 op 计时并记录，错误照常抛出。"""

    def __init__(self, client, recorder):
        self.client = client
        self.recorder = recorder

    def op(self, name, payload=None):
        started = self.recorder.clock()
        try:
            result = self.client.op(name, payload)
        except Exception as error:  # noqa: BLE001
            self.recorder.add(name, (self.recorder.clock() - started) * 1000, _error_text(error))
            raise
        self.recorder.add(name, (self.recorder.clock() - started) * 1000, None)
        return result


def _error_text(error):
    if isinstance(error, ApiError):
        return "HTTP %s: %s" % (error.status, error.detail)
    return type(error).__name__ + ": " + str(error)


class Masker:
    """把任何文本里的顾客名和手机号抹掉，再截断。"""

    def __init__(self, names=()):
        self.names = sorted({n for n in names if n and len(n) >= 2}, key=len, reverse=True)

    def text(self, value):
        value = str(value)
        for name in self.names:
            value = value.replace(name, "[顾客]")
        value = PHONE.sub("[手机号]", value)
        value = re.sub(r"\s+", " ", value)
        return value[:ERROR_LIMIT]


# ---------------------------------------------------------------- 数据库观测


def docker_probe(container):
    """docker exec 进开发库容器查一次：(连接数, 等锁的连接数, 累计死锁数, max_connections)。"""

    def probe():
        out = subprocess.run(
            ["docker", "exec", container, "psql", "-U", "postgres", "-d", "postgres", "-At", "-F", ",", "-c", PROBE_SQL],
            capture_output=True, text=True, timeout=10, check=True,
        ).stdout.strip()
        conns, waiting, deadlocks, max_conn = (int(x) for x in out.split(","))
        return conns, waiting, deadlocks, max_conn

    return probe


class DbSampler:
    """每秒采样一次连接数和锁等待；采不到的次数单独记。"""

    def __init__(self, probe, interval=SAMPLE_INTERVAL):
        self.probe = probe
        self.interval = interval
        self.rows = []
        self.errors = 0
        self.stop = threading.Event()
        self.thread = threading.Thread(target=self._run, daemon=True)

    def _sample(self):
        try:
            self.rows.append(self.probe())
        except Exception:  # noqa: BLE001 - 采样失败只计数，不影响压测
            self.errors += 1

    def _run(self):
        while not self.stop.is_set():
            self._sample()
            self.stop.wait(self.interval)

    def start(self):
        self.thread.start()

    def finish(self, settle=0.0, sleep=time.sleep):
        """停止定时采样；PG 的统计视图有延迟，等 settle 秒后再采最后一次（死锁数在这次才刷出来）。"""
        self.stop.set()
        self.thread.join()
        if settle > 0:
            sleep(settle)
        self._sample()


def database_report(before, sampler):
    rows = sampler.rows
    after = max((r[2] for r in rows), default=None)
    return {
        "samples": len(rows),
        "probe_errors": sampler.errors,
        "connections_peak": max((r[0] for r in rows), default=None),
        "max_connections": rows[0][3] if rows else None,
        "lock_waiting_max": max((r[1] for r in rows), default=None),
        "lock_wait_samples": sum(1 for r in rows if r[1] > 0),
        "deadlocks_before": before,
        "deadlocks_after": after,
        "deadlocks_delta": None if before is None or after is None else after - before,
    }


# ---------------------------------------------------------------- 压测计划


def plan_bills(peak, factor, duration_minutes, search_per_bill, rotation_per_bill, seed):
    """按高峰密度×放大系数×时长算出单数，并给每张单定好类型、行数、到达时刻（相对压测开始的秒）。"""
    per_window = peak["counts"]["checkout"]
    total = max(1, round(per_window * factor * duration_minutes / peak["window_minutes"]))
    rng = random.Random(seed)
    mix = peak["mix"]
    kinds = [kind for kind in ("card", "groupbuy", "direct") for _ in range(mix[kind])] or ["direct"]
    lines = peak["lines_per_bill"] or [1]
    platforms = [name for name, count in sorted(peak["platforms"].items()) for _ in range(count)] or ["点评支付"]
    span = duration_minutes * 60.0
    plans = []
    for index in range(total):
        plans.append(
            {
                "index": index,
                "at": span * (index + rng.random()) / total,
                "kind": rng.choice(kinds),
                "lines": rng.choice(lines),
                "platform": rng.choice(platforms),
                "seed": rng.randrange(1 << 30),
                "searches": search_per_bill,
                "rotations": rotation_per_bill,
            }
        )
    return plans


class World:
    """压测要用的开发库数据：项目池、可开单的员工、顾客搜索词、可刷卡的卡、团购商品。"""

    def __init__(self, items, staff_ids, queue_id, queries, cards, deals, context):
        self.items = items
        self.staff_ids = staff_ids
        self.queue_id = queue_id
        self.queries = queries
        self.cards = deque(cards)
        self.deals = deals
        self.context = context
        self.card_lock = threading.Lock()

    def borrow_card(self):
        with self.card_lock:
            return self.cards.popleft() if self.cards else None

    def return_card(self, card):
        if card["balance"] >= MIN_CARD_BALANCE:
            with self.card_lock:
                self.cards.append(card)


def prepare_world(client, scheme, rng, platforms, item_pool=DEFAULT_ITEM_POOL, card_sample=DEFAULT_CARD_SAMPLE):
    """压测前的准备（不计入报告）：提成方案和轮牌队列、项目池、团购商品、顾客搜索词、可刷卡的卡。"""
    staff_rows = client.op("list_staff").get("staff") or []
    active = [row for row in staff_rows if row.get("active", True)]
    prepared = rehearse.setup(client, scheme, [row["name"] for row in active[:12]])
    staff_by_name = prepared["staff_by_name"]
    mains = [row for row in staff_by_name.values() if ((row.get("position") or {}).get("name") == replay.MAIN_POSITION)]
    staff_ids = [row["id"] for row in (mains or list(staff_by_name.values()))]
    if not staff_ids:
        raise RuntimeError("开发库里没有在职员工，先 dev.sh reset --real")
    context = {
        "items_by_name": prepared["items_by_name"],
        "staff_by_name": staff_by_name,
        "deals": {},
        "deals_by_name": replay.load_groupbuy_deals(client),
    }
    candidates = [
        item for name, item in sorted(context["items_by_name"].items())
        if item.get("active", True) and Decimal(str(item["price"])) > 0 and not name.startswith("回放团购")
    ]
    if not candidates:
        raise RuntimeError("开发库里没有可售项目，先 dev.sh reset --real")
    rng.shuffle(candidates)
    items = candidates[:item_pool]
    deals = {}
    for platform_name in sorted(set(platforms)):
        platform, label = replay.GROUPBUY_METHODS[platform_name]
        for item in items:
            deals.setdefault(platform_name, []).append(
                replay.ensure_deal(client, context, platform, label, Decimal(str(item["price"])))
            )
    people = []
    offset = 0
    while True:  # 翻页直到短页，打码名单要覆盖全部顾客
        page = client.op("search_customers", {"query": "", "limit": 200, "offset": offset}).get("items") or []
        people += page
        if len(page) < 200:
            break
        offset += 200
    queries = []
    for person in people[:SEARCH_POOL]:
        name, phone = (person.get("name") or "").strip(), (person.get("phone") or "").strip()
        if len(name) >= 2:
            queries.append(name[:2])
        if len(phone) >= 4 and not person.get("phone_masked"):
            queries.append(phone[-4:])
    cards = []
    for person in people[:card_sample]:
        for card in client.op("list_customer_cards", {"customer_id": person["id"]}).get("items") or []:
            balance = Decimal(str(card.get("principal") or "0")) + Decimal(str(card.get("bonus") or "0"))
            if card.get("status", "active") == "active" and card.get("kind", "stored_value") == "stored_value" and balance >= MIN_CARD_BALANCE:
                cards.append({"id": card["id"], "customer_id": person["id"], "balance": balance})
                break
    names = [(person.get("name") or "").strip() for person in people]
    world = World(items, staff_ids, prepared["queue_id"], queries, cards, deals, context)
    return world, names, [row["name"] for row in staff_by_name.values()]


# ---------------------------------------------------------------- 一张单


def run_bill(client, world, plan, run_id):
    """开单 → 加项目 → 查顾客/轮牌 → 核销或试算 → 结账。任何一步失败这张单就停，由调用方记录。"""
    rng = random.Random(plan["seed"])
    kind = plan["kind"]
    card = world.borrow_card() if kind == "card" else None
    if kind == "card" and card is None:
        kind = "direct"
    plan["actual"] = kind
    try:
        for _ in range(plan["searches"]):
            if world.queries:
                client.op("search_customers", {"query": rng.choice(world.queries), "limit": 20})
        deal = None
        if kind == "groupbuy":
            deal = rng.choice(world.deals[plan["platform"]])
            by_id = {item["id"]: item for item in world.context["items_by_name"].values()}
            picked = [by_id[deal["item_id"]]]
        else:
            picked = [rng.choice(world.items) for _ in range(plan["lines"])]
        payload = {"gender": rng.choice(["male", "female"]), "designated": False, "items": []}
        if card is not None:
            payload["customer_id"] = card["customer_id"]
        order = client.op("open_order", payload)
        for item in picked:
            order = client.op(
                "add_order_item",
                {"order_id": order["id"], "item": {"item_id": item["id"], "staff": [{"slot": 1, "staff_id": rng.choice(world.staff_ids)}]}},
            )
        for _ in range(plan["rotations"]):
            client.op("get_rotation", {"queue_id": world.queue_id})
        payments = []
        if deal is not None:
            replay.redeem_and_link(client, deal, order["id"], "lt-%s-%d" % (run_id, plan["index"]), 1)
            # 团购只抵门店标价；订单应收比它多（等级价差等）时差额现付，否则结账会因支付不足被拒。
            gap = Decimal(str(order["receivable"])) - Decimal(str(deal.get("store_price") or picked[0]["price"]))
            if gap > 0:
                payments = [{"method": "cash", "amount": money.money(gap)}]
        elif card is not None:
            preview = client.op("preview_checkout", {"order_id": order["id"], "card_id": card["id"]})
            net = Decimal(str(preview["net"]))
            payments = [{"method": "card", "amount": money.money(net), "card_id": card["id"]}]
            card["balance"] -= net
        else:
            payments = [{"method": rng.choice(["cash", "wechat", "alipay"]), "amount": money.money(Decimal(str(order["receivable"])))}]
        client.op("checkout_orders", {"orders": [{"order_id": order["id"], "payments": payments}]})
    finally:
        if card is not None:
            world.return_card(card)


# ---------------------------------------------------------------- AI 状态


def ai_snapshot(api, client, fetch_clock=rehearse.fetch_backend_clock):
    """脚本只看得到：开发时钟（有就记）和门店 AI 运行记录数；AI_AGENT 开关在后端环境里，这里看不到。"""
    snapshot = {}
    try:
        now, speed = fetch_clock(api)
        snapshot["dev_clock"] = {"now": now.isoformat(), "speed": speed}
    except RuntimeError:
        snapshot["dev_clock"] = None
    try:
        runs = client.op("list_ai_runs", {"scope": "store", "limit": 200}).get("runs") or []
        by_status = Counter(str(run.get("status")) for run in runs)
        snapshot["runs"] = {"count": len(runs), "by_status": dict(by_status)}
    except Exception:  # noqa: BLE001
        snapshot["runs"] = None
    return snapshot


# ---------------------------------------------------------------- 主流程


def run(
    db_path, api, account, password, scheme_path, out_dir,
    factor=DEFAULT_FACTOR, duration=DEFAULT_DURATION, workers=DEFAULT_WORKERS,
    search_per_bill=DEFAULT_SEARCH_PER_BILL, rotation_per_bill=DEFAULT_ROTATION_PER_BILL,
    seed=1, db_container=None, *, client_factory=Client, probe=None, sample_interval=SAMPLE_INTERVAL, stats_flush=STATS_FLUSH_SECONDS,
    sleep=time.sleep, now=time.monotonic, run_id=None, fetch_clock=rehearse.fetch_backend_clock,
):
    check_local(api)
    if factor <= 0 or duration <= 0 or workers < 1:
        raise ValueError("--factor、--duration 必须大于 0，--workers 至少 1")
    with open(scheme_path, encoding="utf-8") as source:
        scheme = json.load(source)
    peak = peak_from_archive(db_path)
    plans = plan_bills(peak, factor, duration, search_per_bill, rotation_per_bill, seed)
    out = Path(out_dir)
    out.mkdir(parents=True, exist_ok=True)
    run_id = run_id or "%x" % int(time.time())
    container = db_container or "salon-dev-db-" + str(_db_port())
    probe = probe or docker_probe(container)
    try:
        before = probe()[2]
    except Exception as error:  # noqa: BLE001
        raise RuntimeError("读不到开发库连接数（容器 %s；用 --db-container 或 DEV_DB_PORT 指定）：%s" % (container, error)) from error
    client = client_factory(api)
    client.login(account, password)
    platforms = sorted({plan["platform"] for plan in plans if plan["kind"] == "groupbuy"})
    world, customer_names, staff_names = prepare_world(client, scheme, random.Random(seed), platforms)
    masker = Masker(customer_names + staff_names)
    ai_before = ai_snapshot(api, client, fetch_clock)
    sampler = DbSampler(probe, sample_interval)
    recorder = Recorder()
    timed = TimedClient(client, recorder)
    failures = []
    lags = []
    lock = threading.Lock()

    def job(plan, started):
        lag = (now() - started - plan["at"]) * 1000
        try:
            run_bill(timed, world, plan, run_id)
            error = None
        except Exception as exc:  # noqa: BLE001 - 单张单失败只记录
            error = _error_text(exc)
        with lock:
            lags.append(max(0.0, lag))
            if error:
                failures.append(error)

    sampler.start()
    started = now()
    with ThreadPoolExecutor(max_workers=workers) as pool:
        for plan in plans:
            wait = started + plan["at"] - now()
            if wait > 0:
                sleep(wait)
            pool.submit(job, plan, started)
    elapsed = now() - started
    sampler.finish(stats_flush, sleep)
    ai_after = ai_snapshot(api, client, fetch_clock)

    endpoints = {name: summarize(samples) for name, samples in sorted(recorder.samples.items())}
    errors = Counter()
    for name, samples in recorder.samples.items():
        for _ms, error in samples:
            if error:
                errors[(name, masker.text(error))] += 1
    all_errors = [error for samples in recorder.samples.values() for _ms, error in samples if error]
    result = {
        "params": {
            "factor": factor, "duration_minutes": duration, "workers": workers, "seed": seed,
            "search_per_bill": search_per_bill, "rotation_per_bill": rotation_per_bill, "api_host": urllib.parse.urlparse(api).hostname,
        },
        "peak": peak,
        "plan": {
            "bills": len(plans),
            "by_kind": dict(Counter(plan["kind"] for plan in plans)),
            "target_per_minute": {
                "open_order": round(peak["counts"]["open_order"] * factor / peak["window_minutes"], 2),
                "checkout": round(peak["counts"]["checkout"] * factor / peak["window_minutes"], 2),
                "groupbuy_redeem": round(peak["counts"]["groupbuy_redeem"] * factor / peak["window_minutes"], 2),
            },
        },
        "elapsed_seconds": round(elapsed, 1),
        "bills": {
            "planned": len(plans),
            "failed": len(failures),
            "by_kind_actual": dict(Counter(plan.get("actual", plan["kind"]) for plan in plans)),
            "card_fallback": sum(1 for plan in plans if plan["kind"] == "card" and plan.get("actual") == "direct"),
            "completed": len(plans) - len(failures),
            "start_lag_p95_ms": percentile(lags, 0.95),
        },
        "endpoints": endpoints,
        "slow_endpoints": [name for name, row in endpoints.items() if row["p95"] is not None and row["p95"] > SLOW_MS],
        "top_errors": [{"endpoint": n, "message": m, "count": c} for (n, m), c in errors.most_common(8)],
        "failed_bill_errors": [{"message": masker.text(m), "count": c} for m, c in Counter(failures).most_common(5)],
        "database": database_report(before, sampler),
        "internal_errors": sum(1 for e in all_errors if INTERNAL_ERROR.match(e)),
        "client_timeouts": sum(1 for e in all_errors if CLIENT_TIMEOUT.search(e)),
        "lock_timeout_errors": sum(1 for e in all_errors if LOCK_ERRORS.search(e)),
        "deadlock_errors": sum(1 for e in all_errors if DEADLOCK_ERRORS.search(e)),
        "ai": {"before": ai_before, "after": ai_after},
        "notes": [RESET_HINT],
    }
    if result["bills"]["start_lag_p95_ms"] and result["bills"]["start_lag_p95_ms"] > 1000:
        result["notes"].append("单据开始时刻 p95 滞后超过 1 秒：worker 不够，实际密度低于目标，加大 --workers 重跑。")
    (out / "loadtest.json").write_text(json.dumps(result, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")
    (out / "loadtest.md").write_text(render(result), encoding="utf-8")
    return result


def _db_port():
    return os.environ.get("DEV_DB_PORT", "55432")


def _fmt(value):
    return "-" if value is None else ("%.1f" % value if isinstance(value, float) else str(value))


def render(result):
    params, bills, db = result["params"], result["bills"], result["database"]
    peak = result["peak"]
    lines = ["# 高峰压测报告", ""]
    lines.append(
        "存档最忙 15 分钟（%s 起，%s 至 %s 的近 12 个月）：开单 %d、结账 %d、加项目 %d、团购核销 %d。"
        % (peak["window_start"], peak["archive_from"], peak["archive_to"], peak["counts"]["open_order"], peak["counts"]["checkout"],
           peak["counts"]["add_order_item"], peak["counts"]["groupbuy_redeem"])
    )
    lines.append("存档共 %d 张单，其中 %d 张时间解析不了、没有计入窗口统计。" % (peak["bills_total"], peak["bills_unparsed_time"]))
    target = result["plan"]["target_per_minute"]
    lines.append(
        "放大 %s 倍、持续 %s 分钟、%d 个 worker：计划 %d 张单（%s），目标每分钟开单 %s、结账 %s、核销 %s；实际用时 %s 秒。"
        % (params["factor"], params["duration_minutes"], params["workers"], bills["planned"],
           "、".join("%s %d" % kv for kv in sorted(result["plan"]["by_kind"].items())), target["open_order"], target["checkout"],
           target["groupbuy_redeem"], result["elapsed_seconds"])
    )
    lines.append("成功 %d 张，整单失败 %d 张；实际类型 %s（卡单退成现付 %d 张）；单据开始时刻 p95 滞后 %s 毫秒。"
        % (bills["completed"], bills["failed"], "、".join("%s %d" % kv for kv in sorted(bills["by_kind_actual"].items())), bills["card_fallback"], _fmt(bills["start_lag_p95_ms"])))
    lines += ["", "## 各接口（毫秒）", "", "| 接口 | 次数 | 错误 | p50 | p95 | p99 | 最大 |", "| --- | --- | --- | --- | --- | --- | --- |"]
    for name, row in result["endpoints"].items():
        lines.append("| %s | %d | %d | %s | %s | %s | %s |" % (name, row["count"], row["errors"], _fmt(row["p50"]), _fmt(row["p95"]), _fmt(row["p99"]), _fmt(row["max"])))
    lines += ["", "## p95 超过 1 秒的接口", ""]
    lines.append("、".join(result["slow_endpoints"]) if result["slow_endpoints"] else "没有。")
    lines += ["", "## 错误（顾客名、手机号已抹掉）", ""]
    for item in result["top_errors"]:
        lines.append("- %s ×%d：%s" % (item["endpoint"], item["count"], item["message"]))
    if not result["top_errors"]:
        lines.append("没有。")
    lines += ["", "## 数据库", ""]
    lines.append(
        "采样 %d 次（采不到 %d 次）；连接数峰值 %s（max_connections %s）；等锁连接数最大 %s，有等锁的采样 %d 次；"
        "死锁 %s → %s（增加 %s）。"
        % (db["samples"], db["probe_errors"], _fmt(db["connections_peak"]), _fmt(db["max_connections"]), _fmt(db["lock_waiting_max"]),
           db["lock_wait_samples"], _fmt(db["deadlocks_before"]), _fmt(db["deadlocks_after"]), _fmt(db["deadlocks_delta"]),
           )
    )
    lines.append(
        "接口错误：500 internal error %d 次、客户端超时 %d 次（后端把未知错误统一成 500，也没设 lock_timeout，锁等待只能看上面 pg_stat_activity 的采样；"
        "错误文字里匹配到锁超时 %d 次、死锁 %d 次仅供参考）。"
        % (result["internal_errors"], result["client_timeouts"], result["lock_timeout_errors"], result["deadlock_errors"])
    )
    lines += ["", "## 门店 AI", ""]
    for label in ("before", "after"):
        snap = result["ai"][label]
        clock = snap["dev_clock"]
        lines.append(
            "- 压测%s：开发时钟 %s；AI 运行 %s。"
            % ("前" if label == "before" else "后", "无" if clock is None else "%s 倍速 %s" % (clock["now"], clock["speed"]),
               "读不到" if snap["runs"] is None else "%d 个 %s" % (snap["runs"]["count"], snap["runs"]["by_status"]))
        )
    lines += ["", "## 备注", ""] + ["- " + note for note in result["notes"]]
    return "\n".join(lines) + "\n"


def peak_only(db_path, out_dir=None):
    peak = peak_from_archive(db_path)
    if out_dir is not None:
        Path(out_dir).mkdir(parents=True, exist_ok=True)
        (Path(out_dir) / "peak.json").write_text(json.dumps(peak, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")
    return peak
