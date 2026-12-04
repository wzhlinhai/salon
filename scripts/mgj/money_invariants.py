"""钱的不变量巡检：对一个开发库只读地检查卡、收款、日结、欠款是否自洽。

所有查询都是 SELECT：经 docker exec 进开发库容器跑 psql，并用 PGOPTIONS 把会话设成只读事务。
SQL 只用 PostgreSQL 和 SQLite 都认的写法（窗口函数、CAST、CASE、COALESCE），
测试里用同名同列的 SQLite 合成表跑同一份 SQL。输出里只有单号、卡号、日期和金额，不含顾客姓名、手机号。
"""

import json
import re
import subprocess
from decimal import Decimal, InvalidOperation

DEFAULT_EXAMPLES = 5
TOLERANCE = "0.005"
ON_SITE = ("cash", "unionpay", "wechat", "alipay")
_ON_SITE_SQL = ", ".join("'" + method + "'" for method in ON_SITE)
_READ_ONLY = re.compile(r"^\s*(select|with)\b", re.IGNORECASE)


class InvariantError(RuntimeError):
    """连不上库或查询失败。"""


class PsqlRunner:
    """经 docker exec 在开发库容器里跑只读 psql，每条查询返回字典列表。"""

    def __init__(self, container):
        self.container = container

    def query(self, sql):
        if not _READ_ONLY.match(sql) or ";" in sql:
            raise InvariantError("巡检只允许单条 SELECT")
        wrapped = "SELECT coalesce(json_agg(row_to_json(q)), '[]'::json) FROM (" + sql + ") q"
        command = [
            "docker", "exec", "-i", "-e", "PGOPTIONS=-c default_transaction_read_only=on",
            self.container, "psql", "-U", "postgres", "-d", "postgres", "-v", "ON_ERROR_STOP=1", "-tA",
        ]
        try:
            done = subprocess.run(command, input=wrapped, capture_output=True, text=True, check=False)
        except OSError as error:
            raise InvariantError("跑不起 docker：" + str(error)) from error
        if done.returncode != 0:
            raise InvariantError("psql 失败（容器 " + self.container + "）：" + done.stderr.strip()[:400])
        try:
            return json.loads(done.stdout.strip())
        except ValueError as error:
            raise InvariantError("psql 输出读不懂：" + done.stdout.strip()[:200]) from error


class SqliteRunner:
    """测试用：在同名同列的 SQLite 合成表上跑同一份 SQL。"""

    def __init__(self, conn):
        self.conn = conn

    def query(self, sql):
        if not _READ_ONLY.match(sql) or ";" in sql:
            raise InvariantError("巡检只允许单条 SELECT")
        cursor = self.conn.execute(sql)
        names = [column[0] for column in cursor.description]
        return [dict(zip(names, row)) for row in cursor.fetchall()]


# 卡：余额取最新一行流水的 after，应等于本金、赠金各自的 delta 之和。
_CARD_TOTALS = """WITH ranked AS (
  SELECT card_id, principal_delta, bonus_delta, principal_after, bonus_after,
         row_number() OVER (PARTITION BY card_id ORDER BY "at" DESC, id DESC) AS rn
  FROM card_ledger),
totals AS (
  SELECT card_id, sum(principal_delta) AS p_sum, sum(bonus_delta) AS b_sum,
         max(CASE WHEN rn = 1 THEN principal_after END) AS p_bal,
         max(CASE WHEN rn = 1 THEN bonus_after END) AS b_bal
  FROM ranked GROUP BY card_id)
"""

_DEBT_PAYMENT_VIOLATIONS = """SELECT p.id AS ref,
  '挂账支付 ' || CAST(p.amount AS text) || '，欠款 ' || coalesce(CAST(d.amount AS text), '无') AS detail
FROM order_payments p LEFT JOIN debts d ON d.order_payment_id = p.id
WHERE p.method = 'debt' AND (d.id IS NULL OR abs(d.amount - p.amount) >= {tol})
UNION ALL
SELECT d.id AS ref, '欠款对应的支付方式是 ' || p.method AS detail
FROM debts d JOIN order_payments p ON p.id = d.order_payment_id
WHERE p.method <> 'debt'""".format(tol=TOLERANCE)

# 每条：名称、说明、检查对象（ref 列）、违反项（ref、detail 列）。
SQL_INVARIANTS = [
    {
        "name": "card_principal_balance",
        "title": "卡本金余额 = 本金流水之和",
        "scope": _CARD_TOTALS + "SELECT card_id AS ref FROM totals",
        "violations": _CARD_TOTALS
        + "SELECT card_id AS ref, '余额 ' || CAST(p_bal AS text) || '，流水合计 ' || CAST(p_sum AS text) AS detail "
        + "FROM totals WHERE abs(p_bal - p_sum) >= " + TOLERANCE,
    },
    {
        "name": "card_bonus_balance",
        "title": "卡赠送金余额 = 赠送金流水之和",
        "scope": _CARD_TOTALS + "SELECT card_id AS ref FROM totals",
        "violations": _CARD_TOTALS
        + "SELECT card_id AS ref, '余额 ' || CAST(b_bal AS text) || '，流水合计 ' || CAST(b_sum AS text) AS detail "
        + "FROM totals WHERE abs(b_bal - b_sum) >= " + TOLERANCE,
    },
    {
        "name": "card_ledger_chain",
        "title": "卡流水首尾相接（每行变动前 = 上一行变动后，首行为 0）",
        "scope": "SELECT DISTINCT card_id AS ref FROM card_ledger",
        "violations": """WITH linked AS (
  SELECT card_id, principal_before, bonus_before,
         lag(principal_after) OVER (PARTITION BY card_id ORDER BY "at", id) AS prev_p,
         lag(bonus_after) OVER (PARTITION BY card_id ORDER BY "at", id) AS prev_b
  FROM card_ledger)
SELECT card_id AS ref, CAST(count(*) AS text) || ' 行对不上' AS detail FROM linked
WHERE abs(principal_before - coalesce(prev_p, 0)) >= {tol} OR abs(bonus_before - coalesce(prev_b, 0)) >= {tol}
GROUP BY card_id""".format(tol=TOLERANCE),
    },
    {
        "name": "order_payments_total",
        "title": "每笔已结账单的各支付方式金额之和 = 单的实收（未删项目行 价格 − 折扣 之和）",
        "scope": "SELECT id AS ref FROM orders WHERE status IN ('paid', 'voided')",
        "violations": """SELECT o.id AS ref,
  '支付合计 ' || CAST(coalesce(p.pay, 0) AS text) || '，实收 ' || CAST(coalesce(i.net, 0) AS text) AS detail
FROM orders o
LEFT JOIN (SELECT order_id, sum(amount) AS pay FROM order_payments GROUP BY order_id) p ON p.order_id = o.id
LEFT JOIN (SELECT order_id, sum(price - discount) AS net FROM order_items WHERE removed_at IS NULL GROUP BY order_id) i
  ON i.order_id = o.id
WHERE o.status IN ('paid', 'voided') AND abs(coalesce(p.pay, 0) - coalesce(i.net, 0)) >= {tol}""".format(tol=TOLERANCE),
    },
    {
        "name": "card_payment_ledger",
        "title": "卡支付金额 = 对应卡流水扣掉的本金加赠送金",
        "scope": "SELECT id AS ref FROM order_payments WHERE method = 'card'",
        "violations": """SELECT p.id AS ref,
  '支付 ' || CAST(p.amount AS text) || '，流水扣款 ' || CAST(0 - (l.principal_delta + l.bonus_delta) AS text) AS detail
FROM order_payments p JOIN card_ledger l ON l.id = p.card_ledger_id
WHERE p.method = 'card' AND abs(p.amount + l.principal_delta + l.bonus_delta) >= {tol}""".format(tol=TOLERANCE),
    },
    {
        "name": "debt_matches_payments",
        "title": "每笔挂账支付恰有一条同额欠款流水（欠款余额 = 欠款流水 − 还款流水，余额本身不落库）",
        "scope": "SELECT id AS ref FROM order_payments WHERE method = 'debt'",
        "violations": _DEBT_PAYMENT_VIOLATIONS,
    },
    {
        "name": "debt_not_overpaid",
        "title": "每笔欠款的还款合计不超过欠款（余额不为负）",
        "scope": "SELECT id AS ref FROM debts",
        "violations": """SELECT d.id AS ref, '欠款 ' || CAST(d.amount AS text) || '，已还 ' || CAST(r.repaid AS text) AS detail
FROM debts d JOIN (SELECT debt_id, sum(amount) AS repaid FROM debt_repayments GROUP BY debt_id) r ON r.debt_id = d.id
WHERE r.repaid - d.amount >= {tol}""".format(tol=TOLERANCE),
    },
]

_DAY_CLOSE_SQL = """SELECT CAST(d.store_id AS text) AS store_id, CAST(d.business_date AS text) AS business_date,
  CAST(d.system AS text) AS system, CAST(d.differences AS text) AS differences,
  CAST(d.cash_counted AS text) AS cash, CAST(d.unionpay_actual AS text) AS unionpay,
  CAST(d.wechat_actual AS text) AS wechat, CAST(d.alipay_actual AS text) AS alipay
FROM day_closes d
WHERE d.version = (SELECT max(x.version) FROM day_closes x WHERE x.store_id = d.store_id AND x.business_date = d.business_date)"""

# 日结的系统应收口径（backend/internal/closing/system.go）：结账非卡支付 + 还款 + 开卡充值收款 − 卡退款 − 售后退款 − 作废退回。
_DAY_MOVES_SQL = """WITH moves AS (
  SELECT c.store_id, c.business_date, p.method, p.amount AS amount
  FROM order_payments p JOIN checkouts c ON c.id = p.checkout_id
  UNION ALL SELECT store_id, business_date, method, amount FROM debt_repayments
  UNION ALL SELECT store_id, business_date, method, amount FROM sale_payments
  UNION ALL SELECT store_id, business_date, method, 0 - amount FROM card_refunds
  UNION ALL SELECT r.store_id, r.business_date, r.method, 0 - r.amount
    FROM aftersale_refunds r JOIN aftersales a ON a.id = r.aftersale_id WHERE a.status = 'approved'
  UNION ALL SELECT v.store_id, v.business_date, p.method, 0 - p.amount
    FROM order_voids v JOIN order_payments p ON p.order_id = v.order_id)
SELECT CAST(store_id AS text) AS store_id, CAST(business_date AS text) AS business_date, method,
  CAST(sum(amount) AS text) AS amount
FROM moves WHERE method IN (""" + _ON_SITE_SQL + """)
GROUP BY store_id, business_date, method"""

DAY_CLOSE_INVARIANTS = [
    ("day_close_system", "每个已日结营业日（最新版本）的系统应收 = 当天现场收款流水之和"),
    ("day_close_differences", "日结差额自洽：差额 = 实收 − 系统应收，系统应收与快照一致"),
]

NAMES = [item["name"] for item in SQL_INVARIANTS] + [name for name, _ in DAY_CLOSE_INVARIANTS]


def _quantize(value):
    return Decimal(str(value)).quantize(Decimal("0.01"))


def _amount(value):
    try:
        return _quantize(value)
    except (InvalidOperation, ValueError, TypeError):
        return None


def _sql_invariant(runner, item, limit):
    counts = runner.query(
        "SELECT (SELECT count(*) FROM (" + item["scope"] + ") s) AS checked, "
        "(SELECT count(*) FROM (" + item["violations"] + ") v) AS violations"
    )[0]
    examples = runner.query(
        "SELECT ref, detail FROM (" + item["violations"] + ") v ORDER BY ref LIMIT " + str(int(limit))
    )
    return {
        "name": item["name"],
        "title": item["title"],
        "checked": int(counts["checked"]),
        "violations": int(counts["violations"]),
        "examples": [{"ref": str(row["ref"]), "detail": str(row["detail"])} for row in examples],
    }


def _day_close_invariants(runner, limit):
    closes = runner.query(_DAY_CLOSE_SQL)
    moves = {}
    for row in runner.query(_DAY_MOVES_SQL):
        moves[(row["store_id"], row["business_date"], row["method"])] = _amount(row["amount"])
    system_bad, diff_bad = [], []
    for row in sorted(closes, key=lambda r: (r["business_date"], r["store_id"])):
        ref = row["business_date"] + "@" + row["store_id"][:8]
        try:
            system = json.loads(row["system"])
            stored = {line["method"]: _amount(line["amount"]) for line in system["on_site"]}
            diffs = json.loads(row["differences"])
        except (ValueError, KeyError, TypeError):
            system_bad.append((ref, "日结快照读不懂"))
            continue
        for method in ON_SITE:
            expected = moves.get((row["store_id"], row["business_date"], method), Decimal("0.00"))
            if stored.get(method) != expected:
                system_bad.append((ref, method + " 日结 " + str(stored.get(method)) + "，流水合计 " + str(expected)))
        by_method = {line.get("method"): line for line in diffs}
        for method in ON_SITE:
            line = by_method.get(method)
            actual = _amount(row[method])
            if line is None:
                diff_bad.append((ref, method + " 缺差额行"))
                continue
            system_amount, difference = _amount(line.get("system")), _amount(line.get("difference"))
            if (
                None in (actual, system_amount, difference)
                or system_amount != stored.get(method)
                or _amount(line.get("actual")) != actual
                or difference != actual - system_amount
            ):
                diff_bad.append((ref, method + " 差额 " + str(difference) + "，实收 " + str(actual) + " 减应收 " + str(system_amount)))
    out = []
    for (name, title), bad in zip(DAY_CLOSE_INVARIANTS, (system_bad, diff_bad)):
        refs = sorted(bad)
        out.append(
            {
                "name": name,
                "title": title,
                "checked": len(closes),
                "violations": len(refs),
                "examples": [{"ref": ref, "detail": detail} for ref, detail in refs[:limit]],
            }
        )
    return out


def check(runner, limit=DEFAULT_EXAMPLES):
    """跑全部不变量，返回 {status, invariants, total_violations}；查询失败时 status 为 unavailable。"""
    try:
        invariants = [_sql_invariant(runner, item, limit) for item in SQL_INVARIANTS]
        invariants += _day_close_invariants(runner, limit)
    except InvariantError as error:
        return {"status": "unavailable", "error": str(error), "invariants": [], "total_violations": None}
    return {
        "status": "ok",
        "invariants": invariants,
        "total_violations": sum(item["violations"] for item in invariants),
    }


def check_container(container, limit=DEFAULT_EXAMPLES):
    """对开发库容器跑巡检；不抛异常，连不上记 unavailable。"""
    return check(PsqlRunner(container), limit)


def summary(result):
    """只含状态和各条违反数，不含示例，供外发的汇总报告用。"""
    return {
        "status": result["status"],
        "total_violations": result["total_violations"],
        "violations": {item["name"]: item["violations"] for item in result["invariants"]},
    }


def label_examples(result, labels):
    """给示例补上美管加单号：labels 是 {本系统单 id: 美管加单号}。"""
    for item in result["invariants"]:
        for example in item["examples"]:
            if example["ref"] in labels:
                example["bill_no"] = labels[example["ref"]]


def render_lines(result):
    """渲染成 Markdown 行。"""

    def cell(value):
        return str(value).replace("|", "\\|").replace("\n", " ")

    lines = ["## 钱的不变量", ""]
    if result["status"] != "ok":
        return lines + ["巡检没有运行成功：" + cell(result.get("error", "")), ""]
    total = result["total_violations"]
    lines.append("共 " + str(total) + " 项违反。" if total else "全部为 0。")
    lines += ["", "| 不变量 | 检查对象数 | 违反数 |", "|---|---:|---:|"]
    for item in result["invariants"]:
        lines.append("| " + cell(item["title"]) + " (`" + item["name"] + "`) | " + str(item["checked"]) + " | " + str(item["violations"]) + " |")
    for item in result["invariants"]:
        if not item["examples"]:
            continue
        lines += ["", "`" + item["name"] + "` 示例（最多 " + str(len(item["examples"])) + " 个）：", ""]
        for example in item["examples"]:
            label = example.get("bill_no")
            lines.append("- `" + example["ref"] + "`" + ("（美管加单号 " + cell(label) + "）" if label else "") + "：" + cell(example["detail"]))
    notes = [
        "日结两条只检查已经日结的营业日；回放本身不做日结，回放后这两条的检查对象数通常是 0。",
    ]
    lines += [""] + ["- " + note for note in notes] + [""]
    return lines


def render_report(result):
    return "\n".join(render_lines(result))
