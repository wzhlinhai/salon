"""钱的不变量巡检的测试：同名同列的 SQLite 合成表跑同一份 SQL，每条不变量一个干净例子、一个违反例子。

不连任何数据库容器；PsqlRunner 只测它发出的命令（subprocess 被替换）。
"""

import contextlib
import io
import json
import os
import sqlite3
import unittest
from pathlib import Path
from tempfile import TemporaryDirectory
from unittest import mock

from mgj import money_invariants, replay
from mgj.__main__ import main

SCHEMA = """
CREATE TABLE card_ledger (id text, card_id text, principal_before numeric, principal_delta numeric,
  principal_after numeric, bonus_before numeric, bonus_delta numeric, bonus_after numeric, "at" text);
CREATE TABLE orders (id text, status text);
CREATE TABLE order_items (id text, order_id text, price numeric, discount numeric, removed_at text);
CREATE TABLE checkouts (id text, store_id text, business_date text);
CREATE TABLE order_payments (id text, store_id text, checkout_id text, order_id text, method text,
  amount numeric, card_ledger_id text);
CREATE TABLE debts (id text, amount numeric, order_payment_id text);
CREATE TABLE debt_repayments (id text, store_id text, debt_id text, amount numeric, method text, business_date text);
CREATE TABLE sale_payments (id text, store_id text, method text, amount numeric, business_date text);
CREATE TABLE card_refunds (id text, store_id text, method text, amount numeric, business_date text);
CREATE TABLE aftersales (id text, status text);
CREATE TABLE aftersale_refunds (id text, store_id text, aftersale_id text, method text, amount numeric, business_date text);
CREATE TABLE order_voids (id text, store_id text, order_id text, business_date text);
CREATE TABLE day_closes (store_id text, business_date text, version integer, system text, differences text,
  cash_counted numeric, unionpay_actual numeric, wechat_actual numeric, alipay_actual numeric);
"""

STORE = "11111111-aaaa-bbbb-cccc-000000000001"
OPEN = []


def tearDownModule():
    for conn in OPEN:
        conn.close()


def day_close(day, version, system, actual, differences=None):
    """system 和 actual 是 {方式: 金额}；differences 不给就按实收 − 系统应收生成。"""
    methods = ("cash", "unionpay", "wechat", "alipay")
    on_site = [{"method": m, "label": m, "amount": system.get(m, "0.00")} for m in methods]
    if differences is None:
        differences = [
            {
                "method": m,
                "label": m,
                "system": system.get(m, "0.00"),
                "actual": actual.get(m, "0.00"),
                "difference": "%.2f" % (float(actual.get(m, "0.00")) - float(system.get(m, "0.00"))),
            }
            for m in methods
        ]
    return (
        STORE, day, version, json.dumps({"business_date": day, "on_site": on_site, "non_site": []}),
        json.dumps(differences),
        actual.get("cash", "0.00"), actual.get("unionpay", "0.00"),
        actual.get("wechat", "0.00"), actual.get("alipay", "0.00"),
    )


def clean_db():
    """一份自洽的合成账：卡、两张已结账单（卡支付、现金加挂账）、还款、开卡收款、作废单、售后退款和三个营业日的日结。"""
    conn = sqlite3.connect(":memory:")
    OPEN.append(conn)
    conn.executescript(SCHEMA)
    many = lambda sql, rows: conn.executemany(sql, rows)  # noqa: E731
    many(
        "INSERT INTO card_ledger VALUES (?,?,?,?,?,?,?,?,?)",
        [
            ("L1", "C1", 0, 1000, 1000, 0, 100, 100, "2026-09-01 10:00"),
            ("L2", "C1", 1000, -150, 850, 100, -50, 50, "2026-09-02 10:00"),
            ("L3", "C2", 0, 500, 500, 0, 0, 0, "2026-09-01 11:00"),
        ],
    )
    many(
        "INSERT INTO orders VALUES (?,?)",
        [("O1", "paid"), ("O2", "paid"), ("O3", "voided"), ("O4", "open")],
    )
    many(
        "INSERT INTO order_items VALUES (?,?,?,?,?)",
        [
            ("I1", "O1", 250, 50, None),
            ("I2", "O1", 999, 0, "2026-09-02 09:00"),
            ("I3", "O2", 100, 0, None),
            ("I4", "O3", 30, 0, None),
            ("I5", "O4", 77, 0, None),
        ],
    )
    many("INSERT INTO checkouts VALUES (?,?,?)", [("K1", STORE, "2026-09-02"), ("K2", STORE, "2026-09-02"), ("K3", STORE, "2026-09-02")])
    many(
        "INSERT INTO order_payments VALUES (?,?,?,?,?,?,?)",
        [
            ("P1", STORE, "K1", "O1", "card", 200, "L2"),
            ("P2", STORE, "K2", "O2", "cash", 60, None),
            ("P3", STORE, "K2", "O2", "debt", 40, None),
            ("P4", STORE, "K3", "O3", "cash", 30, None),
        ],
    )
    many("INSERT INTO debts VALUES (?,?,?)", [("D1", 40, "P3"), ("D2", 25, None)])
    many("INSERT INTO debt_repayments VALUES (?,?,?,?,?,?)", [("R1", STORE, "D1", 15, "cash", "2026-09-02")])
    many("INSERT INTO sale_payments VALUES (?,?,?,?,?)", [("S1", STORE, "cash", 1000, "2026-09-01")])
    many("INSERT INTO aftersales VALUES (?,?)", [("A1", "approved"), ("A2", "rejected")])
    many(
        "INSERT INTO aftersale_refunds VALUES (?,?,?,?,?,?)",
        [("F1", STORE, "A1", "wechat", 10, "2026-09-03"), ("F2", STORE, "A2", "wechat", 99, "2026-09-03")],
    )
    many("INSERT INTO order_voids VALUES (?,?,?,?)", [("V1", STORE, "O3", "2026-09-03")])
    many(
        "INSERT INTO day_closes VALUES (?,?,?,?,?,?,?,?,?)",
        [
            day_close("2026-09-01", 1, {"cash": "1000.00"}, {"cash": "1000.00"}),
            # 旧版本不同，只看最新版本。
            day_close("2026-09-02", 1, {"cash": "1.00"}, {"cash": "1.00"}),
            day_close("2026-09-02", 2, {"cash": "105.00"}, {"cash": "100.00"}),
            day_close("2026-09-03", 1, {"cash": "-30.00", "wechat": "-10.00"}, {}),
        ],
    )
    return conn


def run_checks(conn):
    result = money_invariants.check(money_invariants.SqliteRunner(conn))
    return {item["name"]: item for item in result["invariants"]}, result


class CleanTests(unittest.TestCase):
    def test_clean_data_has_zero_violations_everywhere(self):
        by_name, result = run_checks(clean_db())
        self.assertEqual(result["status"], "ok")
        self.assertEqual(result["total_violations"], 0)
        self.assertEqual(sorted(by_name), sorted(money_invariants.NAMES))
        for name, item in by_name.items():
            self.assertEqual(item["violations"], 0, name)
            self.assertEqual(item["examples"], [], name)
            self.assertGreater(item["checked"], 0, name)
        self.assertEqual(by_name["card_principal_balance"]["checked"], 2)
        self.assertEqual(by_name["order_payments_total"]["checked"], 3)
        self.assertEqual(by_name["day_close_system"]["checked"], 3)


class ViolationTests(unittest.TestCase):
    """每个例子只破坏一条不变量，其余仍为 0。"""

    def violated(self, statements, expected, ref):
        conn = clean_db()
        for sql in statements:
            conn.execute(sql)
        by_name, result = run_checks(conn)
        bad = {name: item["violations"] for name, item in by_name.items() if item["violations"]}
        self.assertEqual(bad, {expected: 1})
        self.assertEqual(by_name[expected]["examples"][0]["ref"], ref)
        self.assertEqual(result["total_violations"], 1)
        return by_name[expected]["examples"][0]

    def test_card_principal_balance(self):
        example = self.violated(["UPDATE card_ledger SET principal_after = 860 WHERE id = 'L2'"], "card_principal_balance", "C1")
        self.assertIn("860", example["detail"])

    def test_card_bonus_balance(self):
        self.violated(["UPDATE card_ledger SET bonus_after = 60 WHERE id = 'L2'"], "card_bonus_balance", "C1")

    def test_card_ledger_chain(self):
        self.violated(["UPDATE card_ledger SET principal_before = 900 WHERE id = 'L2'"], "card_ledger_chain", "C1")

    def test_first_ledger_row_must_start_from_zero(self):
        self.violated(["UPDATE card_ledger SET bonus_before = 5 WHERE id = 'L3'"], "card_ledger_chain", "C2")

    def test_order_payments_total(self):
        example = self.violated(["UPDATE order_items SET price = 260 WHERE id = 'I1'"], "order_payments_total", "O1")
        self.assertIn("210", example["detail"])

    def test_paid_order_without_payments_is_a_violation(self):
        self.violated(
            ["INSERT INTO orders VALUES ('O5', 'paid')", "INSERT INTO order_items VALUES ('I6', 'O5', 10, 0, NULL)"],
            "order_payments_total",
            "O5",
        )

    def test_card_payment_ledger(self):
        self.violated(
            ["UPDATE card_ledger SET bonus_delta = -40, bonus_after = 60 WHERE id = 'L2'"],
            "card_payment_ledger",
            "P1",
        )

    def test_debt_matches_payments(self):
        example = self.violated(["UPDATE debts SET amount = 35 WHERE id = 'D1'"], "debt_matches_payments", "P3")
        self.assertIn("35", example["detail"])

    def test_debt_payment_without_debt_row(self):
        self.violated(
            ["INSERT INTO order_payments VALUES ('P9', '" + STORE + "', 'K1', 'O4', 'debt', 5, NULL)"],
            "debt_matches_payments",
            "P9",
        )

    def test_debt_not_overpaid(self):
        self.violated(
            ["INSERT INTO debt_repayments VALUES ('R2', '" + STORE + "', 'D1', 30, 'cash', '2026-09-04')"],
            "debt_not_overpaid",
            "D1",
        )

    def test_day_close_system(self):
        example = self.violated(
            ["INSERT INTO debt_repayments VALUES ('R2', '" + STORE + "', 'D1', 5, 'cash', '2026-09-02')"],
            "day_close_system",
            "2026-09-02@" + STORE[:8],
        )
        self.assertIn("cash", example["detail"])

    def test_day_close_differences(self):
        diffs = json.dumps(
            [
                {"method": "cash", "label": "cash", "system": "105.00", "actual": "100.00", "difference": "1.00"},
                {"method": "unionpay", "label": "unionpay", "system": "0.00", "actual": "0.00", "difference": "0.00"},
                {"method": "wechat", "label": "wechat", "system": "0.00", "actual": "0.00", "difference": "0.00"},
                {"method": "alipay", "label": "alipay", "system": "0.00", "actual": "0.00", "difference": "0.00"},
            ]
        )
        conn = clean_db()
        conn.execute("UPDATE day_closes SET differences = ? WHERE version = 2", (diffs,))
        by_name, _ = run_checks(conn)
        self.assertEqual(
            {name: item["violations"] for name, item in by_name.items() if item["violations"]},
            {"day_close_differences": 1},
        )

    def test_voided_order_payments_leave_the_day_stream(self):
        conn = clean_db()
        conn.execute("DELETE FROM order_voids")
        by_name, _ = run_checks(conn)
        self.assertEqual(by_name["day_close_system"]["violations"], 1)

    def test_only_approved_aftersale_refunds_count(self):
        conn = clean_db()
        conn.execute("UPDATE aftersales SET status = 'approved' WHERE id = 'A2'")
        by_name, _ = run_checks(conn)
        self.assertEqual(by_name["day_close_system"]["violations"], 1)


class MechanicsTests(unittest.TestCase):
    def test_examples_are_capped_and_counts_are_full(self):
        conn = clean_db()
        for number in range(8):
            conn.execute("INSERT INTO debts VALUES (?, 10, ?)", ("X%d" % number, "PX%d" % number))
            conn.execute("INSERT INTO order_payments VALUES (?, ?, 'K1', 'O1', 'debt', 10, NULL)", ("PX%d" % number, STORE))
        result = money_invariants.check(money_invariants.SqliteRunner(conn), limit=3)
        item = next(i for i in result["invariants"] if i["name"] == "debt_matches_payments")
        self.assertEqual(item["violations"], 0)
        conn.execute("UPDATE debts SET amount = 11 WHERE id LIKE 'X%'")
        result = money_invariants.check(money_invariants.SqliteRunner(conn), limit=3)
        item = next(i for i in result["invariants"] if i["name"] == "debt_matches_payments")
        self.assertEqual(item["violations"], 8)
        self.assertEqual(len(item["examples"]), 3)

    def test_runners_reject_anything_but_a_single_select(self):
        for runner in (money_invariants.SqliteRunner(clean_db()), money_invariants.PsqlRunner("c")):
            for sql in ("DELETE FROM debts", "SELECT 1; DELETE FROM debts", "update debts set amount = 0"):
                with self.assertRaisesRegex(money_invariants.InvariantError, "单条 SELECT"):
                    runner.query(sql)

    def test_psql_runner_runs_a_read_only_session_in_the_container(self):
        done = mock.Mock(returncode=0, stdout='[{"n": 1}]\n', stderr="")
        with mock.patch.object(money_invariants.subprocess, "run", return_value=done) as run:
            rows = money_invariants.PsqlRunner("salon-dev-db-1").query("WITH a AS (SELECT 1 AS n) SELECT n FROM a")
        self.assertEqual(rows, [{"n": 1}])
        command = run.call_args.args[0]
        self.assertEqual(command[:2], ["docker", "exec"])
        self.assertIn("PGOPTIONS=-c default_transaction_read_only=on", command)
        self.assertIn("salon-dev-db-1", command)
        self.assertTrue(run.call_args.kwargs["input"].startswith("SELECT coalesce(json_agg"))

    def test_psql_failure_is_reported_as_unavailable_not_raised(self):
        done = mock.Mock(returncode=1, stdout="", stderr="no such container")
        with mock.patch.object(money_invariants.subprocess, "run", return_value=done):
            result = money_invariants.check_container("gone")
        self.assertEqual(result["status"], "unavailable")
        self.assertIn("no such container", result["error"])
        self.assertIn("没有运行成功", money_invariants.render_report(result))
        with mock.patch.object(money_invariants.subprocess, "run", side_effect=OSError("no docker")):
            self.assertEqual(money_invariants.check_container("gone")["status"], "unavailable")

    def test_render_shows_counts_examples_and_bill_labels(self):
        conn = clean_db()
        conn.execute("UPDATE order_items SET price = 260 WHERE id = 'I1'")
        _, result = run_checks(conn)
        money_invariants.label_examples(result, {"O1": "B001"})
        text = money_invariants.render_report(result)
        self.assertIn("共 1 项违反", text)
        self.assertIn("`O1`（美管加单号 B001）", text)
        self.assertIn("order_payments_total", text)
        clean_text = money_invariants.render_report(run_checks(clean_db())[1])
        self.assertIn("全部为 0", clean_text)

    def test_summary_has_no_examples(self):
        conn = clean_db()
        conn.execute("UPDATE order_items SET price = 260 WHERE id = 'I1'")
        summary = money_invariants.summary(run_checks(conn)[1])
        self.assertEqual(summary["total_violations"], 1)
        self.assertEqual(summary["violations"]["order_payments_total"], 1)
        self.assertNotIn("O1", json.dumps(summary))


class CommandTests(unittest.TestCase):
    def run_main(self, argv, check_result=None):
        out = io.StringIO()
        with contextlib.redirect_stdout(out), mock.patch.dict(os.environ, {"DEV_DB_PORT": ""}), \
                mock.patch.object(money_invariants, "check_container", return_value=check_result) as check:
            code = main(argv)
        return code, out.getvalue(), check

    def test_command_exits_one_on_violations_and_writes_reports(self):
        conn = clean_db()
        conn.execute("UPDATE order_items SET price = 260 WHERE id = 'I1'")
        result = money_invariants.check(money_invariants.SqliteRunner(conn))
        with TemporaryDirectory() as temp:
            code, text, check = self.run_main(["money-invariants", "--out", temp, "--examples", "2"], result)
            payload = json.loads((Path(temp) / "money-invariants.json").read_text(encoding="utf-8"))
            report = (Path(temp) / "money-invariants.md").read_text(encoding="utf-8")
        self.assertEqual(code, 1)
        self.assertEqual(check.call_args.args, ("salon-dev-db-55432", 2))
        self.assertEqual(payload["total_violations"], 1)
        self.assertIn("共 1 项违反", report)
        self.assertIn("共 1 项违反", text)

    def test_command_exits_zero_when_clean_and_one_when_unavailable(self):
        clean = money_invariants.check(money_invariants.SqliteRunner(clean_db()))
        self.assertEqual(self.run_main(["money-invariants", "--db-container", "x"], clean)[0], 0)
        unavailable = {"status": "unavailable", "error": "e", "invariants": [], "total_violations": None}
        self.assertEqual(self.run_main(["money-invariants"], unavailable)[0], 1)

    def test_replay_command_passes_container_unless_switched_off(self):
        base = [
            "replay", "--db", "a.sqlite", "--month", "2026-09", "--api", "http://x", "--account", "boss",
            "--password", "pw", "--scheme", "s.json", "--out", "out",
        ]
        fake = {"bills_total": 1, "bills_replayed": 1, "bills_failed": 0}
        for extra, expected in (([], "salon-dev-db-55432"), (["--db-container", "mine"], "mine"), (["--no-money-check"], None)):
            with mock.patch.dict(os.environ, {"DEV_DB_PORT": ""}), \
                    mock.patch.object(replay, "run", return_value=fake) as run, \
                    contextlib.redirect_stdout(io.StringIO()):
                self.assertEqual(main(base + extra), 0)
            self.assertEqual(run.call_args.kwargs["db_container"], expected)


if __name__ == "__main__":
    unittest.main()
