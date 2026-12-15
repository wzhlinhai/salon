"""mgj 工具的合成存档测试；不读取任何真实美管加文件。"""

import contextlib
import csv
import io
import json
import re
import sqlite3
import threading
import unittest
import zipfile
from datetime import date, datetime, timedelta
from decimal import Decimal
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from tempfile import TemporaryDirectory
from unittest import mock
from xml.etree import ElementTree as ET

from mgj import ai_lists, extract, fixture, history, load, loadtest, money_invariants, payroll_recon, rehearse, replay, seed
from mgj.__main__ import main
from mgj.client import ApiError, Client

MAIN_NS = "http://schemas.openxmlformats.org/spreadsheetml/2006/main"
REL_NS = "http://schemas.openxmlformats.org/officeDocument/2006/relationships"


def _read_workbook(archive):
    workbook = ET.fromstring(archive.read("xl/workbook.xml"))
    rels = ET.fromstring(archive.read("xl/_rels/workbook.xml.rels"))
    targets = {relation.get("Id"): relation.get("Target") for relation in rels}
    sheets = {}
    for sheet in workbook.find(f"{{{MAIN_NS}}}sheets"):
        target = targets[sheet.get(f"{{{REL_NS}}}id")]
        root = ET.fromstring(archive.read("xl/" + target))
        rows = []
        for row in root.findall(f".//{{{MAIN_NS}}}row"):
            values = []
            for cell in row.findall(f"{{{MAIN_NS}}}c"):
                text = cell.find(f"{{{MAIN_NS}}}is/{{{MAIN_NS}}}t")
                values.append(text.text if text is not None and text.text is not None else "")
            rows.append(values)
        sheets[sheet.get("name")] = rows
    return sheets


def read_workbook(path):
    with zipfile.ZipFile(path) as archive:
        return _read_workbook(archive)


def read_workbook_bytes(data):
    with zipfile.ZipFile(io.BytesIO(data)) as archive:
        return _read_workbook(archive)


def row_by_key(rows, key):
    for row in rows[1:]:
        if row and row[0] == key:
            return row
    raise AssertionError(f"missing row {key}")


def execute(db, sql, params=()):
    conn = sqlite3.connect(db)
    try:
        conn.execute(sql, params)
        conn.commit()
    finally:
        conn.close()


def execute_many(db, sql, rows):
    conn = sqlite3.connect(db)
    try:
        conn.executemany(sql, rows)
        conn.commit()
    finally:
        conn.close()


def card_row(customer_id, card_id, name, balance, gifted, state="正常"):
    return (customer_id, card_id, name, balance, gifted, state, "synthetic")


def parse_multipart_workbook(body):
    return read_workbook_bytes(body.split(b"\r\n\r\n", 1)[1].rsplit(b"\r\n--", 1)[0])


class ExtractTests(unittest.TestCase):
    def setUp(self):
        self.tmp = TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.root = Path(self.tmp.name)
        self._case_seq = 0

    def extract_fixture(self, mutate=None, **kwargs):
        self._case_seq += 1
        case_dir = self.root / f"case-{self._case_seq}"
        case_dir.mkdir()
        db = case_dir / "fixture.sqlite"
        fixture.build_fixture(db, **kwargs)
        if mutate:
            mutate(db)
        out = case_dir / "out"
        report = extract.run(db, out)
        return out, db, report

    def extract_sql(self, *stmts, **kwargs):
        def mutate(db):
            for sql, params in stmts:
                (execute_many if isinstance(params, list) else execute)(db, sql, params)

        return self.extract_fixture(mutate=mutate, **kwargs)

    def extract_cards(self, *rows, **kwargs):
        return self.extract_sql(("INSERT INTO archive_member_cards VALUES (?,?,?,?,?,?,?)", list(rows)), **kwargs)

    def catalog(self, out):
        return json.loads((out / "catalog.json").read_text(encoding="utf-8"))

    def discounts(self, out):
        return {
            ct["name"]: ct.get("discount_percent")
            for ct in self.catalog(out)["card_types"]
            if ct["kind"] == "stored_value"
        }

    def items_map(self, out):
        return {item["name"]: item["price"] for item in self.catalog(out)["items"]}

    def test_customers_cards_points_and_summary(self):
        out, _, report = self.extract_fixture()
        sheets = read_workbook(out / "import.xlsx")

        customers = {row[0]: row for row in sheets["顾客"][1:]}
        self.assertEqual(customers["C001"][2], "13800131234")
        self.assertEqual(customers["C002"][2], "")
        self.assertEqual(customers["C003"][3], "")

        stored = {row[0]: row for row in sheets["储值卡"][1:]}
        self.assertNotIn("K005", stored)
        self.assertEqual(
            {k: stored[k][6] for k in ("K001", "K002", "K003", "K004", "K007", "K008")},
            {"K001": "50", "K002": "", "K003": "30", "K004": "", "K007": "0", "K008": ""},
        )
        self.assertEqual(sheets["汇总"][1], ["6", "6", "7070.10", "250.00", "5"])
        self.assertEqual(report["skipped"]["invalid_phone_blanked"], 1)
        self.assertEqual(report["skipped"]["inactive_card"], 1)
        self.assertEqual(report["skipped"]["points_without_card"], 2)
        self.assertEqual(report["points_without_card_total"], "90")

    def test_money_rounding_median_and_fallback(self):
        out, _, _ = self.extract_fixture()
        catalog = self.catalog(out)
        items = {item["name"]: item["price"] for item in catalog["items"]}
        types = {ct["name"]: ct for ct in catalog["card_types"]}

        self.assertEqual(items["剪发"], "5569.60")
        self.assertEqual(row_by_key(read_workbook(out / "import.xlsx")["储值卡"], "K002")[3], "5569.60")
        for name, expected in (
            ("历史次卡-洗吹-造型", "75.00"),
            ("历史次卡-护理", "88.00"),
            ("历史次卡-套餐专属项目", "40.00"),
        ):
            self.assertEqual(types[name]["items"][0]["unit_price"], expected)

    def test_discount_mapping_and_missing_rule(self):
        out, _, report = self.extract_fixture()
        discounts = self.discounts(out)
        self.assertEqual(discounts["储值卡A"], "85.00")
        self.assertEqual(discounts["剪发次卡50-70"], "50.00")
        for name in ("零折卡", "十折卡", "无折扣卡"):
            self.assertIsNone(discounts[name])
        self.assertEqual(report["skipped"]["card_type_without_discount_rule"], 1)

    def test_package_only_item_and_first_hyphen_split(self):
        out, _, report = self.extract_fixture()
        packages = read_workbook(out / "import.xlsx")["次卡套餐"]

        self.assertEqual(self.items_map(out)["套餐专属项目"], "0.00")
        self.assertEqual(row_by_key(packages, "P100")[3], "洗吹-造型")
        self.assertEqual(row_by_key(packages, "P200")[2], "历史次卡-套餐专属项目")
        self.assertEqual(row_by_key(packages, "P101")[6], "")
        self.assertNotIn("P400", [row[0] for row in packages[1:]])
        self.assertEqual(report["skipped"]["item_from_package_only"], 1)
        self.assertEqual(report["skipped"]["package_used_up"], 1)

    def test_extract_is_byte_deterministic(self):
        out, db, _ = self.extract_fixture()
        second = self.root / "second"
        extract.run(db, second)
        for name in ("catalog.json", "import.xlsx", "extract-report.json"):
            self.assertEqual((out / name).read_bytes(), (second / name).read_bytes())

    def test_orphan_card_is_still_written(self):
        out, _, report = self.extract_fixture(orphan=True)
        self.assertEqual(row_by_key(read_workbook(out / "import.xlsx")["储值卡"], "K006")[1], "C999")
        self.assertEqual(report["counts"]["stored_cards"], 7)

    def test_missing_independent_views_do_not_fail(self):
        _, _, report = self.extract_fixture(independent=False)
        self.assertEqual(report["mgj_reported"], "not available")

    def test_checked_in_go_sample_matches(self):
        out, _, _ = self.extract_fixture()
        sample = Path(__file__).resolve().parents[1] / "backend/internal/dataio/testdata/mgj-sample.xlsx"
        self.assertEqual((out / "import.xlsx").read_bytes(), sample.read_bytes())

    def test_inactive_card_with_balance_is_imported(self):
        out, _, report = self.extract_cards(
            card_row("C004", "K009", "储值卡A", 381, 0, "来源状态 0/失效标记 1"),
            card_row("C004", "K010", "储值卡A", 0, 50, "来源状态 0/失效标记 1"),
        )
        sheets = read_workbook(out / "import.xlsx")
        self.assertEqual(row_by_key(sheets["储值卡"], "K009")[3], "381.00")
        self.assertEqual(row_by_key(sheets["储值卡"], "K010")[4], "50.00")
        self.assertEqual(report["skipped"]["inactive_card_imported_with_balance"], 2)
        self.assertEqual(report["skipped"]["inactive_card"], 1)
        self.assertEqual(sheets["汇总"][1][2:4], ["7451.10", "300.00"])

    def test_discount_sources_and_name_fallback(self):
        cases = [
            (
                "proposal_source",
                [
                    ("INSERT INTO archive_member_cards VALUES (?,?,?,?,?,?,?)", card_row("C004", "K010", "6.5", 0, 0)),
                    ("INSERT INTO ep_shop_proposal_card_types VALUES (?,?,?)", ("6.5", "6.5", "synthetic")),
                ],
                {},
                {"6.5": "65.00"},
                None,
            ),
            (
                "from_name",
                [(
                    "INSERT INTO archive_member_cards VALUES (?,?,?,?,?,?,?)",
                    [card_row("C004", "K011", "5.5特惠", 0, 0), card_row("C004", "K012", "7.5", 0, 0)],
                )],
                {},
                {"5.5特惠": "55.00", "7.5": "75.00"},
                2,
            ),
            (
                "all_real_names",
                [(
                    "INSERT INTO archive_member_cards VALUES (?,?,?,?,?,?,?)",
                    [card_row("C004", f"K03{i}", n, 0, 0) for i, n in enumerate(["5.5", "6.5", "7.5", "5.5特惠", "7.5特惠"])],
                )],
                {},
                {"5.5": "55.00", "6.5": "65.00", "7.5": "75.00", "5.5特惠": "55.00", "7.5特惠": "75.00"},
                5,
            ),
            (
                "proposal_missing_fallback",
                [("INSERT INTO archive_member_cards VALUES (?,?,?,?,?,?,?)", card_row("C004", "K013", "6.5", 0, 0))],
                {"proposal": False},
                {"6.5": "65.00"},
                1,
            ),
            (
                "identical_discount_duplicate",
                [("INSERT INTO ep_discount_rule_get_card_type_and_ori_discount VALUES (?,?,?)", ("储值卡A", "8.5", 1))],
                {},
                {"储值卡A": "85.00"},
                None,
            ),
        ]
        for label, stmts, kwargs, expected, from_name_count in cases:
            with self.subTest(case=label):
                out, _, report = self.extract_sql(*stmts, **kwargs)
                discounts = self.discounts(out)
                self.assertEqual({k: discounts[k] for k in expected}, expected)
                if from_name_count is not None:
                    self.assertEqual(report["skipped"]["discount_from_name"], from_name_count)

    def test_conflicting_duplicates_and_truncation_collision_abort(self):
        cases = [
            ("discount_duplicate", "INSERT INTO ep_discount_rule_get_card_type_and_ori_discount VALUES (?,?,?)", ("储值卡A", "9.5", 1), "储值卡A"),
            ("discount_across_sources", "INSERT INTO ep_shop_proposal_card_types VALUES (?,?,?)", ("储值卡A", "5", "synthetic"), "储值卡A"),
            ("item_duplicate", "INSERT INTO ep_api_shair_service_item_get VALUES (?,?,?,?,?)", (1006, "剪发", '{"price": 2}', 1, 1), "剪发"),
            (
                "truncation_collision",
                "INSERT INTO archive_member_cards VALUES (?,?,?,?,?,?,?)",
                [card_row("C004", "K021", "同" * 40 + "甲", 0, 0), card_row("C004", "K022", "同" * 40 + "乙", 0, 0)],
                "截断后重复",
            ),
        ]
        for label, sql, params, pattern in cases:
            with self.subTest(case=label):
                with self.assertRaisesRegex(RuntimeError, pattern):
                    self.extract_sql((sql, params))

    def test_latest_copy_zero_rows_are_absent(self):
        out, _, _ = self.extract_fixture()
        self.assertNotIn("剪发旧", self.items_map(out))
        self.assertEqual(self.discounts(out)["储值卡A"], "85.00")

    def test_stored_card_type_name_is_truncated(self):
        name = "长" * 45
        out, _, _ = self.extract_cards(card_row("C004", "K020", name, 0, 0))
        names = {ct["name"] for ct in self.catalog(out)["card_types"]}
        self.assertIn("长" * 40, names)
        self.assertNotIn(name, names)

    def test_negative_and_invalid_balances_are_skipped(self):
        out, _, report = self.extract_cards(card_row("C004", "K023", "储值卡A", -1, 0))
        sheets = read_workbook(out / "import.xlsx")
        self.assertNotIn("K023", [row[0] for row in sheets["储值卡"][1:]])
        self.assertEqual(report["skipped"]["negative_balance"], 1)
        self.assertEqual(sheets["汇总"][1][2], "7070.10")

        out, _, report = self.extract_cards(
            card_row("C004", "K024", "储值卡A", "abc", 0),
            card_row("C004", "K025", "储值卡A", 0, "NaN"),
            card_row("C004", "K026", "储值卡A", "Infinity", 0),
            card_row("C004", "K027", "储值卡A", None, None),
        )
        stored = read_workbook(out / "import.xlsx")["储值卡"]
        keys = [row[0] for row in stored[1:]]
        for key in ("K024", "K025", "K026"):
            self.assertNotIn(key, keys)
        self.assertEqual(row_by_key(stored, "K027")[3:5], ["0.00", "0.00"])
        self.assertEqual(report["skipped"]["invalid_balance"], 3)

    def test_item_invalid_price_becomes_zero(self):
        out, _, report = self.extract_sql((
            "INSERT INTO ep_api_shair_service_item_get VALUES (?,?,?,?,?)",
            [
                (1006, "负价", '{"price": -1}', 1, 1),
                (1007, "非数", '{"price": "NaN"}', 1, 1),
                (1008, "缺价", '{"price": null}', 1, 1),
                (1009, "无限", '{"price": "Infinity"}', 1, 1),
            ],
        ))
        items = self.items_map(out)
        for name in ("负价", "非数", "缺价", "无限"):
            self.assertEqual(items[name], "0.00")
        self.assertEqual(report["skipped"]["invalid_item_price"], 4)

    def test_fractional_points_and_quantity_are_rejected(self):
        out, _, report = self.extract_sql(
            ("INSERT INTO archive_members VALUES (?,?,?,?,?,?)", ("C007", "顾客七", "13500130000", "男", 1.5, "synthetic")),
            ("INSERT INTO archive_member_cards VALUES (?,?,?,?,?,?,?)", card_row("C007", "K026", "储值卡A", 0, 0)),
            ("INSERT INTO archive_member_packages VALUES (?,?,?,?,?,?,?)", ("C007", "500", "1003-护理", 1.5, 3, "2030-01-31", 5)),
        )
        sheets = read_workbook(out / "import.xlsx")
        self.assertEqual(row_by_key(sheets["储值卡"], "K026")[6], "")
        self.assertNotIn("P500", [row[0] for row in sheets["次卡套餐"][1:]])
        self.assertEqual(report["skipped"]["invalid_points"], 1)
        self.assertEqual(report["skipped"]["invalid_quantity"], 1)

    def test_date_validation(self):
        out, _, report = self.extract_sql((
            "INSERT INTO archive_member_packages VALUES (?,?,?,?,?,?,?)",
            [
                ("C004", "501", "1003-护理", 1, 1, "2030-01-31 12:00:00", 5),
                ("C004", "502", "1003-护理", 1, 1, "2030-01-31T12:00:00", 5),
                ("C004", "503", "1003-护理", 1, 1, "2030/01/31", 5),
                ("C004", "504", "1003-护理", 1, 1, "2030-02-30", 5),
                ("C004", "505", "1003-护理", 1, 1, "2030-1-1", 5),
            ],
        ))
        packages = read_workbook(out / "import.xlsx")["次卡套餐"]
        for key, expected in (("P501", "2030-01-31"), ("P502", "2030-01-31"), ("P503", ""), ("P504", ""), ("P505", "")):
            self.assertEqual(row_by_key(packages, key)[6], expected)
        self.assertEqual(report["skipped"]["invalid_date"], 4)

    def test_phone_stored_as_float_is_normalised(self):
        out, _, _ = self.extract_sql(
            ("INSERT INTO archive_members VALUES (?,?,?,?,?,?)", ("C008", "顾客八", 13800131234.0, "男", 0, "synthetic"))
        )
        customers = {row[0]: row for row in read_workbook(out / "import.xlsx")["顾客"][1:]}
        self.assertEqual(customers["C008"][2], "13800131234")

    def test_median_uses_raw_ratios_then_quantises_once(self):
        out, _, _ = self.extract_sql(
            ("INSERT INTO ep_api_shair_service_item_get VALUES (?,?,?,?,?)", (1006, "微量项目", '{"price": 1}', 1, 1)),
            (
                "INSERT INTO archive_member_packages VALUES (?,?,?,?,?,?,?)",
                [
                    ("C004", "600", "1006-微量项目", 1000, 4, "2030-01-31", 1000),
                    ("C004", "601", "1006-微量项目", 1000, 5, "2030-01-31", 1000),
                ],
            ),
        )
        types = {ct["name"]: ct for ct in self.catalog(out)["card_types"]}
        self.assertEqual(types["历史次卡-微量项目"]["items"][0]["unit_price"], "0.00")

    def test_limits_abort(self):
        for attr, limit, pattern in (
            ("MAX_ROWS_PER_SHEET", 2, "超过 2 行上限"),
            ("MAX_UPLOAD_BYTES", 1, "8 MiB 上限"),
        ):
            with self.subTest(attr=attr):
                with mock.patch.object(extract, attr, limit):
                    with self.assertRaisesRegex(RuntimeError, pattern):
                        self.extract_fixture()

    def test_mgj_reported_uses_allowlist_latest_and_business_summary(self):
        out, _, report = self.extract_fixture()
        reported = report["mgj_reported"]
        self.assertEqual(reported["ep_member_get_mem_count"], [{"value": 20}])
        self.assertEqual(
            set(reported["ep_report_shop_treat_surplus"][0]),
            {"套餐金总额", "普通项目总额", "普通项目次数", "赠送金总额", "赠送项目次数", "项目结余总额", "项目结余次数"},
        )
        self.assertEqual(
            reported["business_card_daily_summary"],
            {"summary_date": "2026-02-01", "ending_card_balance": "7070.10", "ending_gift_balance": "250.00"},
        )
        self.assertEqual(report["package_remaining_total"], "10")
        raw = (out / "extract-report.json").read_text(encoding="utf-8")
        for private in ("13800131234", "13900000000", "phone_like", "capture_id"):
            self.assertNotIn(private, raw)

    def test_make_fixture_refuses_existing_path_without_force(self):
        path = self.root / "fixture.sqlite"
        fixture.build_fixture(path)
        with self.assertRaisesRegex(FileExistsError, "--force"):
            fixture.build_fixture(path)
        self.assertTrue(path.exists())
        fixture.build_fixture(path, force=True)

        stderr = io.StringIO()
        with contextlib.redirect_stderr(stderr):
            self.assertEqual(main(["make-fixture", str(path)]), 1)
        self.assertIn("--force", stderr.getvalue())
        with contextlib.redirect_stdout(io.StringIO()):
            self.assertEqual(main(["make-fixture", str(path), "--force"]), 0)


def totals(customers=6, stored=6, principal="7070.10", bonus="250.00", packages=5):
    return {
        "customers": customers, "stored_value_cards": stored,
        "principal": principal, "bonus": bonus, "count_package_cards": packages,
    }


def zero_totals():
    return totals(customers=0, stored=0, principal="0.00", bonus="0.00", packages=0)


def subtract(left, right):
    return {
        "customers": left["customers"] - right["customers"],
        "stored_value_cards": left["stored_value_cards"] - right["stored_value_cards"],
        "principal": f"{Decimal(left['principal']) - Decimal(right['principal']):.2f}",
        "bonus": f"{Decimal(left['bonus']) - Decimal(right['bonus']):.2f}",
        "count_package_cards": left["count_package_cards"] - right["count_package_cards"],
    }


class BaseStubState:
    """共享的内存后端桩基类：统一 ID 生成、目录/基础配置 CRUD 与 /api/ops 分发。"""

    DEFAULT_ITEM_EXTRA = {}

    def __init__(self):
        self.next_id = 1
        self.items = []
        self.card_types = []
        self.categories = []
        self.positions = []
        self.levels = []
        self.roles = [
            {"id": "role-" + name, "name": name, "is_owner": name == "老板"}
            for name in ("老板", "店长", "发型师", "助理", "前台")
        ]
        self.staff = []
        self.requests = []

    def _id(self, prefix):
        value = f"{prefix}-{self.next_id}"
        self.next_id += 1
        return value

    def _by(self, rows, value, field="id"):
        return next((row for row in rows if row[field] == value), None)

    def _create_named(self, rows, payload, prefix, **extra):
        row = {"id": self._id(prefix), "name": payload["name"], "active": True, **extra}
        rows.append(row)
        return row

    def add_item(self, name, price="0.00", kind="service", discountable=True, **extra):
        item = {
            "id": self._id("item"), "name": name, "kind": kind, "price": price,
            "discountable": discountable, "labor_fee_amount": None, "labor_fee_percent": None,
            "duration_minutes": 0, "bookable": True, "active": True,
            "created_at": "2026-01-01T00:00:00Z", "positions": [],
            "level_prices": [], "member_prices": [], "category": None, **extra,
        }
        self.items.append(item)
        return item

    def add_card_type(self, name, kind, discount_percent=None, items=None, validity_kind="none"):
        card_type = {
            "id": self._id("type"), "name": name, "kind": kind, "validity_kind": validity_kind,
            "validity_date": None, "validity_days": None, "discount_percent": discount_percent,
            "active": True, "created_at": "2026-01-01T00:00:00Z", "items": items or [],
        }
        self.card_types.append(card_type)
        return card_type

    def staff_view(self, row):
        return row

    def handle(self, operation, payload):
        method = getattr(self, "op_" + operation, None)
        if method is None:
            raise KeyError(operation)
        return method(payload)

    def op_list_items(self, _):
        return {"items": self.items}

    def op_create_item(self, payload):
        return self.add_item(
            payload["name"], payload["price"], payload.get("kind", "service"),
            payload.get("discountable", True), **self.DEFAULT_ITEM_EXTRA,
        )

    def op_update_item(self, payload):
        # 像后端一样整行替换：payload 里没有的字段清空。
        item = self._by(self.items, payload["id"])
        category = self._by(self.categories, payload.get("category_id"))
        item.update({
            "name": payload["name"], "kind": payload["kind"], "price": payload["price"],
            "discountable": payload["discountable"],
            "labor_fee_amount": payload.get("labor_fee_amount"),
            "labor_fee_percent": payload.get("labor_fee_percent"),
            "duration_minutes": payload.get("duration_minutes", 0),
            "bookable": payload.get("bookable", False),
            "active": payload.get("active", False),
            "positions": [
                {"slot": idx, "position_id": p["position_id"], "required": p["required"], "share_percent": p.get("share_percent")}
                for idx, p in enumerate(payload.get("positions", []), start=1)
            ],
            "level_prices": payload.get("level_prices", []),
            "member_prices": payload.get("member_prices", []),
            "category": {"id": category["id"], "name": category["name"]} if category else None,
        })
        return item

    def op_list_card_types(self, _):
        return {"items": self.card_types}

    def op_create_card_type(self, payload):
        names = {item["id"]: item["name"] for item in self.items}
        items = [{**item, "item_name": names.get(item["item_id"], "")} for item in payload.get("items", [])]
        return self.add_card_type(
            payload["name"], payload["kind"], payload.get("discount_percent"), items,
            validity_kind=payload.get("validity_kind", "none"),
        )

    def op_list_item_categories(self, _):
        return {"items": self.categories}

    def op_create_item_category(self, payload):
        return self._create_named(self.categories, payload, "cat", performance_ratio=payload.get("performance_ratio", 100))

    def op_update_item_category(self, payload):
        category = self._by(self.categories, payload["id"])
        category.update({k: payload[k] for k in ("name", "performance_ratio", "active")})
        return category

    def op_list_positions(self, _):
        return {"items": self.positions}

    def op_create_position(self, payload):
        return self._create_named(self.positions, payload, "position")

    def op_list_levels(self, _):
        return {"items": self.levels}

    def op_create_level(self, payload):
        return self._create_named(self.levels, payload, "level")

    def op_list_roles(self, _):
        return {"roles": self.roles}

    def op_list_staff(self, _):
        return {"staff": [self.staff_view(row) for row in self.staff]}


def make_stub_handler(state):
    class Handler(BaseHTTPRequestHandler):
        def log_message(self, *args):
            return

        def reply(self, status, payload):
            data = json.dumps(payload, ensure_ascii=False).encode("utf-8")
            self.send_response(status)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(data)))
            self.end_headers()
            self.wfile.write(data)

        def do_POST(self):
            body = self.rfile.read(int(self.headers.get("Content-Length") or 0))
            state.requests.append({"path": self.path, "body": body, "authorization": self.headers.get("Authorization")})
            if self.path == "/api/auth/login":
                if json.loads(body) != {"account": "boss", "password": "pw"}:
                    return self.reply(401, {"detail": "账号或密码不正确"})
                return self.reply(200, {"token": "test-token"})
            if self.headers.get("Authorization") != "Bearer test-token":
                return self.reply(401, {"detail": "unauthenticated"})
            if self.path == "/api/import/preview":
                return self.reply(200, state.preview(body))
            if not self.path.startswith("/api/ops/"):
                return self.reply(404, {"detail": "not found"})
            operation = self.path[len("/api/ops/"):]
            payload = json.loads(body) if body else {}
            try:
                return self.reply(200, state.handle(operation, payload))
            except ApiError as error:
                return self.reply(error.status, {"detail": error.detail})
            except ValueError as error:
                return self.reply(409, {"detail": str(error)})
            except KeyError as error:
                return self.reply(404, {"detail": "unknown operation " + str(error)})

    return Handler


def start_stub_server(case, state):
    server = ThreadingHTTPServer(("127.0.0.1", 0), make_stub_handler(state))
    threading.Thread(target=server.serve_forever, daemon=True).start()
    case.addCleanup(server.server_close)
    case.addCleanup(server.shutdown)
    return f"http://127.0.0.1:{server.server_address[1]}"


class StubState(BaseStubState):
    def __init__(self):
        super().__init__()
        self.committed = False

    def preview(self, _):
        return self.detail()

    def op_commit_import(self, _):
        self.committed = True
        return self.detail()

    def op_get_import_batch(self, _):
        return self.detail()

    def detail(self):
        declared, file_totals = totals(), totals()
        written = totals() if self.committed else zero_totals()
        rows = [
            {"sheet": "顾客", "row_number": 2, "error": None, "name": "张三", "phone": "13800131234"},
            {"sheet": "储值卡", "row_number": 5, "error": "卡种未配置: 未知卡", "source_key": "K999", "name": "张三", "phone": "13800131234"},
            {"sheet": "储值卡", "row_number": 6, "error": "卡种未配置: 未知卡", "source_key": "K998", "name": "李四", "phone": "12345"},
            {"sheet": "次卡套餐", "row_number": 3, "error": "同一来源卡号的项目重复", "source_key": "P999", "name": "王五", "phone": "13700139999"},
        ]
        return {
            "id": "batch-1", "status": "committed" if self.committed else "previewed",
            "file_name": "import.xlsx", "declared": declared, "file": file_totals, "written": written,
            "differences": {"declared_minus_file": subtract(declared, file_totals), "declared_minus_written": subtract(declared, written)},
            "rows": rows,
        }


class ReplayStubState(BaseStubState):
    """回放测试用的内存后端：只实现 replay 会调用的操作。"""

    def __init__(self):
        super().__init__()
        self.settings = {"business_date": "2026-11-15"}
        self.import_detail = None
        self.import_committed = False
        self.import_row_error = None
        self.cards = {}
        self.card_discounts = {"储值卡A": Decimal("0.85")}
        self.orders = {}
        self.deals = []
        self.redemptions = {}
        self.open_order_calls = 0
        self.checkout_failures = {}
        self.malformed_add_order_index = None
        self.fail_operation = None
        self.initial_staff_report_rows = []
        self.staff_report_rows = []
        self.staff_report_calls = 0
        self.commission_entries = []

    def load_catalog(self, catalog):
        for item in catalog.get("items", []):
            self.add_item(item["name"], item["price"])

    def staff_view(self, row):
        level = self._by(self.levels, row["level"], "name")
        position = self._by(self.positions, row["position"], "name")
        return {
            "id": row["id"], "name": row["name"], "number": row["number"],
            "level": {"id": level["id"], "name": level["name"]} if level else None,
            "position": {"id": position["id"], "name": position["name"]} if position else None,
            "roles": [{"id": role, "name": role} for role in row["roles"]], "active": True,
        }

    def order_view(self, order):
        intended = sum((Decimal(item["price"]) for item in order["items"]), Decimal("0.00"))
        intended_text = format(intended.quantize(Decimal("0.01")), "f")
        return {**order, "receivable": intended_text, "net": order.get("net", intended_text), "discount": order.get("discount", "0.00")}

    def preview(self, body):
        sheets = parse_multipart_workbook(body)
        rows = [
            {"kind": "customer", "source_key": r[0], "entity_id": "customer-" + r[0], "error": self.import_row_error}
            for r in sheets["顾客"][1:]
        ]
        for row in sheets["储值卡"][1:]:
            entity = "card-" + row[0]
            self.cards[entity] = {"principal": Decimal(row[3]), "bonus": Decimal(row[4]), "card_type": row[2]}
            rows.append({"kind": "stored_value", "source_key": row[0], "entity_id": entity, "error": self.import_row_error})
        self.import_detail = {"id": "batch-replay", "status": "previewed", "rows": rows}
        return self.import_detail

    def detail(self):
        return {**self.import_detail, "status": "committed" if self.import_committed else "previewed"}

    def handle(self, operation, payload):
        if self.fail_operation and operation == self.fail_operation[0]:
            raise ApiError(self.fail_operation[1], self.fail_operation[2])
        if operation == "checkout_orders":
            order = self.orders[payload["orders"][0]["order_id"]]
            if order["index"] in self.checkout_failures:
                status = self.checkout_failures[order["index"]]
                raise ApiError(status, "测试冲突" if status == 409 else "测试 500")
        try:
            return super().handle(operation, payload)
        except KeyError:
            raise AssertionError("unknown operation " + operation)

    def op_create_staff(self, payload):
        row = {
            "id": self._id("staff"), "name": payload["name"], "number": payload["number"],
            "level": self._by(self.levels, payload["level_id"])["name"],
            "position": self._by(self.positions, payload["position_id"])["name"],
            "roles": payload["role_ids"],
        }
        self.staff.append(row)
        return self.staff_view(row)

    def op_update_staff(self, payload):
        row = self._by(self.staff, payload["staff_id"])
        row.update({
            "name": payload["name"],
            "level": self._by(self.levels, payload["level_id"])["name"],
            "position": self._by(self.positions, payload["position_id"])["name"],
        })
        return self.staff_view(row)

    def op_get_settings(self, _):
        return self.settings

    def op_change_setting(self, payload):
        self.settings[payload["key"]] = payload["value"]
        return {"key": payload["key"], "value": payload["value"]}

    def op_save_commission_scheme(self, payload):
        return {"effective_from": payload["effective_from"], "scheme": payload["scheme"]}

    def op_commit_import(self, _):
        self.import_committed = True
        return self.detail()

    def op_get_import_batch(self, _):
        return self.detail()

    def op_open_order(self, payload):
        self.open_order_calls += 1
        order_id = self._id("order")
        order = {
            "id": order_id, "index": self.open_order_calls,
            "customer_id": payload.get("customer_id") or self._id("guest"),
            "gender": payload["gender"], "designated": payload["designated"], "status": "open",
            "business_date": self.settings["business_date"], "backfill": False,
            "items": [], "payments": [], "groupbuy": [],
            "discount": "0.00", "net": "0.00", "receivable": "0.00",
        }
        self.orders[order_id] = order
        return self.order_view(order)

    def op_list_open_orders(self, _):
        return {"items": [order for order in self.orders.values() if order["status"] == "open"]}

    def op_add_order_item(self, payload):
        order = self.orders[payload["order_id"]]
        if self.malformed_add_order_index == order["index"]:
            return self.order_view(order)
        source = payload["item"]
        item = self._by(self.items, source["item_id"])
        staff = [
            {
                "slot": e["slot"],
                "position_id": (self.positions[0] if e["slot"] == 1 else self.positions[1])["id"],
                "required": e["slot"] == 1, "staff_id": e["staff_id"], "share_percent": None,
            }
            for e in source["staff"]
        ]
        order["items"].append({
            "id": self._id("line"), "item_id": item["id"], "item_name": item["name"],
            "price": item["price"], "price_source": "standard",
            "discountable": item.get("discountable", True), "positions": staff,
        })
        return self.order_view(order)

    def op_reprice_order_item(self, payload):
        order = self.orders[payload["order_id"]]
        line = self._by(order["items"], payload["order_item_id"])
        line.update({"price": payload["price"], "price_source": "manual", "reprice_reason": payload["reason"]})
        return self.order_view(order)

    def op_preview_checkout(self, payload):
        order = self.orders[payload["order_id"]]
        card = self.cards.get(payload.get("card_id"))
        rate = self.card_discounts.get(card["card_type"]) if card else None
        net, discount_total = Decimal("0.00"), Decimal("0.00")
        for item in order["items"]:
            price = Decimal(item["price"])
            discount = (
                (price * (Decimal("1") - rate)).quantize(Decimal("0.01"))
                if rate is not None and item.get("price_source") != "manual" and item.get("discountable", True)
                else Decimal("0.00")
            )
            item["discount"] = format(discount, "f")
            discount_total += discount
            net += price - discount
        order.update({"discount": format(discount_total, "f"), "net": format(net, "f")})
        return self.order_view(order)

    def op_checkout_orders(self, payload):
        order = self.orders[payload["orders"][0]["order_id"]]
        for entry in payload["orders"][0]["payments"]:
            if entry["method"] != "card":
                order["payments"].append({"method": entry["method"], "amount": entry["amount"], "card": None})
                continue
            card = self.cards[entry["card_id"]]
            amount = Decimal(entry["amount"])
            principal = min(amount, card["principal"])
            bonus = amount - principal
            if bonus > card["bonus"]:
                raise RuntimeError("卡余额不足")
            card["principal"] -= principal
            card["bonus"] -= bonus
            order["payments"].append({
                "method": "card", "amount": format(amount.quantize(Decimal("0.01")), "f"),
                "card": {
                    "card_id": entry["card_id"],
                    "principal": format(principal.quantize(Decimal("0.01")), "f"),
                    "bonus": format(bonus.quantize(Decimal("0.01")), "f"),
                },
            })
        for gb in order["groupbuy"]:
            order["payments"].append({"method": "groupbuy", "amount": gb["amount"], "card": None})
        order["status"] = "paid"
        return {"items": [self.order_view(order)]}

    def op_list_groupbuy_deals(self, _):
        return {"items": self.deals}

    def op_create_groupbuy_deal(self, payload):
        item = self._by(self.items, payload["item_id"])
        deal = {
            "id": self._id("deal"), "platform": payload["platform"], "name": payload["name"],
            "purchase_price": payload["purchase_price"], "item_id": item["id"],
            "item_name": item["name"], "store_price": item["price"], "active": True,
        }
        self.deals.append(deal)
        return deal

    def op_redeem_coupon(self, payload):
        redemption = {
            "id": self._id("redemption"), "platform": payload["platform"],
            "coupon_code": payload["coupon_code"], "key": payload["key"], "status": "redeemed",
        }
        self.redemptions[redemption["id"]] = redemption
        return redemption

    def op_link_coupon_order(self, payload):
        redemption = self.redemptions[payload["redemption_id"]]
        deal = self._by(self.deals, payload["deal_id"])
        order = self.orders[payload["order_id"]]
        order["groupbuy"].append({
            "redemption_id": redemption["id"], "deal_id": deal["id"], "deal_name": deal["name"],
            "platform": deal["platform"], "amount": deal["store_price"],
        })
        redemption["order_id"] = order["id"]
        return redemption

    def op_get_staff_report(self, _):
        self.staff_report_calls += 1
        rows = self.initial_staff_report_rows if self.staff_report_calls == 1 else self.staff_report_rows
        return {"rows": rows, "totals": {}}

    def op_list_commissions(self, payload):
        limit = int(payload.get("limit") or 50)
        before = payload.get("before_id")
        start = next((i + 1 for i, e in enumerate(self.commission_entries) if e["id"] == before), 0) if before else 0
        return {"entries": self.commission_entries[start : start + limit], "total": "0.00", "totals": []}


class ApiTests(unittest.TestCase):
    def setUp(self):
        self.tmp = TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.root = Path(self.tmp.name)

    def start_stub(self, state):
        return start_stub_server(self, state)

    def extract_fixture(self, **kwargs):
        db = self.root / "fixture.sqlite"
        fixture.build_fixture(db, **kwargs)
        out = self.root / "out"
        extract.run(db, out)
        return out

    def create_requests(self, state, operation):
        return [json.loads(r["body"]) for r in state.requests if r["path"] == "/api/ops/" + operation]

    def test_seed_creates_exact_payloads_and_is_idempotent(self):
        state = StubState()
        api = self.start_stub(state)
        out = self.extract_fixture()
        first = seed.run(api, "boss", "pw", out / "catalog.json")
        second = seed.run(api, "boss", "pw", out / "catalog.json")

        self.assertEqual(len(first["created"]), 12)
        self.assertEqual(second["created"], [])
        self.assertEqual(len(second["existing"]), 12)
        self.assertEqual(second["conflicts"], [])

        items = {p["name"]: p for p in self.create_requests(state, "create_item")}
        self.assertEqual(
            items["护理"],
            {
                "name": "护理", "kind": "service", "price": "88.00", "discountable": True,
                "labor_fee_amount": None, "labor_fee_percent": None, "positions": [], "level_prices": [],
            },
        )
        types = {p["name"]: p for p in self.create_requests(state, "create_card_type")}
        self.assertEqual(types["储值卡A"]["discount_percent"], "85.00")
        self.assertEqual(types["储值卡A"]["items"], [])
        self.assertEqual(types["历史次卡-洗吹-造型"]["kind"], "count")
        self.assertEqual(types["历史次卡-洗吹-造型"]["items"][0]["unit_price"], "75.00")
        self.assertEqual(types["历史次卡-洗吹-造型"]["items"][0]["paid_count"], 1)
        self.assertEqual(types["历史次卡-洗吹-造型"]["items"][0]["gift_count"], 0)

    def test_seed_records_conflicts_without_updating(self):
        state = StubState()
        state.add_item("洗吹-造型", price="999.00")
        state.add_card_type("储值卡A", kind="stored_value", discount_percent="50.00")
        api = self.start_stub(state)
        out = self.extract_fixture()
        summary = seed.run(api, "boss", "pw", out / "catalog.json")

        conflicts = {(item["kind"], item["name"]) for item in summary["conflicts"]}
        self.assertIn(("item", "洗吹-造型"), conflicts)
        self.assertIn(("card_type", "储值卡A"), conflicts)
        self.assertNotIn("洗吹-造型", {p["name"] for p in self.create_requests(state, "create_item")})
        self.assertNotIn("储值卡A", {p["name"] for p in self.create_requests(state, "create_card_type")})

    def test_load_commits_and_writes_report_without_pii(self):
        state = StubState()
        api = self.start_stub(state)
        out = self.extract_fixture()
        report, detail = load.run(api, "boss", "pw", out / "import.xlsx", out, commit=True)
        paths = [request["path"] for request in state.requests]

        self.assertEqual(detail["status"], "committed")
        self.assertEqual(paths.count("/api/ops/commit_import"), 1)
        self.assertEqual(paths.count("/api/ops/get_import_batch"), 2)
        for expected in (
            "声明 - 文件", "声明 - 实际写入", "| 本金合计 | 7070.10 | 7070.10 | 7070.10 |",
            "`卡种未配置: 未知卡`：2 行", "储值卡 第 5 行", "inactive_card", "ep_member_get_mem_count",
            "## 与美管加门店余额对比", "| 储值卡余额 | 7070.10 | 7070.10 | 0.00 |",
            "| 赠送金余额 | 250.00 | 250.00 | 0.00 |", "## 与美管加项目结余次数对比",
            "| 项目结余次数 | 10 | 10（普通项目次数=7，赠送项目次数=3） |",
        ):
            self.assertIn(expected, report)
        for private in ("张三", "李四", "王五", "13800131234", "13900000000", "phone_like", "capture_id", "12345", "13700139999", "K999"):
            self.assertNotIn(private, report)

    def test_load_preview_does_not_commit(self):
        state = StubState()
        api = self.start_stub(state)
        out = self.extract_fixture()
        _, detail = load.run(api, "boss", "pw", out / "import.xlsx", out)
        paths = [request["path"] for request in state.requests]
        self.assertEqual(detail["status"], "previewed")
        self.assertNotIn("/api/ops/commit_import", paths)
        self.assertEqual(paths.count("/api/ops/get_import_batch"), 1)

    def test_load_missing_mgj_sources_says_not_available(self):
        state = StubState()
        api = self.start_stub(state)
        out = self.extract_fixture(independent=False)
        report, _ = load.run(api, "boss", "pw", out / "import.xlsx", out)
        self.assertIn("## 与美管加门店余额对比\n\nnot available", report)
        self.assertIn("## 与美管加项目结余次数对比\n\nnot available", report)


PERF_INSERT_SQL = (
    'INSERT INTO ep_super_operation_report_search__t3 '
    '(is_latest_copy, "员工项目业绩流水·消费时间", "员工项目业绩流水·流水单号", '
    '"员工项目业绩流水·总业绩", "员工项目业绩流水·现金类业绩", '
    '"员工项目业绩流水·卡扣业绩", "员工项目业绩流水·员工姓名") '
    "VALUES (1,?,?,?,?,?,?)"
)


def make_perf_row(total, cash, card="0.00"):
    return {"total": Decimal(total), "cash": Decimal(cash), "card": Decimal(card)}


class ReplayTests(unittest.TestCase):
    def setUp(self):
        self.tmp = TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.root = Path(self.tmp.name)
        self._dir_seq = 0

    def start_stub(self, state):
        return start_stub_server(self, state)

    def new_client(self):
        state = ReplayStubState()
        client = Client(self.start_stub(state))
        client.login("boss", "pw")
        return state, client

    def new_env(self):
        self._dir_seq += 1
        sub = self.root / f"env-{self._dir_seq}"
        sub.mkdir()
        state = ReplayStubState()
        api = self.start_stub(state)
        return sub, self.fixture(sub, state), state, api

    def fixture(self, root, state):
        db = root / "fixture.sqlite"
        fixture.build_fixture(db)
        catalog_dir = root / "catalog"
        extract.run(db, catalog_dir)
        state.load_catalog(json.loads((catalog_dir / "catalog.json").read_text(encoding="utf-8")))
        return db

    def scheme_path(self):
        return Path(__file__).resolve().parent / "mgj" / "replay-scheme.example.json"

    def run_replay(self, db, api, out, scheme=None, **kwargs):
        return replay.run(db, "2026-09", api, "boss", "pw", scheme or self.scheme_path(), out, **kwargs)

    def requests_for(self, state, op):
        return [json.loads(r["body"]) for r in state.requests if r["path"] == "/api/ops/" + op]

    def insert_bill(self, db, bill_no, occurred_at, customer_kind, customer_id, gender, card_type, items, staff, designated, payments):
        conn = sqlite3.connect(db)
        try:
            fixture.insert_bills(
                conn,
                [{
                    "bill_no": bill_no, "occurred_at": occurred_at, "customer_kind": customer_kind,
                    "customer_id": customer_id, "gender": gender, "card_type": card_type,
                    "items": items, "staff": staff, "designated": designated, "payments": payments,
                }],
                first_index=99,
            )
            conn.commit()
        finally:
            conn.close()

    def build_result(
        self, month="2026-08", bills=(), records=(), source_perf=None, ours_perf=None,
        monthly_comm=None, ours_comm=None, staff_names=("测试员",), employee_skips=None,
        commission_invalid=0, item_total_invalid=0,
    ):
        return replay.build_result(
            month, "2026-11-15", list(bills), list(records),
            {"customers": {}, "cards": {}, "skipped": {}},
            {"imported": False, "batch_id": None, "error_rows": 0, "rerun_suspected": False, "rerun_reason": ""},
            source_perf or {"rows": {"测试员": make_perf_row("50.00", "50.00")}, "unreplayed": {}, "invalid_numbers": 0, "empty_staff": 0},
            {} if ours_perf is None else ours_perf,
            {} if monthly_comm is None else monthly_comm,
            {} if ours_comm is None else ours_comm,
            list(staff_names), {} if employee_skips is None else employee_skips,
            [], commission_invalid, item_total_invalid,
        )

    def replay_single_bill(self, bill_no, items_text, staff_text, staff_names, payment_amount):
        state, client = self.new_client()
        item = state.add_item("剪发", "70.00")
        state.positions = [{"id": "p1", "name": "大工", "active": True}, {"id": "p2", "name": "助理", "active": True}]
        staff = {name: {"id": "staff-" + name, "name": name} for name in staff_names}
        record = replay.replay_bill(
            client,
            {
                "bill_no": bill_no, "items": items_text, "staff": staff_text, "gender": "女",
                "designated": 0, "customer_kind": "散客", "customer_id": "", "card_type": "",
                "payments": [{"method": "现金", "amount": Decimal(payment_amount), "text": payment_amount.split(".")[0]}],
            },
            {"items_by_name": {"剪发": item}, "staff_by_name": staff, "customer_map": {}, "card_map": {}, "deals": {}},
        )
        return state, record

    def test_parse_items_and_staff_repeated_out_of_order(self):
        items = replay.parse_items("洗吹-造型 ¥30、洗吹-造型 ¥40、护理 ¥88")
        segments = replay.parse_staff("护理：张岩(指定)、李锦；洗吹-造型：浩宇；洗吹-造型：张岩、李锦")
        matched, mixed = replay.match_staff(items, segments)

        self.assertEqual([row["staff"] for row in matched], [["浩宇"], ["张岩", "李锦"], ["张岩", "李锦"]])
        self.assertEqual([row["amount"] for row in matched], [Decimal("30.00"), Decimal("40.00"), Decimal("88.00")])
        self.assertTrue(matched[2]["line_designated"])
        self.assertTrue(mixed)

        one, _ = replay.match_staff(replay.parse_items("剪发 ¥70"), replay.parse_staff("剪发：张岩"))
        self.assertEqual(one[0]["staff"], ["张岩"])

    def test_staff_notes_stripped_only_when_known(self):
        segments = replay.parse_staff("剪发：小周（已离职·推断）、小吴(已离职)、小郑（推断）(指定)、小钱（实习）、小孙（已离职·实习）")
        self.assertEqual(
            [(row["name"], row["departed"], row["designated"]) for row in segments[0]["staff"]],
            [("小周", True, False), ("小吴", True, False), ("小郑", False, True), ("小钱（实习）", False, False), ("小孙（已离职·实习）", False, False)],
        )
        matched, _ = replay.match_staff(replay.parse_items("剪发 ¥70"), replay.parse_staff("剪发：张岩、小周（已离职）"))
        self.assertEqual(matched[0]["staff"], ["张岩", "小周"])

    def test_backfill_staff_is_deterministic_and_avoids_label_numbers(self):
        digest = replay.hashlib.sha1("小周".encode("utf-8")).hexdigest()[:8]
        employees = [{"number": "8", "level": "首席", "name": "张岩"}, {"number": "LZ" + digest, "level": "首席", "name": "占位"}]
        bills = [{"staff": "剪发：张岩、小周（已离职·推断）"}, {"staff": "护理：小周、坏数据"}, {"staff": "没有冒号"}]
        rows = replay.backfill_staff(bills, employees)
        self.assertEqual([row["name"] for row in rows], ["坏数据", "小周"])
        numbers = [row["number"] for row in rows]
        self.assertEqual(len(set(numbers)), 2)
        self.assertNotIn("LZ" + digest, numbers)
        self.assertTrue(all(row["level"] == replay.BACKFILL_LEVEL for row in rows))
        self.assertEqual(rows, replay.backfill_staff(bills, employees))

    def test_departed_staff_not_in_labels_is_backfilled_and_bill_replays(self):
        root, db, state, api = self.new_env()
        before = self.run_replay(db, api, root / "before")
        self.assertNotIn("backfilled_staff", before)
        label_numbers = {row["number"] for row in state.staff}
        self.assertFalse(any(row["number"].startswith(replay.BACKFILL_NUMBER_PREFIX) for row in state.staff))

        root2, db2, state2, api2 = self.new_env()
        self.insert_bill(db2, "B090", "2026-09-20 10:00:00", "散客", "G090", "女", "", "护理 ¥50", "护理：李锦、小周（已离职·推断）", 0, [("现金", "50.00")])
        result = self.run_replay(db2, api2, root2 / "out")
        by_bill = {row["bill_no"]: row for row in result["bills"]}
        self.assertEqual(by_bill["B090"]["status"], "replayed")
        self.assertEqual([row["name"] for row in result["backfilled_staff"]], ["小周"])
        added = [row for row in state2.staff if row["name"] == "小周"]
        self.assertEqual(len(added), 1)
        self.assertTrue(added[0]["number"].startswith(replay.BACKFILL_NUMBER_PREFIX))
        self.assertNotIn(added[0]["number"], label_numbers)
        self.assertEqual(added[0]["level"], replay.BACKFILL_LEVEL)
        self.assertEqual(added[0]["position"], replay.MAIN_POSITION)
        report = (root2 / "out" / "replay-report.md").read_text(encoding="utf-8")
        self.assertIn("补建员工", report)
        self.assertIn("小周", report)
        # 没有离职员工时，其余员工和单据结果与补建无关：标签员工集合不变。
        self.assertEqual(sorted(r["name"] for r in state2.staff if r["name"] != "小周"), sorted(r["name"] for r in state.staff))
        old_by_bill = {r["bill_no"]: r for r in before["bills"]}
        self.assertEqual({k for k in by_bill if k != "B090"}, set(old_by_bill))
        for bill_no, row in by_bill.items():
            if bill_no != "B090":
                self.assertEqual((row["status"], row["reason"]), (old_by_bill[bill_no]["status"], old_by_bill[bill_no]["reason"]))

    def test_three_staff_and_four_rejected(self):
        three, _ = replay.match_staff(replay.parse_items("剪发 ¥70"), replay.parse_staff("剪发：张岩、李锦、浩宇"))
        self.assertEqual(three[0]["staff"], ["张岩", "李锦", "浩宇"])
        with self.assertRaisesRegex(replay.ReplayError, "too_many_staff"):
            replay.match_staff(replay.parse_items("剪发 ¥70"), replay.parse_staff("剪发：张岩、李锦、浩宇、小周"))

    def test_three_staff_line_replays_to_three_slots(self):
        state, record = self.replay_single_bill("B-THREE", "剪发 ¥70", "剪发：张岩、李锦、浩宇", ("张岩", "李锦", "浩宇"), "70.00")
        self.assertEqual(record["status"], "replayed")
        add = self.requests_for(state, "add_order_item")[0]
        self.assertEqual([entry["slot"] for entry in add["item"]["staff"]], [1, 2, 3])

    def test_payment_plan_merges_card_skips_zero_and_maps_groupbuy(self):
        rows = [
            {"method": m, "amount": Decimal(a), "text": a.split(".")[0]}
            for m, a in (("卡金", "90.00"), ("赠金", "20.00"), ("微信支付", "0.00"), ("点评支付", "80.00"), ("抖音团购", "88.00"), ("现金", "70.00"))
        ]
        plan = replay.payment_plan(rows)
        self.assertEqual((plan["card"]["amount"], plan["card"]["principal"], plan["card"]["bonus"]), (Decimal("110.00"), Decimal("90.00"), Decimal("20.00")))
        self.assertEqual(plan["methods"], [{"method": "cash", "amount": Decimal("70.00")}])
        self.assertEqual([(r["platform"], r["amount"]) for r in plan["groupbuy"]], [("meituan", Decimal("80.00")), ("douyin", Decimal("88.00"))])
        self.assertEqual(plan["total"], Decimal("348.00"))

    def test_payment_plan_merges_same_direct_method(self):
        plan = replay.payment_plan([
            {"method": "微信支付", "amount": Decimal("30.00"), "text": "30"},
            {"method": "微信支付", "amount": Decimal("40.00"), "text": "40"},
        ])
        self.assertEqual(plan["methods"], [{"method": "wechat", "amount": Decimal("70.00")}])

    def test_flag_accepts_numeric_one(self):
        for value in (1, 1.0, "1", "1.0", "1.00"):
            self.assertTrue(replay._flag(value))
        for value in (0, 0.0, "0", "0.0", None, ""):
            self.assertFalse(replay._flag(value))

    def test_coupon_identity_truncates_and_stays_unique(self):
        bill_no = "x" * 600
        code_one, key_one = replay.coupon_identity(bill_no, 1)
        code_two, key_two = replay.coupon_identity(bill_no, 2)
        self.assertLessEqual(len(code_one), 500)
        self.assertLessEqual(len(key_one), 200)
        self.assertNotEqual(code_one, code_two)
        self.assertNotEqual(key_one, key_two)
        self.assertEqual(replay.coupon_identity(bill_no, 1), (code_one, key_one))

    def test_opening_workbook_sums(self):
        db = self.root / "fixture.sqlite"
        fixture.build_fixture(db)
        conn = replay._readonly_connect(db)
        try:
            balances = replay.opening_balances(conn, "2026-09")
        finally:
            conn.close()

        self.assertEqual(balances["customers"], {"C001": "男"})
        self.assertEqual(balances["cards"][("C001", "储值卡A")], {"principal": Decimal("80.00"), "bonus": Decimal("30.00")})
        self.assertEqual(balances["cards"][("C001", "无折扣卡")], {"principal": Decimal("90.00"), "bonus": Decimal("50.00")})
        sheets, principal, bonus = replay.opening_workbook(balances)
        self.assertEqual((principal, bonus), (Decimal("170.00"), Decimal("80.00")))
        self.assertEqual(sheets[0][2], [["C001", "回放顾客C001", "", "男"]])
        self.assertEqual(sheets[1][2][0][0], "RC001-储值卡A")
        self.assertEqual(sheets[3][2][0], ["1", "2", "170.00", "80.00", "0"])

    def test_negative_opening_balance_is_skipped(self):
        root, db, _state, api = self.new_env()
        self.insert_bill(db, "B011", "2026-09-11 10:00:00", "会员", "C001", "男", "储值卡A", "护理 ¥1", "护理：张岩", 0, [("卡金", "-100.00")])
        result = self.run_replay(db, api, root / "out")
        by_bill = {row["bill_no"]: row for row in result["bills"]}
        self.assertEqual(by_bill["B010"]["reason"], "unknown_card")
        self.assertEqual(by_bill["B011"]["reason"], "invalid_payment_amount")
        self.assertEqual(result["opening"]["skipped"]["negative_opening_balance"], 1)
        self.assertIn("negative_opening_balance", (root / "out" / "replay-report.md").read_text(encoding="utf-8"))

    def test_money_invariants_run_after_replay_and_land_in_both_reports(self):
        root, db, _state, api = self.new_env()
        checked = []

        def fake_check(container):
            checked.append(container)
            return {
                "status": "ok", "total_violations": 1,
                "invariants": [{
                    "name": "card_principal_balance", "title": "卡本金余额 = 本金流水之和",
                    "checked": 3, "violations": 1, "examples": [{"ref": "card-1", "detail": "余额 1.00，流水合计 2.00"}],
                }],
            }

        with mock.patch.object(money_invariants, "check_container", fake_check):
            result = self.run_replay(db, api, root / "out", db_container="dev-db")
        report = (root / "out" / "replay-report.md").read_text(encoding="utf-8")
        payload = json.loads((root / "out" / "replay-result.json").read_text(encoding="utf-8"))
        plain = self.run_replay(db, api, root / "plain")
        self.assertEqual(checked, ["dev-db"])
        self.assertEqual(result["money_invariants"]["total_violations"], 1)
        self.assertEqual(payload["money_invariants"]["invariants"][0]["examples"][0]["ref"], "card-1")
        self.assertIn("## 钱的不变量", report)
        self.assertIn("`card-1`", report)
        self.assertNotIn("money_invariants", plain)

    def test_money_invariants_unavailable_does_not_fail_the_replay(self):
        root, db, _state, api = self.new_env()
        done = mock.Mock(returncode=1, stdout="", stderr="no such container")
        with mock.patch.object(money_invariants.subprocess, "run", return_value=done):
            result = self.run_replay(db, api, root / "out", db_container="gone")
        report = (root / "out" / "replay-report.md").read_text(encoding="utf-8")
        self.assertEqual(result["money_invariants"]["status"], "unavailable")
        self.assertGreater(result["bills_replayed"], 0)
        self.assertIn("巡检没有运行成功", report)

    def test_money_invariants_also_run_when_replay_aborts(self):
        root, db, state, api = self.new_env()
        state.fail_operation = ("change_setting", 409, "生效日期不能早于今天（2026-11-15）")
        calls = []
        with mock.patch.object(
            money_invariants, "check_container",
            lambda container: calls.append(container) or {"status": "ok", "total_violations": 0, "invariants": []},
        ):
            with self.assertRaisesRegex(RuntimeError, "生效日期"):
                self.run_replay(db, api, root / "out", db_container="dev-db")
        payload = json.loads((root / "out" / "replay-result.json").read_text(encoding="utf-8"))
        self.assertEqual(calls, ["dev-db"])
        self.assertEqual(payload["money_invariants"]["total_violations"], 0)

    def test_scheme_resolution_and_unknown_name_abort(self):
        scheme = json.loads(self.scheme_path().read_text(encoding="utf-8"))["commission"]
        staff = {"张岩": "staff-1", "李锦": "staff-2"}
        items, positions, categories = {"洗吹-造型": "item-1"}, {"大工": "position-1", "助理": "position-2"}, {"洗剪类": "category-1"}
        resolved = replay.resolve_scheme(scheme, staff, items, positions, categories)
        self.assertEqual(resolved["rules"][0]["cells"][0]["position_id"], "position-1")

        override_scheme = {
            "rules": scheme["rules"],
            "overrides": [
                {"source": "item", "staff_name": "张岩", "item_name": "洗吹-造型", "percent": "10.00"},
                {"source": "item", "position_name": "助理", "category_name": "洗剪类", "fixed_amount": "3.00"},
            ],
            "excluded_staff": ["李锦"],
        }
        resolved = replay.resolve_scheme(override_scheme, staff, items, positions, categories)
        self.assertEqual((resolved["overrides"][0]["staff_id"], resolved["overrides"][0]["item_id"]), ("staff-1", "item-1"))
        self.assertEqual((resolved["overrides"][1]["position_id"], resolved["overrides"][1]["category_id"]), ("position-2", "category-1"))
        self.assertEqual(resolved["excluded_staff"], ["staff-2"])

        for bad_scheme, pattern in (
            ({"rules": [{"source": "item", "base": "paid", "by_position": True, "cells": [{"position_name": "不存在", "percent": "10.00"}]}]}, "不存在的岗位"),
            ({"rules": scheme["rules"], "overrides": [{"source": "item", "position_name": "助理", "category_name": "不存在", "fixed_amount": "3.00"}]}, "不存在的类别：不存在"),
        ):
            with self.subTest(pattern=pattern):
                with self.assertRaisesRegex(RuntimeError, pattern):
                    replay.resolve_scheme(bad_scheme, staff, items, positions, categories)

    def test_duplicate_names_abort(self):
        state, client = self.new_client()
        state.positions = [{"id": "p1", "name": "大工", "active": True}, {"id": "p2", "name": "大工", "active": True}]
        with self.assertRaisesRegex(RuntimeError, "岗位名称重复：大工"):
            replay.setup_positions(client)

        state.items = []
        state.add_item("洗吹-造型", "120.00")
        state.add_item("洗吹-造型", "120.00")
        with self.assertRaisesRegex(RuntimeError, "项目名称重复：洗吹-造型"):
            replay.setup_items(client, {"大工": "p1", "助理": "p2"})

        state.staff = [
            {"id": "s1", "name": "张岩", "number": "1", "level": "首席", "position": "大工", "roles": []},
            {"id": "s2", "name": "张岩", "number": "2", "level": "首席", "position": "大工", "roles": []},
        ]
        state.levels = [{"id": "l1", "name": "首席", "active": True}]
        state.positions = [{"id": "p1", "name": "大工", "active": True}]
        with self.assertRaisesRegex(RuntimeError, "员工名称重复：张岩"):
            replay.setup_staff(client, [], {"首席": "l1"}, {"大工": "p1"})

    def test_category_name_resolves_existing_store_category(self):
        state, client = self.new_client()
        state.categories = [{"id": "category-existing", "name": "门店旧类别", "performance_ratio": 100, "active": True}]
        positions = {"大工": "p1", "助理": "p2"}
        _, by_name = replay.setup_categories(client, [], {}, positions)
        resolved = replay.resolve_scheme(
            {"rules": [], "overrides": [{"source": "item", "position_name": "助理", "category_name": "门店旧类别", "fixed_amount": "3.00"}]},
            {}, {}, positions, {name: cat["id"] for name, cat in by_name.items()},
        )
        self.assertEqual(resolved["overrides"][0]["category_id"], "category-existing")

    def test_item_setup_uses_three_slots(self):
        state, client = self.new_client()
        state.add_item("剪发", "88.00")
        positions = replay.setup_items(client, {"大工": "p1", "助理": "p2"})["剪发"]["positions"]
        self.assertEqual([row["position_id"] for row in positions], ["p1", "p2", "p2"])
        self.assertEqual([row["required"] for row in positions], [True, False, False])

    def test_categories_are_created_and_assigned_idempotently(self):
        state, client = self.new_client()
        hair = state.add_item("剪发", "88.00")
        hair.update({
            "labor_fee_amount": "5.00", "duration_minutes": 45, "bookable": False,
            "level_prices": [{"level_id": "level-1", "price": "99.00"}],
            "member_prices": [{"card_type_id": "card-1", "price": "79.00"}],
        })
        state.add_item("染发", "288.00")
        state.add_item("护理", "88.00")
        items = {item["name"]: item for item in state.items}
        categories = [{"name": "洗剪类", "performance_ratio": 90, "items": ["剪发", "染发"]}]
        positions = {"大工": "p1", "助理": "p2"}
        first, by_name = replay.setup_categories(client, categories, items, positions)
        self.assertEqual(by_name["洗剪类"]["performance_ratio"], 90)
        self.assertEqual((first["剪发"]["category"]["name"], first["染发"]["category"]["name"]), ("洗剪类", "洗剪类"))
        self.assertIsNone(first["护理"]["category"])
        self.assertEqual(len(self.requests_for(state, "create_item_category")), 1)
        updates = self.requests_for(state, "update_item")
        self.assertEqual({p["name"] for p in updates}, {"剪发", "染发"})
        for payload in updates:
            for field in ("price", "discountable", "labor_fee_amount", "duration_minutes", "bookable"):
                self.assertIn(field, payload)
            self.assertEqual(len(payload["positions"]), 3)
            self.assertEqual(payload["category_id"], by_name["洗剪类"]["id"])
        self.assertEqual(first["剪发"]["labor_fee_amount"], "5.00")
        self.assertEqual(first["剪发"]["duration_minutes"], 45)
        self.assertFalse(first["剪发"]["bookable"])
        self.assertEqual(first["剪发"]["level_prices"], [{"level_id": "level-1", "price": "99.00"}])
        self.assertEqual(first["剪发"]["member_prices"], [{"card_type_id": "card-1", "price": "79.00"}])
        self.assertEqual([row["position_id"] for row in first["剪发"]["positions"]], ["p1", "p2", "p2"])

        state.requests.clear()
        second, _ = replay.setup_categories(client, categories, first, positions)
        self.assertEqual(self.requests_for(state, "update_item"), [])
        self.assertEqual(self.requests_for(state, "create_item_category"), [])
        self.assertEqual(second["剪发"]["category"]["name"], "洗剪类")

    def test_category_setup_rejects_duplicate_and_unknown_items(self):
        state, client = self.new_client()
        items = {"剪发": state.add_item("剪发", "88.00")}
        positions = {"大工": "p1", "助理": "p2"}
        with self.assertRaisesRegex(RuntimeError, "类别项目重复：剪发"):
            replay.setup_categories(client, [{"name": "甲", "performance_ratio": 90, "items": ["剪发"]}, {"name": "乙", "performance_ratio": 90, "items": ["剪发"]}], items, positions)
        with self.assertRaisesRegex(RuntimeError, "类别引用了不存在的项目：不存在"):
            replay.setup_categories(client, [{"name": "甲", "performance_ratio": 90, "items": ["不存在"]}], items, positions)

    def test_category_setup_updates_ratio_and_reactivates(self):
        state, client = self.new_client()
        item = state.add_item("剪发", "88.00")
        state.categories = [{"id": "category-old", "name": "洗剪类", "performance_ratio": 80, "active": False}]
        positions = {"大工": "p1", "助理": "p2"}
        items, by_name = replay.setup_categories(client, [{"name": "洗剪类", "performance_ratio": 90, "items": ["剪发"]}], {"剪发": item}, positions)
        self.assertEqual(by_name["洗剪类"]["performance_ratio"], 90)
        self.assertTrue(by_name["洗剪类"]["active"])
        self.assertEqual(items["剪发"]["category"]["id"], "category-old")
        self.assertEqual(
            self.requests_for(state, "update_item_category"),
            [{"id": "category-old", "name": "洗剪类", "performance_ratio": 90, "active": True}],
        )
        state.requests.clear()
        replay.setup_categories(client, [{"name": "洗剪类", "performance_ratio": 90, "items": ["剪发"]}], items, positions)
        self.assertEqual(self.requests_for(state, "update_item_category"), [])

    def test_full_performance_split_is_passed_through(self):
        state, client = self.new_client()
        replay.apply_settings(client, {"performance_split": "full"}, "2026-11-15")
        self.assertEqual(
            self.requests_for(state, "change_setting"),
            [{"key": "performance_split", "value": "full", "effective_from": "2026-11-15"}],
        )

    def test_replay_blockers_abort_before_opening_orders(self):
        def bad_scheme(root, _state):
            scheme = json.loads(self.scheme_path().read_text(encoding="utf-8"))
            scheme["commission"]["rules"][0]["cells"][0]["position_name"] = "不存在"
            path = root / "scheme.json"
            path.write_text(json.dumps(scheme, ensure_ascii=False), encoding="utf-8")
            return path

        def fail_setting(_root, state):
            state.fail_operation = ("change_setting", 409, "生效日期不能早于今天（2026-11-15）")

        def rerun_guard(_root, state):
            state.initial_staff_report_rows = [
                {"staff": {"id": "staff-1", "name": "张岩"}, "item_performance": "1.00", "cash_performance": "1.00", "card_performance": "0.00"}
            ]

        def already_imported(_root, state):
            state.import_row_error = "已导入"

        cases = [
            ("unknown_scheme_name", bad_scheme, "不存在的岗位", "phase 1", "resolve_scheme", None, False),
            ("setup_api_error", fail_setting, "生效日期不能早于今天", "phase 1", "change_setting", "生效日期不能早于今天（2026-11-15）", True),
            ("rerun_guard", rerun_guard, "replay 需要刚 reset 的开发库", "phase 2", "rerun_guard", None, False),
            ("already_imported", already_imported, "replay 需要刚 reset 的开发库", "phase 2", "import_fresh_check", None, False),
        ]
        for label, configure, pattern, phase, op, detail, check_report in cases:
            with self.subTest(case=label):
                root, db, state, api = self.new_env()
                scheme = configure(root, state)
                with self.assertRaisesRegex(RuntimeError, pattern):
                    self.run_replay(db, api, root / "out", scheme=scheme)
                payload = json.loads((root / "out" / "replay-result.json").read_text(encoding="utf-8"))
                self.assertEqual((payload["blockers"][0]["phase"], payload["blockers"][0]["op"]), (phase, op))
                if detail is not None:
                    self.assertEqual(payload["blockers"][0]["detail"], detail)
                if check_report:
                    report = (root / "out" / "replay-report.md").read_text(encoding="utf-8")
                    self.assertIn("### 阻塞", report)
                    self.assertIn("phase 1", report)
                else:
                    self.assertNotIn("/api/ops/open_order", [r["path"] for r in state.requests])

    def test_card_discount_mismatch_skips_checkout(self):
        root, db, _state, api = self.new_env()
        self.insert_bill(db, "B011", "2026-09-11 10:00:00", "会员", "C001", "男", "储值卡A", "洗吹-造型 ¥120", "洗吹-造型：张岩", 0, [("卡金", "120.00")])
        self.insert_bill(db, "B012", "2026-09-12 10:00:00", "散客", "G012", "女", "", "护理 ¥50", "护理：李锦", 0, [("现金", "50.00")])
        result = self.run_replay(db, api, root / "out")
        failures = {row["bill_no"]: row for row in result["bills"] if row["status"] == "failed"}
        self.assertEqual(failures["B011"]["reason"], "card_discount_mismatch")
        self.assertIn("美管加 120.00 本系统 102.00 打折行 洗吹-造型", failures["B011"]["detail"])
        self.assertEqual({row["bill_no"]: row["status"] for row in result["bills"]}["B012"], "replayed")

    def test_replay_failure_isolation_and_report_without_pii(self):
        root, db, state, api = self.new_env()
        state.checkout_failures[2] = 409
        state.staff_report_rows = [
            {"staff": {"id": "staff-1", "name": "张岩"}, "item_performance": "0.10", "cash_performance": "0.00", "card_performance": "0.10"}
        ]
        state.commission_entries = [
            {"id": "commission-1", "source": "item", "staff": {"id": "staff-1", "name": "张岩"}, "amount": "0.10"}
        ]
        result = self.run_replay(db, api, root / "out")
        report = (root / "out" / "replay-report.md").read_text(encoding="utf-8")
        payload = json.loads((root / "out" / "replay-result.json").read_text(encoding="utf-8"))

        self.assertEqual((result["bills_total"], result["bills_selected"], result["bills_replayed"], result["bills_failed"]), (10, 10, 9, 1))
        self.assertEqual(result["failure_counts"]["api_409"]["examples"], ["B002"])
        self.assertEqual(payload["failures"][0]["detail"], "测试冲突")
        self.assertEqual(payload["bills"][1]["detail"], "测试冲突")
        self.assertEqual({row["bill_no"]: row["status"] for row in payload["bills"]}["B010"], "replayed")
        for expected in ("api_409", "B002", "223.90", "99.90", "| 合计 |"):
            self.assertIn(expected, report)
        self.assertEqual(payload["payments"]["totals"]["difference"], "0.00")
        zhang = next(row for row in payload["performance"] if row["staff"] == "张岩")
        self.assertEqual(zhang["diff_total"], "223.90")
        self.assertEqual(payload["performance_totals"]["diff_total"], "803.90")
        self.assertEqual(payload["commission_totals"]["difference"], "229.90")
        raw_payload = json.dumps(payload, ensure_ascii=False)
        for private in ("张三", "李四", "王五", "赵六", "顾客五", "顾客六", "合成顾客", "13800131234", "13900130000", "13600130000", "13700139999", "C001"):
            self.assertNotIn(private, report)
            self.assertNotIn(private, raw_payload)

    def test_per_bill_500_and_runtime_errors_are_isolated(self):
        root, db, state, api = self.new_env()
        state.malformed_add_order_index = 2
        state.checkout_failures[3] = 500
        result = self.run_replay(db, api, root / "out")
        by_bill = {row["bill_no"]: row for row in result["bills"]}
        self.assertEqual(by_bill["B002"]["reason"], "error_RuntimeError")
        self.assertEqual((by_bill["B003"]["reason"], by_bill["B003"]["detail"]), ("api_500", "测试 500"))
        self.assertEqual(by_bill["B004"]["status"], "replayed")

    def test_limit_excluded_bills_land_in_unreplayed(self):
        root, db, _state, api = self.new_env()
        execute(db, PERF_INSERT_SQL, ("2026-09-10", "B010", "1.00", "1.00", "0.00", ""))
        result = self.run_replay(db, api, root / "out", limit=5)
        self.assertEqual((result["bills_total"], result["bills_selected"]), (10, 5))
        replayed = {row["bill_no"] for row in result["bills"] if row["status"] == "replayed"}
        self.assertEqual(replayed, {"B001", "B002", "B003", "B004", "B005"})
        conn = replay._readonly_connect(db)
        try:
            source = replay._source_performance(conn, "2026-09", replayed)
        finally:
            conn.close()
        self.assertEqual(source["unreplayed"], {"张岩": Decimal("124.00"), "李锦": Decimal("164.00"), "浩宇": Decimal("168.00")})
        rows = {row["staff"]: row["mgj_month_total"] for row in result["performance"]}
        self.assertEqual(rows, {"张岩": "170.00", "李锦": "128.00", "浩宇": "120.00"})
        self.assertEqual(result["performance_empty_staff"], 1)
        self.assertTrue(any("本次只回放前 5 张单" in note for note in result["notes"]))

    def test_report_totals_and_differences_with_decimal(self):
        record = {
            "bill_no": "B1", "status": "replayed", "reason": None, "detail": "", "order_id": "order-1",
            "repriced_lines": 1, "mixed_designation": False, "gender_defaulted": False,
            "source_payments": [{"method": "现金", "amount": Decimal("0.30")}, {"method": "赠金", "amount": Decimal("0.20")}],
            "our_payments": [{"method": "cash", "amount": "0.10"}], "our_groupbuy": [],
        }
        result = self.build_result(
            month="2026-09", bills=[{}], records=[record],
            source_perf={"rows": {"张岩": make_perf_row("0.30", "0.30")}, "invalid_numbers": 1, "empty_staff": 0},
            ours_perf={"张岩": make_perf_row("0.10", "0.10")},
            monthly_comm={"张岩": {"item_commission": Decimal("0.30"), "card_sales_performance": Decimal("0.00"), "card_sales_commission": Decimal("0.00")}},
            ours_comm={"张岩": {"item": Decimal("0.10"), "consume": Decimal("0.00"), "labor": Decimal("0.00")}},
            staff_names=["张岩"], commission_invalid=1,
        )
        cash = next(row for row in result["payments"]["rows"] if row["method"] == "现金")
        self.assertEqual(cash["difference"], "0.20")
        self.assertEqual(
            (result["payments"]["totals"]["source_total"], result["payments"]["totals"]["ours_total"], result["payments"]["totals"]["difference"]),
            ("0.50", "0.10", "0.40"),
        )
        self.assertEqual((result["performance_totals"]["diff_total"], result["commission_totals"]["difference"]), ("0.20", "0.20"))
        self.assertEqual((result["performance_invalid_numbers"], result["commission_invalid_numbers"]), (1, 1))
        self.assertIn("| 合计 |", replay.render_report(result))

    def test_month_performance_uses_item_total_instead_of_per_row_total(self):
        db = self.root / "item_total.sqlite"
        fixture.build_fixture(db)
        execute(db, PERF_INSERT_SQL, ("2026-08-01", "B100", "50.00", "50.00", "0.00", "测试员"))
        execute_many(
            db,
            "INSERT INTO business_employee_commission_monthly "
            "(period_month, employee_label, item_total, item_commission, card_sales_performance, card_sales_commission, captured_at, source_record_id) VALUES (?,?,?,?,?,?,?,?)",
            [
                ("2026-08", "77 号 首席 [测试员]", "999.00", "99.00", "0.00", "0.00", "2026-08-01", "r1"),
                ("2026-08", "77 号 首席 [测试员]", "100.00", "10.00", "0.00", "0.00", "2026-08-31", "r2"),
            ],
        )
        conn = replay._readonly_connect(db)
        try:
            source = replay._source_performance(conn, "2026-08", {"B100"})
            employees = replay.monthly_employees(conn, "2026-08")
        finally:
            conn.close()
        self.assertEqual((source["rows"]["测试员"]["total"], source["unreplayed"]), (Decimal("50.00"), {}))
        self.assertEqual(employees["commission"]["测试员"]["item_total"], Decimal("100.00"))
        result = self.build_result(source_perf=source, ours_perf={"测试员": make_perf_row("100.00", "50.00", "50.00")}, monthly_comm=employees["commission"])
        row = next(item for item in result["performance"] if item["staff"] == "测试员")
        self.assertEqual((row["mgj_total"], row["mgj_month_total"], row["diff_month_total"], row["diff_total"]), ("50.00", "100.00", "0.00", "-50.00"))
        self.assertTrue(result["performance_month_available"])
        self.assertEqual((result["performance_totals"]["mgj_month_total"], result["performance_totals"]["diff_month_total"]), ("100.00", "0.00"))
        report = replay.render_report(result)
        for expected in (
            "美管加月度总业绩（扣未回放）", "逐行流水总业绩（参考）",
            "business_employee_commission_monthly.item_total（整月，不去重）", "逐行流水来源 ep_super_operation_report_search__t3",
        ):
            self.assertIn(expected, report)
        self.assertNotIn("美管加业绩来源是 ep_super_operation_report_search__t3", report)

    def test_month_performance_subtracts_unreplayed_bills(self):
        db = self.root / "unreplayed.sqlite"
        fixture.build_fixture(db)
        execute_many(
            db, PERF_INSERT_SQL,
            [("2026-08-01", "B100", "50.00", "50.00", "0.00", "测试员"), ("2026-08-02", "B101", "30.00", "30.00", "0.00", "测试员")],
        )
        execute(
            db,
            "INSERT INTO business_employee_commission_monthly (period_month, employee_label, item_total, item_commission, card_sales_performance, card_sales_commission) "
            "VALUES ('2026-08', '77 号 首席 [测试员]', '100.00', '10.00', '0.00', '0.00')",
        )
        conn = replay._readonly_connect(db)
        try:
            source = replay._source_performance(conn, "2026-08", {"B100"})
            employees = replay.monthly_employees(conn, "2026-08")
        finally:
            conn.close()
        self.assertEqual((source["rows"]["测试员"]["total"], source["unreplayed"]["测试员"]), (Decimal("50.00"), Decimal("30.00")))
        result = self.build_result(source_perf=source, ours_perf={"测试员": make_perf_row("50.00", "50.00")}, monthly_comm=employees["commission"])
        row = next(item for item in result["performance"] if item["staff"] == "测试员")
        self.assertEqual((row["mgj_month_total"], row["diff_month_total"]), ("70.00", "20.00"))
        self.assertEqual((result["performance_totals"]["mgj_month_total"], result["performance_totals"]["diff_month_total"]), ("70.00", "20.00"))
        self.assertEqual((result["commission"][0]["mgj_ratio"], result["commission_totals"]["mgj_ratio"]), ("10.00%", "10.00%"))

    def test_missing_or_null_item_total_falls_back_to_per_row(self):
        cases = [
            (
                "missing_column",
                "CREATE TABLE business_employee_commission_monthly (period_month TEXT, employee_label TEXT, item_commission TEXT, card_sales_performance TEXT, card_sales_commission TEXT, captured_at TEXT, source_record_id TEXT)",
                "INSERT INTO business_employee_commission_monthly VALUES ('2026-08', '77 号 首席 [测试员]', '10.00', '0.00', '0.00', '2026-08-31', 'r1')",
            ),
            (
                "null_value",
                "CREATE TABLE business_employee_commission_monthly (period_month TEXT, employee_label TEXT, item_total TEXT, item_commission TEXT, card_sales_performance TEXT, card_sales_commission TEXT, captured_at TEXT, source_record_id TEXT)",
                "INSERT INTO business_employee_commission_monthly VALUES ('2026-08', '77 号 首席 [测试员]', NULL, '10.00', '0.00', '0.00', '2026-08-31', 'r1')",
            ),
        ]
        for label, create_sql, insert_sql in cases:
            with self.subTest(case=label):
                db = self.root / f"monthly-{label}.sqlite"
                conn = sqlite3.connect(db)
                try:
                    conn.execute(create_sql)
                    conn.execute(insert_sql)
                    conn.commit()
                    employees = replay.monthly_employees(conn, "2026-08")
                finally:
                    conn.close()
                self.assertNotIn("item_total", employees["commission"]["测试员"])
                self.assertEqual((employees["invalid_numbers"], employees["item_total_invalid_numbers"]), (0, 0))
                result = self.build_result(
                    ours_perf={"测试员": make_perf_row("100.00", "50.00", "50.00")},
                    monthly_comm=employees["commission"],
                    commission_invalid=employees["invalid_numbers"],
                    item_total_invalid=employees["item_total_invalid_numbers"],
                )
                row = next(item for item in result["performance"] if item["staff"] == "测试员")
                self.assertIsNone(row["mgj_month_total"])
                self.assertIsNone(row["diff_month_total"])
                self.assertFalse(result["performance_month_available"])
                self.assertEqual(result["performance_item_total_invalid_numbers"], 0)
                self.assertIsNone(result["performance_totals"]["mgj_month_total"])
                self.assertIsNone(result["performance_totals"]["diff_month_total"])
                self.assertEqual((result["commission"][0]["mgj_ratio"], result["commission_totals"]["mgj_ratio"]), ("20.00%", "20.00%"))
                report = replay.render_report(result)
                self.assertIn("美管加月度汇总不可用，业绩只按逐行流水对照", report)
                self.assertNotIn("美管加月度业绩对照使用", report)

    def test_unreplayed_name_without_monthly_staff_is_surfaced(self):
        result = self.build_result(
            source_perf={"rows": {"测试员": make_perf_row("50.00", "50.00")}, "unreplayed": {"外部员工": Decimal("30.00")}, "invalid_numbers": 0, "empty_staff": 0},
            ours_perf={"测试员": make_perf_row("50.00", "50.00")},
            monthly_comm={"测试员": {"item_total": Decimal("100.00"), "item_commission": Decimal("10.00"), "card_sales_performance": Decimal("0.00"), "card_sales_commission": Decimal("0.00")}},
        )
        self.assertEqual(result["performance_unmatched_unreplayed"], {"names": 1, "total": "30.00"})
        self.assertEqual(result["performance"][0]["mgj_month_total"], "100.00")
        self.assertIn("未回放单中有 1 个员工名对不上月度员工，合计 ¥30.00 未扣除", replay.render_report(result))

    def test_commission_ratio_uses_month_item_total(self):
        result = self.build_result(
            ours_perf={"测试员": make_perf_row("100.00", "50.00", "50.00")},
            monthly_comm={"测试员": {"item_total": Decimal("100.00"), "item_commission": Decimal("10.00"), "card_sales_performance": Decimal("0.00"), "card_sales_commission": Decimal("0.00")}},
            ours_comm={"测试员": {"item": Decimal("5.00"), "consume": Decimal("0.00"), "labor": Decimal("0.00")}},
        )
        self.assertEqual((result["commission"][0]["mgj_ratio"], result["commission_totals"]["mgj_ratio"]), ("10.00%", "10.00%"))
        self.assertEqual(result["performance"][0]["mgj_month_total"], "100.00")

    def test_commission_pagination_over_200(self):
        state, client = self.new_client()
        state.commission_entries = [
            {"id": f"commission-{index}", "source": "item", "staff": {"id": "staff-1", "name": "张岩"}, "amount": "1.00"}
            for index in range(205)
        ]
        self.assertEqual(len(replay._all_commissions(client, "2026-11-15")), 205)
        self.assertEqual([r["path"] for r in state.requests].count("/api/ops/list_commissions"), 2)

    def test_invalid_source_number_counts(self):
        db = self.root / "invalid_nums.sqlite"
        fixture.build_fixture(db)
        execute(db, PERF_INSERT_SQL, ("2026-09-01", "B001", "", "bad", "1.00", "张岩"))
        execute(
            db,
            "INSERT INTO business_employee_commission_monthly (period_month, employee_label, item_total, item_commission, card_sales_performance, card_sales_commission) "
            "VALUES ('2026-09', '99 号 首席 [测试员]', 'bad', '', '', 'bad')",
        )
        conn = replay._readonly_connect(db)
        try:
            performance = replay._source_performance(conn, "2026-09", {"B001"})
            employees = replay.monthly_employees(conn, "2026-09")
        finally:
            conn.close()
        self.assertEqual((performance["invalid_numbers"], employees["invalid_numbers"], employees["item_total_invalid_numbers"]), (2, 3, 1))
        self.assertEqual(employees["commission"]["测试员"]["item_total"], Decimal("0.00"))
        result = self.build_result(
            month="2026-09", source_perf=performance, monthly_comm=employees["commission"],
            staff_names=[row["name"] for row in employees["staff"]], employee_skips=employees["skipped"],
            commission_invalid=employees["invalid_numbers"], item_total_invalid=employees["item_total_invalid_numbers"],
        )
        self.assertEqual((result["commission_invalid_numbers"], result["performance_item_total_invalid_numbers"]), (3, 1))
        report = replay.render_report(result)
        for expected in ("美管加月度业绩数字为空或无法解析：1 个，按 0 计。", "美管加提成/卡销售数字为空或无法解析：3 个，按 0 计。", "员工姓名为空（含未回放单）"):
            self.assertIn(expected, report)

    def test_report_difference_uses_decimal(self):
        diff = replay._diff(Decimal("0.30"), Decimal("0.10"))
        self.assertEqual(diff, Decimal("0.20"))
        self.assertEqual(replay.money.money(diff), "0.20")

REAL_NAMES = ("张岩", "李锦", "浩宇")


class FakeReconClient:
    """工资对账测试用的假客户端：记录 lock/get_payroll 调用，返回写死的工资表。"""

    calls = None
    lock_error = None
    lines = {}

    def __init__(self, api):
        self.api = api

    def login(self, account, password):
        return {"token": "t"}

    def op(self, name, payload=None):
        month = payload["month"]
        if name == "lock_payroll_month":
            self.calls.append(("lock", month))
            if self.lock_error is not None:
                raise self.lock_error
            return {}
        self.calls.append(("payroll", month))
        return {"lines": self.lines[month]}


def payroll_line(name, item, consume="0.00", labor="0.00", sale="0.00"):
    return {
        "staff": {"id": "id-" + name, "name": name},
        "item_commission": item,
        "consume_commission": consume,
        "labor_commission": labor,
        "sale_commission": sale,
    }


def recon_line(item, amount, staff, list_price):
    return {"item": item, "amount": amount, "staff": staff, "list_price": list_price}


def recon_record(bill_no, status, lines, reason=None, source=(), ours=()):
    return {
        "bill_no": bill_no,
        "status": status,
        "reason": reason,
        "lines": lines,
        "source_payments": [
            {"method": method, "amount": Decimal(amount)} for method, amount in source
        ],
        "our_payments": [
            {"method": "card", "card": {"principal": principal, "bonus": bonus}}
            for principal, bonus in ours
        ],
    }


class PayrollReconTests(unittest.TestCase):
    def setUp(self):
        self.tmp = TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.root = Path(self.tmp.name)
        self._run_seq = 0
        self.calls = []
        self.containers = []
        FakeReconClient.calls = self.calls
        FakeReconClient.lock_error = None
        FakeReconClient.lines = {
            "2026-11": [
                payroll_line("张岩", "60.00", "10.00", "5.00", "999.00"),
                payroll_line("李锦", "50.00"),
                payroll_line("浩宇", "20.00"),
            ],
        }
        self.replay_failure = {}
        self.records = {
            "2026-09": [
                recon_record("B-1", "replayed", [recon_line("洗吹", "80.00", ["浩宇"], "100.00")]),
                recon_record("B-2", "failed", [recon_line("护理", "60.00", ["浩宇"], "70.00")], reason="card_discount_mismatch"),
                recon_record("B-3", "failed", [recon_line("剪发", "30.00", ["浩宇"], None)], reason="api_500"),
                recon_record(
                    "B-4", "replayed", [recon_line("烫发", "70.00", ["浩宇", "李锦"], "70.00")],
                    source=[("卡金", "60.00"), ("赠金", "10.00")], ours=[("70.00", "0.00")],
                ),
                recon_record("B-5", "failed", [], reason="missing_items"),
                recon_record("B-6", "replayed", [recon_line("剪发", "40.00", ["张岩"], "40.00")]),
            ],
            "2026-10": [],
        }

    def archive(self, root):
        db = root / "fixture.sqlite"
        fixture.build_fixture(db)
        execute_many(
            db,
            "INSERT INTO business_employee_commission_monthly "
            "(period_month, employee_label, item_total, item_commission, card_sales_performance, card_sales_commission) VALUES (?,?,?,?,?,?)",
            [
                ("2026-10", "8 号 首席 [张岩]", "300.00", "120.00", "0", "0"),
                ("2026-10", "21 号 助理 [李锦]", "300.00", "50.00", "0", "0"),
                ("2026-10", "9 号 总监 [浩宇]", "300.00", "80.00", "0", "0"),
            ],
        )
        return db

    def fake_replay(self, db_path, month, api, account, password, scheme, out, records_out=None, db_container=None):
        self.calls.append(("replay", month))
        self.containers.append(db_container)
        if month in self.replay_failure:
            failure = self.replay_failure[month]
            raise failure if isinstance(failure, Exception) else RuntimeError(failure)
        records_out.extend(self.records[month])
        result = {
            "business_date": "2026-11-15", "bills_total": 6, "bills_replayed": 3, "bills_failed": 3,
            "failure_counts": {
                "api_500": {"count": 1, "examples": ["B-3"]},
                "card_discount_mismatch": {"count": 1, "examples": ["B-2"]},
                "missing_items": {"count": 1, "examples": ["B-5"]},
            },
        }
        if db_container is not None:
            result["money_invariants"] = {
                "status": "ok", "total_violations": 2,
                "invariants": [
                    {"name": "card_principal_balance", "title": "t", "checked": 4, "violations": 2, "examples": [{"ref": "card-secret-id", "detail": "d"}]},
                    {"name": "debt_not_overpaid", "title": "t", "checked": 4, "violations": 0, "examples": []},
                ],
            }
        return result

    def run_recon(self, months=("2026-09", "2026-10"), **options):
        self._run_seq += 1
        root = self.root / f"run-{self._run_seq}"
        root.mkdir()
        db = self.archive(root)
        out = root / "out"

        def fake_subprocess(command, **kwargs):
            self.calls.append(("reset", tuple(command)))
            return mock.Mock(returncode=0)

        def fake_seed(api, account, password, catalog):
            self.calls.append(("seed", str(catalog)))
            return {}

        with mock.patch.object(payroll_recon.subprocess, "run", fake_subprocess), \
                mock.patch.object(seed, "run", fake_seed), \
                mock.patch.object(replay, "run", self.fake_replay), \
                mock.patch.object(payroll_recon, "Client", FakeReconClient):
            FakeReconClient.lines.setdefault("2026-11", [])
            result = payroll_recon.run(
                db, list(months), "http://api", "boss", "pw",
                root / "scheme.json", out, root / "catalog.json", "scripts/dev.sh reset", **options,
            )
        return result, out

    def read_outputs(self, out):
        return (out / "payroll-recon.json").read_text(encoding="utf-8") + (out / "payroll-recon.md").read_text(encoding="utf-8")

    def run_recon_cli(self, months, *extra):
        stderr = io.StringIO()
        with contextlib.redirect_stderr(stderr):
            code = main([
                "payroll-recon", "--db", "x.sqlite", "--months", months,
                "--api", "http://api", "--account", "boss", "--password", "pw",
                "--scheme", "s.json", "--catalog", "c.json", "--reset-cmd", "true",
                "--out", str(self.root / "cli-out"), *extra,
            ])
        return code, stderr.getvalue()

    def test_money_invariant_summary_per_month_without_examples(self):
        result, out = self.run_recon(months=("2026-09",), db_container="dev-db")
        report = (out / "payroll-recon.md").read_text(encoding="utf-8")
        raw = (out / "payroll-recon.json").read_text(encoding="utf-8")
        self.assertEqual(self.containers, ["dev-db"])
        self.assertEqual(result["months"][0]["money_invariants"]["violations"]["card_principal_balance"], 2)
        self.assertIn("钱的不变量：违反 2 项（card_principal_balance 2）", report)
        self.assertNotIn("card-secret-id", report + raw)

    def test_money_invariants_off_by_default(self):
        result, out = self.run_recon(months=("2026-09",))
        report = (out / "payroll-recon.md").read_text(encoding="utf-8")
        self.assertEqual(self.containers, [None])
        self.assertNotIn("money_invariants", result["months"][0])
        self.assertNotIn("钱的不变量", report)

    def test_parse_months(self):
        self.assertEqual(payroll_recon.parse_months("2025-11..2026-02"), ["2025-11", "2025-12", "2026-01", "2026-02"])
        self.assertEqual(payroll_recon.parse_months("2026-09"), ["2026-09"])
        with self.assertRaisesRegex(ValueError, "起始月晚于结束月"):
            payroll_recon.parse_months("2026-09..2026-08")
        with self.assertRaisesRegex(ValueError, "YYYY-MM"):
            payroll_recon.parse_months("2026-13")

    def test_each_month_resets_seeds_replays_and_locks_once_in_order(self):
        _result, out = self.run_recon()
        catalog = str(out.parent / "catalog.json")
        reset = ("reset", ("scripts/dev.sh", "reset"))
        self.assertEqual(
            self.calls,
            [
                reset, ("seed", catalog), ("replay", "2026-09"), ("lock", "2026-11"), ("payroll", "2026-11"),
                reset, ("seed", catalog), ("replay", "2026-10"), ("lock", "2026-11"), ("payroll", "2026-11"),
            ],
        )

    def test_lock_rejection_is_recorded_and_payroll_still_read(self):
        FakeReconClient.lock_error = ApiError(409, "2026-11 还没结束，不能锁定")
        result, out = self.run_recon(months=("2026-09",))
        report = (out / "payroll-recon.md").read_text(encoding="utf-8")
        self.assertEqual(self.calls[-2:], [("lock", "2026-11"), ("payroll", "2026-11")])
        self.assertEqual(result["months"][0]["lock"], {"status": "not_locked", "detail": "2026-11 还没结束，不能锁定"})
        self.assertIn("未能锁定", report)

    def test_difference_table_and_threshold_sources(self):
        result, _out = self.run_recon(threshold="50")
        september, october = result["months"]
        rows = {row["employee"]: row for row in september["rows"]}
        self.assertEqual(
            {name: (row["mgj"], row["ours"], row["difference"], row["over_threshold"]) for name, row in rows.items()},
            {
                "员工01": ("100.00", "75.00", "25.00", False),
                "员工02": ("80.00", "20.00", "60.00", True),
                "员工03": ("50.00", "50.00", "0.00", False),
            },
        )
        self.assertEqual(september["totals"], {"mgj": "230.00", "ours": "145.00", "difference": "85.00"})
        self.assertEqual((rows["员工01"]["sources"], rows["员工03"]["sources"]), ([], []))
        self.assertEqual(
            rows["员工02"]["sources"],
            [
                {"category": "支付方式比例", "bills": 1, "involved": "35.00"},
                {"category": "卡折扣", "bills": 1, "involved": "60.00"},
                {"category": "多人分业绩", "bills": 1, "involved": "35.00"},
                {"category": "手工改价", "bills": 1, "involved": "80.00", "price_delta": "-20.00"},
                {"category": "未能归类", "bills": 1, "involved": "30.00"},
            ],
        )
        self.assertEqual(september["unattributed_bills"], 1)
        self.assertEqual(
            [(row["employee"], row["difference"], row["over_threshold"]) for row in october["rows"]],
            [("员工01", "45.00", False), ("员工02", "60.00", True), ("员工03", "0.00", False)],
        )
        # 无可归属单据的超阈值单元格写“未能归类”，不编造来源
        self.assertEqual((october["rows"][1]["sources"][0]["category"], october["rows"][1]["sources"][0]["bills"]), ("未能归类", 0))
        compared = result["summary"]["compared"]
        self.assertEqual((compared["cells"], compared["over_threshold"], compared["within_threshold"]), (6, 2, 4))

    def test_threshold_boundary_is_strictly_greater(self):
        result, _out = self.run_recon(months=("2026-09",), threshold="60.00")
        self.assertEqual([row["over_threshold"] for row in result["months"][0]["rows"]], [False, False, False])

    def test_reports_only_contain_masked_names(self):
        self.replay_failure["2026-10"] = "phase 2 read_archive：unknown_staff 浩宇 李锦"
        result, out = self.run_recon()
        text = self.read_outputs(out)
        for name in REAL_NAMES:
            self.assertNotIn(name, text)
        self.assertIn("员工01", text)
        self.assertEqual(result["months"][1]["status"], "failed")
        self.assertEqual(result["summary"]["failed_months"], ["2026-10"])

    def test_staff_without_mgj_commission_listed_apart_and_masked(self):
        FakeReconClient.lines["2026-11"] = [
            payroll_line("张岩", "60.00"), payroll_line("李锦", "50.00"),
            payroll_line("浩宇", "20.00"), payroll_line("小周", "33.00"),
        ]
        result, out = self.run_recon(months=("2026-10",))
        report = (out / "payroll-recon.md").read_text(encoding="utf-8")
        text = self.read_outputs(out)
        entry = result["months"][0]
        self.assertEqual((len(entry["rows"]), len(entry["no_mgj_rows"])), (3, 1))
        self.assertEqual((entry["no_mgj_rows"][0]["ours"], entry["totals"]["ours"]), ("33.00", "130.00"))
        self.assertEqual((result["summary"]["compared"]["cells"], result["staff_count"]), (3, 4))
        self.assertIn("## 美管加没有提成记录", report)
        self.assertNotIn("小周", text)
        listed = entry["no_mgj_rows"][0]["employee"]
        self.assertNotIn(listed, [row["employee"] for row in entry["rows"]])
        self.assertIn(listed, report)

    def test_rule_change_month_is_listed_apart_and_not_counted(self):
        result, out = self.run_recon(rule_change_months={"2026-10"})
        report = (out / "payroll-recon.md").read_text(encoding="utf-8")
        compared, rule = result["summary"]["compared"], result["summary"]["rule_change"]
        self.assertEqual((compared["months"], compared["cells"], compared["over_threshold"]), (1, 3, 1))
        self.assertEqual((rule["months"], rule["cells"], rule["over_threshold"]), (1, 3, 1))
        self.assertTrue(result["months"][1]["rule_change"])
        section = report.index("## 规则变化月份")
        self.assertLess(report.index("### 2026-09"), section)
        self.assertGreater(report.index("### 2026-10"), section)

    def test_reset_failure_aborts_with_log(self):
        with self.assertRaisesRegex(RuntimeError, "重置命令失败，退出码 3"):
            payroll_recon._reset(["python3", "-c", "import sys; print('boom'); sys.exit(3)"], self.root, "2026-09")
        self.assertIn("boom", (self.root / "logs" / "reset-2026-09.log").read_text(encoding="utf-8"))

    def test_failure_text_masks_names_known_only_from_other_months(self):
        # 周工资 不在提成表里，只出现在 2026-10 的工资表；2026-09 的失败文本里提到了他
        FakeReconClient.lines["2026-11"] = FakeReconClient.lines["2026-11"] + [payroll_line("周工资", "1.00")]
        self.replay_failure["2026-09"] = "unknown_staff 周工资 打不开"
        result, out = self.run_recon()
        self.assertNotIn("周工资", self.read_outputs(out))
        self.assertEqual([m["status"] for m in result["months"]], ["failed", "ok"])

    def test_name_across_truncation_point_is_masked_before_cutting(self):
        self.replay_failure["2026-09"] = "x" * 195 + "浩宇" + "y" * 50
        result, out = self.run_recon()
        self.assertNotIn("浩", self.read_outputs(out))
        self.assertLessEqual(len(result["months"][0]["detail"]), 220)

    def test_lock_error_name_and_phone_are_masked(self):
        FakeReconClient.lock_error = ApiError(409, "请先锁定 浩宇 手机 138-1234-5678 或 13912345678")
        self.replay_failure["2026-10"] = "失败 15012345678 李锦"
        _result, out = self.run_recon()
        text = self.read_outputs(out)
        for leaked in ("浩宇", "李锦", "5678", "138-1234", "13912345678", "15012345678"):
            self.assertNotIn(leaked, text)
        self.assertIn("手机号**", text)

    def test_unexpected_exception_in_one_month_keeps_other_months(self):
        self.replay_failure["2026-09"] = KeyError("oops 张岩")
        result, out = self.run_recon()
        self.assertEqual([m["status"] for m in result["months"]], ["failed", "ok"])
        self.assertIn("KeyError", result["months"][0]["detail"])
        self.assertEqual(len(result["months"][1]["rows"]), 3)
        self.assertNotIn("张岩", self.read_outputs(out))
        self.assertEqual(result["summary"]["failed_months"], ["2026-09"])

    def test_duplicate_payroll_names_fail_the_month(self):
        FakeReconClient.lines["2026-11"] = [payroll_line("张岩", "1.00"), payroll_line("张岩", "2.00")]
        result, out = self.run_recon(months=("2026-09",))
        self.assertEqual(result["months"][0]["status"], "failed")
        self.assertIn("重名员工", result["months"][0]["detail"])
        self.assertNotIn("张岩", self.read_outputs(out))

    def test_reset_timeout_is_failure_with_log(self):
        def hang(command, **kwargs):
            raise payroll_recon.subprocess.TimeoutExpired(command, kwargs["timeout"])

        with mock.patch.object(payroll_recon.subprocess, "run", hang):
            with self.assertRaisesRegex(RuntimeError, "超过 7 秒"):
                payroll_recon._reset(["x"], self.root, "2026-09", 7)
        self.assertTrue((self.root / "logs" / "reset-2026-09.log").exists())

    def test_reset_failure_stops_later_months_but_writes_report(self):
        def fail(command, **kwargs):
            self.calls.append(("reset", tuple(command)))
            return mock.Mock(returncode=2)

        db = self.archive(self.root)
        with mock.patch.object(payroll_recon.subprocess, "run", fail):
            result = payroll_recon.run(
                db, ["2026-09", "2026-10"], "http://api", "boss", "pw",
                self.root / "s.json", self.root / "out", self.root / "c.json", "reset",
            )
        self.assertTrue((self.root / "out" / "payroll-recon.md").exists())
        self.assertEqual([m["status"] for m in result["months"]], ["failed", "skipped"])
        self.assertEqual(len(self.calls), 1)

    def test_bad_threshold_is_friendly_error(self):
        with self.assertRaisesRegex(ValueError, "--threshold 必须是数字"):
            self.run_recon(threshold="abc")
        code, stderr = self.run_recon_cli("2026-09", "--threshold", "abc")
        self.assertEqual(code, 1)
        self.assertIn("--threshold", stderr)

    def test_classify_skips_lines_without_staff(self):
        sources, _unattributed = payroll_recon.classify_sources(
            [recon_record("B-9", "replayed", [recon_line("剪发", "10.00", [], "10.00")])]
        )
        self.assertEqual(sources, {})

    def test_main_rejects_reversed_months(self):
        code, stderr = self.run_recon_cli("2026-09..2026-08")
        self.assertEqual(code, 1)
        self.assertIn("起始月晚于结束月", stderr)


class ReplayRecordLinesTests(unittest.TestCase):
    start_stub = ReplayTests.start_stub
    new_client = ReplayTests.new_client
    replay_single_bill = ReplayTests.replay_single_bill

    def test_record_lines_carry_staff_and_list_price(self):
        _state, record = self.replay_single_bill("B-LINES", "剪发 ¥60", "剪发：张岩、李锦", ("张岩", "李锦"), "60.00")
        self.assertEqual((record["status"], record["repriced_lines"]), ("replayed", 1))
        self.assertEqual(record["lines"], [{"item": "剪发", "amount": "60.00", "staff": ["张岩", "李锦"], "list_price": "70.00"}])

class FakeReal:
    """假的真实时间：睡眠只把它拨快，不真的等。"""

    def __init__(self):
        self.t = 0.0
        self.sleeps = []

    def now(self):
        return self.t

    def sleep(self, seconds):
        self.sleeps.append(seconds)
        self.t += seconds


class RehearsalState(ReplayStubState):
    """彩排测试用的内存后端：在回放后端上加打卡、轮牌、开卡充值、日结和 AI 读取，并记下每次调用的业务时刻。"""

    NAMES = ["张岩", "李锦", "浩宇"]

    def __init__(self, clock, real):
        super().__init__()
        self.clock = clock
        self.real = real
        self.calls = []
        self.sales = []
        self.closed = None
        self.fail_assign = None
        self.fail_checkout = None
        self.imported_c002_card = False
        self.import_committed = True
        self.import_detail = {
            "id": "batch-replay",
            "status": "committed",
            "rows": [
                {"kind": "customer", "source_key": key, "entity_id": "customer-" + key, "error": None}
                for key in ("C001", "C002")
            ],
        }
        self.cards["card-K1"] = {"principal": Decimal("1000"), "bonus": Decimal("0"), "card_type": "无折扣卡"}
        for name in ("洗吹-造型", "护理", "剪发"):
            self.add_item(name, {"洗吹-造型": "120.00", "护理": "88.00", "剪发": "70.00"}[name])
        self.staff_rows = [
            {"id": "staff-boss", "name": "老板甲", "number": "1", "active": True, "login_account": "boss"}
        ] + [
            {"id": "staff-" + str(index), "name": name, "number": str(index), "active": True, "login_account": "emp" + str(index)}
            for index, name in enumerate(self.NAMES, start=8)
        ] + [{"id": "staff-gone", "name": "离职丁", "number": "99", "active": False, "login_account": ""}]

    def business_date(self):
        return (self.clock.now() - timedelta(hours=4)).date().isoformat()

    def system_totals(self):
        totals = {key: Decimal("0.00") for key in ("cash", "unionpay", "wechat", "alipay", "card_principal", "card_bonus", "groupbuy")}
        for order in self.orders.values():
            for payment in order["payments"]:
                if payment["method"] == "card":
                    totals["card_principal"] += Decimal(payment["card"]["principal"])
                    totals["card_bonus"] += Decimal(payment["card"]["bonus"])
                else:
                    totals[payment["method"]] += Decimal(payment["amount"])
        for sale in self.sales:
            totals[sale["payments"][0]["method"]] += Decimal(sale["principal"])
        return totals

    def handle_as(self, account, operation, payload):
        self.calls.append({"sim": self.clock.now(), "real": self.real.t, "op": operation, "payload": payload})
        self.settings["business_date"] = self.business_date()
        if operation == "list_staff":
            return {"staff": self.staff_rows}
        if operation == "list_rotation_queues":
            return {"entries": []}
        if operation == "create_rotation_queue":
            return {"id": "queue-1", "name": payload["name"], "active": True, "members": []}
        if operation in ("set_queue_members", "add_punch", "join_rotation", "leave_rotation"):
            return {}
        if operation == "assign_turn":
            if self.fail_assign and payload.get("order_id") == self.fail_assign:
                raise ApiError(409, "张岩 不在轮牌里；顾客 合成顾客 手机 13800138000；原员工 离职丁")
            return {}
        if operation == "release_turn":
            return {}
        if operation == "checkout_orders" and self.fail_checkout:
            if payload["orders"][0]["order_id"] == self.fail_checkout:
                raise ApiError(422, "卡余额不足")
        if operation == "list_import_batches":
            return {"items": [{"id": "batch-replay", "status": "committed", "file_name": "import.xlsx", "committed_at": "x"}]}
        if operation == "list_card_types":
            return {"items": [{"id": "type-A", "name": "储值卡A"}]}
        if operation == "list_customer_cards":
            cards = {
                "customer-C001": [
                    {"id": "card-K1", "status": "active", "card_type_name": "无折扣卡"},
                    {"id": "card-K2", "status": "active", "card_type_name": "储值卡A"},
                ],
                "customer-C002": [{"id": "card-K3", "status": "active", "card_type_name": "储值卡A"}] if self.imported_c002_card else [],
            }
            return {"items": cards[payload["customer_id"]]}
        if operation in ("open_card", "recharge_card"):
            self.sales.append({"op": operation, **payload})
            return {"id": "card-new"}
        if operation == "preview_day_close":
            totals = self.system_totals()
            on_site = ("cash", "unionpay", "wechat", "alipay")
            return {
                "business_date": payload["date"],
                "on_site": [{"method": key, "amount": format(totals[key], "f")} for key in on_site],
                "non_site": [{"method": key, "amount": format(totals[key], "f")} for key in totals if key not in on_site],
            }
        if operation == "close_day":
            if payload["date"] >= self.business_date():
                raise ApiError(409, "营业日还没结束")
            self.closed = payload
            return {"version": 1, "business_date": payload["date"], "differences": []}
        if operation == "list_my_reminders":
            return {
                "items": [
                    {
                        "tier": "now",
                        "subject_kind": "customer_revisit",
                        "sent_at": "2026-10-10T03:00:00Z",
                        "body": "提醒 张岩 回访 合成顾客 13800138000",
                        "read_at": None,
                        "replies": [],
                    }
                ]
                if account in ("boss", "emp8")
                else []
            }
        if operation == "list_drafts":
            return {"drafts": [{"id": "draft-1", "operation": "recharge_card", "status": "pending", "created_at": "2026-10-10T04:00:00Z", "summary": "张岩 的顾客"}]}
        if operation == "list_ai_runs":
            return {"runs": [{"status": "closed", "updated_at": "2026-10-10T03:00:00Z", "last_error": None}, {"status": "waiting", "updated_at": "2026-10-10T05:00:00Z", "last_error": "模型超时 张岩"}]}
        return self.handle(operation, payload)


class RehearsalClient:
    def __init__(self, state):
        self.state = state
        self.account = None

    def login(self, account, password):
        if password != "pw":
            raise ApiError(401, "账号或密码不正确")
        self.account = account

    def op(self, name, payload=None):
        return self.state.handle_as(self.account, name, payload or {})


class RehearsalTests(unittest.TestCase):
    def setUp(self):
        self.tmp = TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.root = Path(self.tmp.name)
        self.db = self.root / "fixture.sqlite"
        fixture.build_fixture(self.db, rehearsal=True)
        self.scheme = Path(__file__).resolve().parent / "mgj" / "replay-scheme.example.json"
        accounts = [{"number": "8", "name": "张岩", "account": "emp8", "password": "pw"}]
        self.accounts = self.root / "accounts.json"
        self.accounts.write_text(json.dumps(accounts, ensure_ascii=False), encoding="utf-8")

    def start(self):
        day, text = rehearse.print_env(self.db)
        env = dict(line.split("=", 1) for line in text.splitlines())
        return day, rehearse.datetime.fromisoformat(env["DEV_CLOCK_START"])

    def new_rehearsal(self, speed=12):
        day, start = self.start()
        real = FakeReal()
        clock = rehearse.SimClock(start, speed, real.now, real.sleep)
        return day, clock, real, RehearsalState(clock, real)

    def read_reports(self):
        return (
            (self.root / "out" / "rehearsal.md").read_text(encoding="utf-8"),
            (self.root / "out" / "rehearsal.json").read_text(encoding="utf-8"),
        )

    def rehearse(self, speed=12, fail_assign=None, imported_card=False, fail_checkout=None, configure=None):
        day, clock, real, state = self.new_rehearsal(speed)
        state.fail_assign = fail_assign
        state.fail_checkout = fail_checkout
        state.imported_c002_card = imported_card
        if configure:
            configure(state)
        result = rehearse.run(
            self.db, "http://unused", "boss", "pw", self.scheme, self.root / "out", day, speed, self.accounts,
            clock=clock, client_factory=lambda api: RehearsalClient(state), sleep=real.sleep, settle_seconds=0,
        )
        return result, state, real

    def test_default_date_is_busiest_recent_saturday_and_env_starts_before_opening(self):
        conn = sqlite3.connect(self.db)
        self.addCleanup(conn.close)
        # 周五有 4 张单、周六只有 3 张：默认日仍是周六；9 月的周六只有 1 张。
        self.assertEqual(rehearse.pick_date(conn), "2026-10-10")
        day, text = rehearse.print_env(self.db)
        self.assertEqual(day, "2026-10-10")
        # 第一件事是 9:15 的打卡（第一张单 9:45 开单），START 再提前 30 分钟。
        self.assertEqual(text, "DEV_CLOCK_START=2026-10-10T08:45:00+08:00\nDEV_CLOCK_SPEED=12")
        out = io.StringIO()
        with contextlib.redirect_stdout(out):
            main(["rehearse", "--db", str(self.db), "--print-env", "--speed", "6"])
        self.assertEqual(out.getvalue().splitlines()[1], "DEV_CLOCK_SPEED=6.0")

    def test_events_are_emitted_in_time_order(self):
        result, state, _real = self.rehearse()
        kinds = [(event["kind"], event["ref"]) for event in result["events"]]
        self.assertEqual(
            kinds,
            [
                ("punch_in", "员工01"),
                ("open_bill", "R001"),
                ("punch_in", "员工02"),
                ("checkout", "R001"),
                ("open_bill", "R002"),
                ("punch_out", "员工01"),
                ("checkout", "R002"),
                ("punch_out", "员工02"),
                ("open_card", "V001"),
                ("recharge_card", "V002"),
                ("punch_in", "员工03"),
                ("open_bill", "R003"),
                ("checkout", "R003"),
                ("punch_out", "员工03"),
            ],
        )
        for event in result["events"]:
            self.assertGreaterEqual(rehearse.datetime.fromisoformat(event["emitted_at"]), rehearse.datetime.fromisoformat(event["at"]))
            self.assertTrue(event["ok"], event)
        emitted = [event["emitted_at"] for event in result["events"]]
        self.assertEqual(emitted, sorted(emitted))
        # 后端实际收到的调用顺序和事件顺序一致，并且每个调用的业务时刻不早于事件时刻。
        business = [c for c in state.calls if c["op"] in ("add_punch", "open_order", "checkout_orders", "open_card", "recharge_card")]
        self.assertEqual(
            [c["op"] for c in business],
            ["add_punch", "open_order", "add_punch", "checkout_orders", "open_order", "add_punch", "checkout_orders",
             "add_punch", "open_card", "recharge_card", "add_punch", "open_order", "checkout_orders", "add_punch"],
        )
        times = [c["sim"] for c in business]
        self.assertEqual(times, sorted(times))
        # 轮牌占用的人一律是单上第一位服务员工（点客与否只决定 designated）。
        turns = [c["payload"] for c in state.calls if c["op"] == "assign_turn"]
        conn = sqlite3.connect(self.db)
        self.addCleanup(conn.close)
        first_staff = {"staff-" + n: n for n in ("8", "9", "10")}
        names = {row["name"]: row["id"] for row in state.staff_rows}
        expected = [names[rehearse.bill_staff(b)[0][0]] for b in replay.load_month_bills(conn, "2026-10-10")]
        self.assertEqual([t["staff_id"] for t in turns], expected)
        self.assertTrue(set(expected) <= set(first_staff))
        self.assertEqual(len([t for t in turns if t["designated"]]), 1)
        self.assertEqual([t for t in turns if t["designated"]][0]["staff_id"], "staff-8")
        joined = [c["payload"]["staff_id"] for c in state.calls if c["op"] == "join_rotation"]
        self.assertEqual(joined, ["staff-8", "staff-9", "staff-10"])

    def test_speed_scales_the_waits(self):
        for speed in (12, 24):
            with self.subTest(speed=speed):
                result, state, real = self.rehearse(speed=speed)
                # 15:40 的结账发生在开场（8:45）后 6 小时 55 分，真实等待是它除以倍速。
                checkout = [c for c in state.calls if c["op"] == "checkout_orders"][-1]
                self.assertAlmostEqual(checkout["real"], (6 * 3600 + 55 * 60 + 2) / speed, delta=1)
                self.assertTrue(all(0 < s <= rehearse.MAX_SLEEP for s in real.sleeps if s))
        clock_real = FakeReal()
        clock = rehearse.SimClock(rehearse.parse_clock("2026-10-10 09:00:00"), 12, clock_real.now, clock_real.sleep)
        clock.wait_until(rehearse.parse_clock("2026-10-10 10:00:00"))
        self.assertAlmostEqual(sum(clock_real.sleeps), 300, delta=0.01)

    def test_speed_must_match_backend_clock(self):
        day, start = self.start()
        real = FakeReal()
        clock = rehearse.SimClock(start, 6, real.now, real.sleep)
        with self.assertRaisesRegex(RuntimeError, "倍速"):
            rehearse.run(self.db, "http://unused", "boss", "pw", self.scheme, self.root / "out", day, 12, None, clock=clock)

    def test_day_close_totals_match_archive(self):
        result, state, _real = self.rehearse()
        self.assertTrue(result["totals_match"], result["comparison"])
        rows = {row["method"]: row for row in result["comparison"]}
        # 美管加：卡金 60；抖音团购 88；微信 70 + 充值 300；开卡现金实收 500。
        self.assertEqual({k: v["archive"] for k, v in rows.items() if v["archive"] != "0.00"},
                         {"cash": "500.00", "wechat": "370.00", "card_principal": "60.00", "groupbuy": "88.00"})
        self.assertTrue(all(row["difference"] == "0.00" for row in rows.values()))
        self.assertEqual(state.closed["date"], "2026-10-10")
        self.assertEqual(state.closed["cash_counted"], "500.00")
        self.assertEqual(state.closed["wechat_actual"], "370.00")
        sales = {sale["op"]: sale for sale in state.sales}
        self.assertEqual(sales["open_card"]["principal"], "500.00")
        self.assertEqual(sales["open_card"]["bonus"], "100.00")
        self.assertEqual(sales["recharge_card"]["card_id"], "card-K2")
        # 日结在营业日换日后才做。
        close_call = [c for c in state.calls if c["op"] == "close_day"][0]
        self.assertGreater(close_call["sim"], rehearse.parse_clock("2026-10-11 00:00:00"))

    def test_report_is_masked_and_keeps_failures_going(self):
        # 第二张开的单（R002，非点客）是 order-9：ReplayStubState 的编号会被项目、级别等先占用。
        result, _state, _real = self.rehearse(fail_assign="order-9")
        failing = [f for f in result["failures"] if f["kind"] == "assign_turn"]
        self.assertEqual(len(failing), 1)
        self.assertEqual(failing[0]["status"], 409)
        # 接轮牌失败只记 assign_turn：开单本身成功，结账照常发。
        self.assertEqual([f for f in result["failures"] if f["kind"] in ("open_bill", "checkout")], [])
        self.assertEqual(len([c for c in _state.calls if c["op"] == "checkout_orders"]), 3)
        # 轮牌失败不影响成交，当天合计照样对得上。
        self.assertTrue(result["totals_match"])
        text, raw = self.read_reports()
        for report in (text, raw):
            for secret in ("张岩", "李锦", "浩宇", "老板甲", "合成顾客", "13800138000", "回访 "):
                self.assertNotIn(secret, report)
        self.assertIn("员工01", failing[0]["detail"])
        self.assertIn("[顾客]", failing[0]["detail"])
        self.assertIn("[手机号]", failing[0]["detail"])
        recipients = {item["recipient"] for item in result["reminders"]}
        self.assertEqual(recipients, {"老板", "员工01"})
        self.assertEqual(result["drafts"], [{"operation": "recharge_card", "status": "pending", "created_at": "2026-10-10T04:00:00Z"}])
        self.assertEqual(result["ai_runs"]["by_status"], {"closed": 1, "waiting": 1})
        self.assertEqual(result["ai_runs"]["failed"][0]["error"], "模型超时 员工01")
        hours = {row["hour"]: row for row in result["hourly"]}
        self.assertEqual(hours["10:00"]["bills"], 1)
        self.assertEqual(hours["11:00"]["reminders"], {"now": 2})
        self.assertIn("| 11:00 |", text)


    def test_open_card_is_skipped_when_import_already_has_the_card(self):
        result, state, _real = self.rehearse(imported_card=True)
        self.assertNotIn("open_card", [sale["op"] for sale in state.sales])
        self.assertEqual([f for f in result["failures"] if f["kind"] == "open_card"], [])
        note = [n for n in result["notes"] if "跳过开卡" in n]
        self.assertEqual(len(note), 1)
        self.assertIn("共跳过 1 次", note[0])
        self.assertIn("开卡前的刷卡用的是导入时的最终余额", note[0])
        # 充值照样落在导入的那张卡上。
        self.assertEqual({s["op"]: s for s in state.sales}["recharge_card"]["card_id"], "card-K2")
        # 没有已导入的卡时仍然开卡，计数为 0。
        result, state, _real = self.rehearse()
        self.assertIn("open_card", [sale["op"] for sale in state.sales])
        self.assertIn("共跳过 0 次", [n for n in result["notes"] if "跳过开卡" in n][0])

    def test_masker_covers_inactive_staff_and_ignores_single_char_names(self):
        masker = rehearse.Masker(["王", "李小花"])
        masker.staff_label("离职丙")
        text = masker.text("王先生找离职丙，李小花来了 13800138000")
        self.assertEqual(text, "王先生找员工01，[顾客]来了 [手机号]")
        # 已停用的员工（RehearsalState 里的离职丁）出现在失败详情里也要打码。
        result, _state, _real = self.rehearse(fail_assign="order-9")
        raw = json.dumps(result, ensure_ascii=False)
        self.assertNotIn("离职丁", raw)
        self.assertRegex([f for f in result["failures"] if f["kind"] == "assign_turn"][0]["detail"], "员工0[4-9]")

    def test_zero_principal_card_sale_sends_no_payment_row(self):
        _day, clock, _real, state = self.new_rehearsal()
        client = RehearsalClient(state)
        client.login("boss", "pw")
        context = {"customer_map": {"C001": "customer-C001"}, "owner_id": "staff-boss"}
        run = rehearse.Rehearsal(client, clock, rehearse.Masker(), context, "queue-1", {"储值卡A": "type-A"})
        value = {"customer_id": "C001", "card_type": "储值卡A", "amount": Decimal("200"), "actual_income": Decimal("0"), "payment_methods": "微信支付"}
        run.card_sale({"kind": "recharge_card", "value": value})
        run.card_sale({"kind": "recharge_card", "value": dict(value, actual_income=Decimal("50"), amount=Decimal("50"))})
        sent = [sale for sale in state.sales if sale["op"] == "recharge_card"]
        self.assertEqual((sent[0]["principal"], sent[0]["bonus"], sent[0]["payments"]), ("0.00", "200.00", []))
        self.assertEqual(sent[1]["payments"], [{"method": "wechat", "amount": "50.00"}])

    def test_staff_missing_from_system_roster_is_not_leaked(self):
        self.rehearse(configure=lambda s: setattr(s, "staff_rows", [r for r in s.staff_rows if r["name"] != "李锦"]))
        text, raw = self.read_reports()
        self.assertIn(rehearse.UNKNOWN_STAFF_DETAIL, raw)
        for report in (text, raw):
            self.assertNotIn("李锦", report)

    def test_failure_summary_counts_and_orders_by_count(self):
        failures = [
            {"kind": "checkout", "status": 422, "detail": "卡余额不足"},
            {"kind": "assign_turn", "status": 409, "detail": "员工当前不能接客"},
            {"kind": "checkout", "status": 422, "detail": "卡余额不足"},
            {"kind": "checkout", "status": 422, "detail": "另一种"},
            {"kind": "assign_turn", "status": 409, "detail": "员工当前不能接客"},
            {"kind": "checkout", "status": 422, "detail": "卡余额不足"},
        ]
        self.assertEqual(
            rehearse.failure_summary(failures),
            [
                {"kind": "checkout", "status": "422", "detail": "卡余额不足", "count": 3},
                {"kind": "assign_turn", "status": "409", "detail": "员工当前不能接客", "count": 2},
                {"kind": "checkout", "status": "422", "detail": "另一种", "count": 1},
            ],
        )
        self.assertEqual(rehearse.failure_summary([]), [])

    def test_settled_comparison_matches_even_when_a_checkout_fails(self):
        result, _state, _real = self.rehearse()
        self.assertEqual(result["settled_count"], 3)
        self.assertTrue(result["settled_totals_match"])
        self.assertEqual(result["failure_summary"], [])
        # R002（order-9）结账失败：全天对比有差额，只算结账成功的单仍然一致。
        result, _state, _real = self.rehearse(fail_checkout="order-9")
        self.assertEqual(result["settled_count"], 2)
        self.assertEqual(result["failure_summary"], [{"kind": "checkout", "status": "422", "detail": "卡余额不足", "count": 1}])
        self.assertFalse(result["totals_match"])
        self.assertTrue(result["settled_totals_match"])
        self.assertTrue(all(row["difference"] == "0.00" for row in result["settled_comparison"]))
        archive = {row["method"]: row["archive"] for row in result["settled_comparison"]}
        self.assertNotEqual(archive, {row["method"]: row["archive"] for row in result["comparison"]})
        text = (self.root / "out" / "rehearsal.md").read_text(encoding="utf-8")
        self.assertIn("## 失败汇总", text)
        self.assertIn("## 只算结账成功的单（2 张）", text)
        self.assertTrue(any("卡余额不足" in n and "存档截止日" in n for n in result["notes"]))
        # 结账没成的单撤销它占的轮牌，撤的是这张单接轮牌时的那位员工（#479）。
        assigned = [c["payload"]["staff_id"] for c in _state.calls if c["op"] == "assign_turn" and c["payload"]["order_id"] == "order-9"]
        released = [c["payload"] for c in _state.calls if c["op"] == "release_turn"]
        self.assertEqual(released, [{"queue_id": "queue-1", "staff_id": assigned[0]}])
        self.assertTrue(any("共撤销 1 次" in n for n in result["notes"]))
        # 结账成功的单不撤销。
        result, state, _real = self.rehearse()
        self.assertEqual([c for c in state.calls if c["op"] == "release_turn"], [])
        self.assertTrue(any("共撤销 0 次" in n for n in result["notes"]))

    def test_no_release_without_turn(self):
        # 接轮牌失败的单没有占轮牌：结账失败时不撤销。
        result, state, _real = self.rehearse(fail_assign="order-9", fail_checkout="order-9")
        self.assertEqual([c for c in state.calls if c["op"] == "release_turn"], [])
        self.assertEqual([f for f in result["failures"] if f["kind"] == "release_turn"], [])

    def test_late_events_are_reported(self):
        log = [
            {"seq": 1, "kind": "punch_in", "at": "2026-10-10T09:00:00+08:00", "emitted_at": "2026-10-10T09:00:30+08:00"},
            {"seq": 2, "kind": "open_bill", "at": "2026-10-10T09:10:00+08:00", "emitted_at": "2026-10-10T09:13:00+08:00"},
        ]
        late = rehearse.late_events(log, 1)
        self.assertEqual(late, [{"seq": 2, "kind": "open_bill", "at": "2026-10-10T09:10:00+08:00", "lag_minutes": 3.0}])
        self.assertIn("有 1 个事件比原时刻晚发", rehearse.late_notes(late)[0])
        self.assertEqual(rehearse.late_notes([]), [])
        result, _state, _real = self.rehearse()
        self.assertEqual(result["late_events"], [])

    def test_parse_clock_accepts_minutes_and_seconds(self):
        self.assertEqual(rehearse.parse_clock("2026-10-10 10:30"), rehearse.parse_clock("2026-10-10 10:30:00"))
        self.assertEqual(rehearse.parse_clock(" 2026-10-10 10:30:07 ").second, 7)
        self.assertEqual(rehearse.parse_clock("2026-10-10 10:30").utcoffset(), timedelta(hours=8))
        with self.assertRaises(ValueError):
            rehearse.parse_clock("2026-10-10")

    def test_minute_only_bills_are_emitted_at_the_right_time(self):
        conn = sqlite3.connect(self.db)
        self.addCleanup(conn.close)
        self.assertEqual(
            [b["occurred_at"] for b in replay.load_month_bills(conn, "2026-10-10")],
            ["2026-10-10 10:30", "2026-10-10 11:20", "2026-10-10 15:40:00"],
        )
        result, state, _real = self.rehearse()
        checkouts = {e["ref"]: e["at"] for e in result["events"] if e["kind"] == "checkout"}
        self.assertEqual(checkouts["R001"], "2026-10-10T10:30:00+08:00")
        self.assertEqual(checkouts["R002"], "2026-10-10T11:20:00+08:00")
        self.assertEqual(len([c for c in state.calls if c["op"] == "checkout_orders"]), 3)
        self.assertEqual(result["unparsed_time"], [])

    def test_unparsable_times_are_counted_and_too_many_fail(self):
        conn = sqlite3.connect(self.db)
        self.addCleanup(conn.close)
        bills = replay.load_month_bills(conn, "2026-10-10")
        values = rehearse.load_value_events(conn, "2026-10-10")
        many = [dict(bills[0], bill_no="B%02d" % i) for i in range(30)] + [dict(bills[0], bill_no="BAD", occurred_at="2026-10-10 坏")]
        skipped = []
        events = rehearse.build_events(many, values, skipped=skipped)
        self.assertEqual(skipped, ["BAD"])
        self.assertNotIn("BAD", [e["ref"] for e in events])
        with self.assertRaisesRegex(RuntimeError, "读不出来"):
            rehearse.build_events(bills[:2] + [dict(bills[0], bill_no="BAD", occurred_at="坏")], [])

    def test_fetch_backend_clock_parses_go_output(self):
        class Response:
            def __enter__(self):
                return self

            def __exit__(self, *args):
                return False

            def read(self):
                return b'{"now":"2026-10-10T08:45:00.123456789+08:00","speed":12}'

        seen = []
        now, speed = rehearse.fetch_backend_clock("http://x/", opener=lambda url, timeout: seen.append(url) or Response())
        self.assertEqual(seen, ["http://x/dev/clock"])
        self.assertEqual(speed, 12.0)
        self.assertEqual(now.utcoffset(), timedelta(hours=8))
        self.assertEqual((now.hour, now.minute, now.microsecond), (8, 45, 123456))
TENANT = "00000000-0000-0000-0000-0000000000a1"
STORE = "00000000-0000-0000-0000-0000000000b1"
CUSTOMER = "00000000-0000-0000-0000-0000000000c1"
POSITION = "00000000-0000-0000-0000-0000000000d1"
CATEGORY = "00000000-0000-0000-0000-0000000000e1"


def history_context(orders=0):
    def staff(index, name, login=None):
        return {"id": "00000000-0000-0000-0000-00000000010%d" % index, "name": name, "active": True, "position_id": POSITION, "login_account": login}

    def item(index, name, ratio=100):
        return {"id": "00000000-0000-0000-0000-00000000020%d" % index, "name": name, "kind": "service", "active": True, "category_id": CATEGORY, "ratio": ratio}

    return {
        "stores": [{"tenant_id": TENANT, "id": STORE}],
        "orders": orders,
        "customers": {"C001": CUSTOMER},
        "staff": [staff(0, "老板甲", "boss"), staff(1, "张岩"), staff(2, "李锦"), staff(3, "浩宇")],
        "items": [item(1, "洗吹-造型"), item(2, "护理", 80), item(3, "剪发")],
        "positions": [{"id": POSITION, "name": "大工", "active": True}],
    }


class FakePsql:
    def __init__(self, context):
        self.context = context
        self.scripts = []

    def query_json(self, sql):
        return self.context

    def execute(self, script):
        self.scripts.append(script)
        return ""


class FakeHistoryClient:
    def __init__(self, business_date="2026-12-02"):
        self.business_date = business_date

    def login(self, account, password):
        return {}

    def op(self, name, payload=None):
        assert name == "get_settings"
        return {"business_date": self.business_date}


class HistoryTests(unittest.TestCase):
    def setUp(self):
        self.tmp = TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.db = Path(self.tmp.name) / "fixture.sqlite"
        fixture.build_fixture(self.db)

        def bill(no, when, customer, items, staff):
            return {
                "bill_no": no, "occurred_at": when, "customer_kind": "会员", "customer_id": customer, "gender": "女",
                "card_type": "", "items": items, "staff": staff, "designated": 0, "payments": [],
            }

        extra = [
            bill("B100", "2026-02-01 10:00:00", "C001", "剪发 ¥70", "剪发：张岩"),  # 窗口前
            bill("B101", "2026-03-12 10:00:00", "C001", "剪发 ¥70", "剪发：张岩"),  # 窗口内最早
            bill("B102", "2026-05-01 10:00:00", "C999", "剪发 ¥70", "剪发：张岩"),  # 顾客没对应
            bill("B103", "2026-05-02 10:00:00", "C001", "不存在的项目 ¥10", "不存在的项目：张岩"),  # 项目对不上
            bill("B104", "2026-05-03 10:00:00", "C001", "剪发 ¥70", "剪发：张岩、不认识的人"),  # 员工对不上，行仍导入
        ]
        conn = sqlite3.connect(self.db)
        try:
            fixture.insert_bills(conn, extra, first_index=100)
            conn.commit()
        finally:
            conn.close()
        self.bills = self.read()

    def read(self):
        conn = sqlite3.connect(self.db)
        try:
            bills, bad = history.read_bills(conn)
        finally:
            conn.close()
        self.assertEqual(bad, 0)
        return bills

    def plan(self, today=date(2026, 12, 2)):
        return history.plan(self.bills, history_context(), today)

    def test_months_back_clamps_day(self):
        self.assertEqual(history.months_back(date(2026, 8, 31), 6), date(2026, 2, 28))
        self.assertEqual(history.months_back(date(2026, 1, 15), 6), date(2025, 7, 15))
        self.assertEqual(history.months_back(date(2026, 9, 10), 6), date(2026, 3, 10))

    def test_only_last_six_months_are_imported_and_counted(self):
        result = self.plan()
        counts = result["counts"]
        self.assertEqual(counts["archive_bills"], 15)
        self.assertEqual(counts["before_window"], 1)
        self.assertEqual(counts["window_bills"], 14)
        # 窗口内的会员单：B001 B009 B010 B101 B104 导入；B102 顾客没对应；B103 项目没对应；其余是散客。
        self.assertEqual([v["bill_no"] for v in result["visits"]], ["B101", "B104", "B001", "B009", "B010"])
        self.assertEqual(counts["imported_bills"], 5)
        self.assertEqual(counts["skipped_customer_unmapped"], 1)
        self.assertEqual(counts["skipped_no_item_matched"], 1)
        self.assertEqual(counts["skipped_item_line_unmatched"], 1)
        self.assertEqual(counts["skipped_no_customer"], 7)
        self.assertEqual(counts["staff_unmatched"], 1)
        self.assertEqual(result["window_start"], date(2026, 3, 10))

    def test_dates_shift_so_last_archive_day_is_day_before_yesterday(self):
        result = self.plan()
        self.assertEqual(result["archive_last_day"], date(2026, 9, 10))
        self.assertEqual(result["shift_days"], 81)
        self.assertEqual(result["last_day"], date(2026, 11, 30))
        self.assertEqual(result["first_day"], date(2026, 3, 12) + timedelta(days=81))
        last = result["visits"][-1]
        self.assertEqual(last["at"].strftime("%H:%M"), "10:00")
        # 同一天数平移：另一个当前营业日，最后一天仍是它的前天。
        other = self.plan(date(2027, 1, 20))
        self.assertEqual(other["last_day"], date(2027, 1, 18))

    def test_line_values_and_deterministic_ids(self):
        result = self.plan()
        visit = [v for v in result["visits"] if v["bill_no"] == "B001"][0]
        self.assertEqual(visit["customer_id"], CUSTOMER)
        self.assertEqual([line["price"] for line in visit["lines"]], ["60.00", "50.00"])
        care = visit["lines"][1]
        self.assertEqual(care["ratio"], 80)
        self.assertEqual([slot["slot"] for slot in care["slots"]], [1, 2])
        self.assertEqual([slot["required"] for slot in care["slots"]], [True, False])
        self.assertEqual(visit["lines"][1]["added_at"] - visit["lines"][0]["added_at"], timedelta(seconds=1))
        self.assertEqual(self.plan()["visits"][0]["order_id"], result["visits"][0]["order_id"])

    def test_sql_writes_only_four_tables_plus_snapshot(self):
        result = self.plan()
        sql = history.build_sql(result)
        targets = set(re.findall(r"INSERT INTO (\w+)", sql))
        self.assertEqual(targets, {"settings_snapshots", "checkouts", "orders", "order_items", "order_item_positions", "day_closes"})
        self.assertEqual(targets, set(history.WRITTEN_TABLES))
        for forbidden in ("order_payments", "performance_entries", "guest_visits", "card_ledger", "card_count_ledger", "UPDATE ", "DELETE ", "TRUNCATE"):
            self.assertNotIn(forbidden, sql)
        for table, columns in (
            ("checkouts", history.CHECKOUT_COLUMNS), ("orders", history.ORDER_COLUMNS),
            ("order_items", history.ITEM_COLUMNS), ("order_item_positions", history.POSITION_COLUMNS),
            ("day_closes", history.DAY_CLOSE_COLUMNS),
        ):
            self.assertIn("INSERT INTO " + table + " (" + ", ".join(columns) + ") VALUES", sql)
        self.assertEqual(sql.count("INSERT INTO checkouts"), 1)
        self.assertIn("'paid'", sql)
        self.assertIn(":'snapshot_id'", sql)
        self.assertIn("\\gset", sql)
        rows = history.table_rows(result)
        self.assertEqual(len(rows["checkouts"]), len(result["visits"]))
        self.assertEqual(len(rows["day_closes"]), len({v["business_date"] for v in result["visits"]}))
        self.assertEqual(sql.count("(" + "'" + TENANT), sum(len(r) for r in rows.values()) + 1)

    def test_every_row_has_one_value_per_column(self):
        rows = history.table_rows(self.plan())
        columns = {
            "checkouts": history.CHECKOUT_COLUMNS, "orders": history.ORDER_COLUMNS, "order_items": history.ITEM_COLUMNS,
            "order_item_positions": history.POSITION_COLUMNS, "day_closes": history.DAY_CLOSE_COLUMNS,
        }
        for table, table_rows_ in rows.items():
            self.assertTrue(table_rows_, table)
            for row in table_rows_:
                self.assertEqual(len(row), len(columns[table]), table)

    def test_each_history_day_gets_a_zero_day_close(self):
        result = self.plan()
        sql = history.build_sql(result)
        self.assertEqual(sql.count("INSERT INTO day_closes"), 1)
        days = sorted({v["business_date"] for v in result["visits"]})
        rows = history.table_rows(result)["day_closes"]
        self.assertEqual([row[2] for row in rows], ["'" + d.isoformat() + "'" for d in days])
        self.assertEqual(rows[0][6:10], ["0", "0", "0", "0"])

    def synthetic(self, bill_no, when, items="剪发 ¥70", staff="剪发：张岩", customer="C001"):
        return {
            "bill_no": bill_no, "when": datetime.strptime(when, "%Y-%m-%d %H:%M:%S"), "customer_kind": "会员",
            "customer_id": customer, "gender": "女", "items": items, "staff": staff, "designated": 0,
            "bdate": history.business_date_of(datetime.strptime(when, "%Y-%m-%d %H:%M:%S")),
        }

    def test_empty_and_duplicate_bill_numbers_are_skipped(self):
        bills = [self.synthetic("X1", "2026-09-01 10:00:00"), self.synthetic("X1", "2026-09-02 10:00:00"), self.synthetic("", "2026-09-03 10:00:00")]
        result = history.plan(bills, history_context(), date(2026, 12, 2))
        self.assertEqual(result["counts"]["imported_bills"], 1)
        self.assertEqual(result["counts"]["skipped_bill_no_duplicate"], 1)
        self.assertEqual(result["counts"]["skipped_bill_no_empty"], 1)

    def test_unmatched_first_staff_does_not_leave_slot_gap(self):
        bill = self.synthetic("X1", "2026-09-01 10:00:00", staff="剪发：不认识的人、张岩、李锦")
        slots = history.plan([bill], history_context(), date(2026, 12, 2))["visits"][0]["lines"][0]["slots"]
        self.assertEqual([(slot["slot"], slot["required"]) for slot in slots], [(1, True), (2, False)])

    def test_long_item_names_match_after_truncation(self):
        context = history_context()
        long_name = "甲" * 40
        context["items"].append({"id": "00000000-0000-0000-0000-000000000299", "name": long_name, "kind": "service", "active": True, "category_id": None, "ratio": 100})
        bill = self.synthetic("X1", "2026-09-01 10:00:00", items="甲" * 45 + " ¥10", staff="甲" * 45 + "：张岩")
        result = history.plan([bill], context, date(2026, 12, 2))
        self.assertEqual(result["counts"]["imported_bills"], 1)
        self.assertEqual(result["visits"][0]["lines"][0]["item_name"], long_name)

    def test_business_date_follows_day_end_setting(self):
        self.assertEqual(history.business_date_of(datetime(2026, 9, 2, 2, 30), "04:00"), date(2026, 9, 1))
        self.assertEqual(history.business_date_of(datetime(2026, 9, 2, 4, 0), "04:00"), date(2026, 9, 2))
        self.assertEqual(history.business_date_of(datetime(2026, 9, 2, 0, 10)), date(2026, 9, 2))
        bills = [dict(self.synthetic("X1", "2026-09-02 02:30:00"), bdate=date(2026, 9, 1))]
        result = history.plan(bills, history_context(), date(2026, 12, 2))
        self.assertEqual(result["archive_last_day"], date(2026, 9, 1))
        self.assertEqual(result["visits"][0]["business_date"], date(2026, 11, 30))
        self.assertEqual(result["visits"][0]["at"].date(), date(2026, 12, 1))

    def test_window_start_day_is_included_and_day_before_excluded(self):
        bills = [
            self.synthetic("A", "2026-03-09 23:59:59"), self.synthetic("B", "2026-03-10 00:00:00"),
            self.synthetic("C", "2026-09-10 10:00:00"),
        ]
        result = history.plan(bills, history_context(), date(2026, 12, 2))
        self.assertEqual([v["bill_no"] for v in result["visits"]], ["B", "C"])
        self.assertEqual(result["counts"]["before_window"], 1)

    def test_large_import_is_chunked(self):
        result = self.plan()
        visit = result["visits"][0]
        result["visits"] = [dict(visit, order_id=str(i), checkout_id="c%d" % i) for i in range(history.BATCH_ROWS + 1)]
        sql = history.build_sql(result)
        self.assertEqual(sql.count("INSERT INTO checkouts"), 2)

    def run_history(self, context=None, **kwargs):
        psql = FakePsql(history_context() if context is None else context)
        summary = history.run(self.db, "http://unused", "boss", "pw", "salon-dev-db-55432", psql=psql, client=FakeHistoryClient(), **kwargs)
        return summary, psql

    def run_cli(self, *extra, context=None):
        psql = FakePsql(history_context() if context is None else context)
        out, err = io.StringIO(), io.StringIO()
        with mock.patch.object(history, "Psql", lambda container: psql), \
                mock.patch.object(history, "Client", lambda api: FakeHistoryClient()), \
                contextlib.redirect_stdout(out), contextlib.redirect_stderr(err):
            code = main(["visits", "--db", str(self.db), "--api", "http://unused", "--account", "boss", "--password", "pw", *extra])
        return code, out.getvalue(), err.getvalue(), psql

    def decode_day_close_system(self, row):
        return json.loads(row[4].removeprefix("'").removesuffix("'::jsonb").replace("''", "'"))

    def test_run_refuses_when_orders_already_exist(self):
        psql = FakePsql(history_context(orders=3))
        with self.assertRaises(history.HistoryError) as caught:
            history.run(self.db, "http://unused", "boss", "pw", "salon-dev-db-55432", psql=psql, client=FakeHistoryClient())
        self.assertIn("dev.sh reset --real", str(caught.exception))
        self.assertEqual(psql.scripts, [])

    def test_run_executes_one_script_and_reports_counts_only(self):
        summary, psql = self.run_history()
        self.assertEqual(len(psql.scripts), 1)
        self.assertEqual((summary["shift_days"], summary["imported_last_day"]), (81, "2026-11-30"))
        text = history.format_summary(summary)
        for secret in ("老板甲", "张岩", "C001", CUSTOMER):
            self.assertNotIn(secret, text)
        self.assertIn("+81 天", text)

    def test_run_refuses_when_backend_has_dev_clock(self):
        psql = FakePsql(history_context())
        probe = lambda api: (datetime(2026, 10, 10, 9, 0), 12.0)
        with self.assertRaises(history.HistoryError) as caught:
            history.run(self.db, "http://unused", "boss", "pw", "salon-dev-db-55432", psql=psql, client=FakeHistoryClient(), clock_probe=probe)
        self.assertIn("彩排库不要导入历史到店", str(caught.exception))
        self.assertEqual(psql.scripts, [])

    def test_cli_visits_reports_failure_exit_code(self):
        code, _out, err, _psql = self.run_cli(context=history_context(orders=1))
        self.assertEqual(code, 1)
        self.assertIn("dev.sh reset --real", err)

    def test_payment_method_mapping(self):
        cases = [
            ("现金", "cash", None),
            ("银联", "unionpay", None),
            ("支付宝", "alipay", None),
            ("微信支付", "wechat", None),
            ("微信", "wechat", None),
            ("卡金", "wechat", None),
            ("卡金,赠金", "wechat", None),
            ("点评支付", "groupbuy", "meituan"),
            ("抖音团购", "groupbuy", "douyin"),
            ("红包", "wechat", None),
            ("", "wechat", None),
            (None, "wechat", None),
            ("卡金,支付宝", "alipay", None),
            ("卡金,现金", "cash", None),
            ("现金,银联,微信支付", "cash", None),
        ]
        for raw, expected, expected_platform in cases:
            with self.subTest(raw=raw):
                self.assertEqual(history.payment_method(raw), expected)
                self.assertEqual(history.groupbuy_platform(raw), expected_platform)

    def test_with_payments_sql_writes_payments_visits_performance_and_never_touches_cards(self):
        bills = [
            {**self.synthetic("P1", "2026-09-01 10:00:00", items="洗吹-造型 ¥60、护理 ¥50", staff="洗吹-造型：张岩；护理：张岩、李锦"), "payment_methods": "现金", "designated": 1},
            {**self.synthetic("P2", "2026-09-01 11:00:00", items="剪发 ¥0.01", staff="剪发：张岩、李锦"), "payment_methods": "银联"},
            {**self.synthetic("P3", "2026-09-01 12:00:00", items="剪发 ¥0", staff="剪发：不认识的人"), "payment_methods": "支付宝"},
            {**self.synthetic("P4", "2026-09-02 10:00:00", items="护理 ¥100", staff="护理：不认识的人"), "payment_methods": "卡金"},
            {**self.synthetic("P5", "2026-09-02 11:00:00", items="剪发 ¥88", staff="剪发：张岩"), "payment_methods": "支付宝"},
        ]
        result = history.plan(bills, history_context(), date(2026, 12, 2), with_payments=True)
        sql = history.build_sql(result)
        targets = set(re.findall(r"INSERT INTO (\w+)", sql))
        self.assertTrue(targets.issubset(set(history.WRITTEN_TABLES_WITH_PAYMENTS)))
        self.assertEqual(
            targets,
            {"settings_snapshots", "checkouts", "orders", "order_items", "order_item_positions",
             "order_payments", "guest_visits", "performance_entries", "day_closes"},
        )
        for forbidden in ("card_ledger", "card_count_ledger", "customer_cards", "red_packets", "INSERT INTO coupon_redemptions", "UPDATE ", "DELETE ", "TRUNCATE"):
            self.assertNotIn(forbidden, sql)

        rows = history.table_rows(result, with_payments=True)
        columns = {
            "customers": history.CUSTOMER_COLUMNS,
            "checkouts": history.CHECKOUT_COLUMNS,
            "orders": history.ORDER_COLUMNS,
            "order_items": history.ITEM_COLUMNS,
            "order_item_positions": history.POSITION_COLUMNS,
            "groupbuy_deals": history.GROUPBUY_DEAL_COLUMNS,
            "coupon_redemptions": history.COUPON_REDEMPTION_COLUMNS,
            "order_payments": history.PAYMENT_COLUMNS,
            "guest_visits": history.GUEST_VISIT_COLUMNS,
            "performance_entries": history.PERFORMANCE_COLUMNS,
            "day_closes": history.DAY_CLOSE_COLUMNS,
        }
        for table, table_rows_ in rows.items():
            for row in table_rows_:
                self.assertEqual(len(row), len(columns[table]), table)
        for required_table in ("checkouts", "orders", "order_items", "order_item_positions", "order_payments", "guest_visits", "performance_entries", "day_closes"):
            self.assertTrue(rows[required_table], required_table)

        # P3 金额为 0：不写 order_payments，其余 4 单各写 1 条，非团购 coupon_redemption_id 为 NULL。
        self.assertEqual(len(rows["order_payments"]), 4)
        methods_and_amounts = [(r[5], r[6], r[7]) for r in rows["order_payments"]]
        self.assertEqual(
            methods_and_amounts,
            [
                ("'cash'", "110.00", "NULL"),
                ("'unionpay'", "0.01", "NULL"),
                ("'wechat'", "100.00", "NULL"),
                ("'alipay'", "88.00", "NULL"),
            ],
        )

        # 每张导入单 1 条 guest_visits，share = 1.0000；无匹配员工的单 staff_id 为 NULL。
        self.assertEqual(len(rows["guest_visits"]), 5)
        self.assertEqual([r[7] for r in rows["guest_visits"]], ["1.0000"] * 5)
        self.assertNotEqual(rows["guest_visits"][0][6], "NULL")
        self.assertEqual(rows["guest_visits"][0][8], "true")
        self.assertEqual(rows["guest_visits"][2][6], "NULL")
        self.assertEqual(rows["guest_visits"][3][6], "NULL")

        # performance_entries:
        # P1 line1 (洗吹-造型 ¥60, ratio 100, 1 slot): 1 row paid=60.00 amount=60.00
        # P1 line2 (护理 ¥50, ratio 80, 2 slots): 2 rows paid=25.00 amount=20.00 each
        # P2 line1 (剪发 ¥0.01, ratio 100, 2 slots): slot 1 gets 0.01, slot 2 (0.00) skipped -> 1 row
        # P3 line1 (¥0): skipped -> 0 rows
        # P4 line1 (护理 ¥100, ratio 80, 0 slots): 1 store-level row slot/pos/staff=NULL, paid=100.00, amount=80.00
        # P5 line1 (剪发 ¥88, ratio 100, 1 slot): 1 row paid=88.00, amount=88.00
        perf = rows["performance_entries"]
        self.assertEqual(len(perf), 6)
        for row in perf:
            self.assertEqual(row[2], "'item'")
            self.assertEqual(row[18], "true")
            self.assertGreater(Decimal(row[12]), Decimal("0"))
            # slot / position_id / staff_id 同为 NULL 或同不为 NULL
            nulls = [row[8] == "NULL", row[9] == "NULL", row[10] == "NULL"]
            self.assertTrue(all(nulls) or not any(nulls))
        self.assertEqual((perf[0][11], perf[0][12], perf[0][15], perf[0][16]), ("'cash'", "60.00", "100", "60.00"))
        self.assertEqual((perf[1][11], perf[1][12], perf[1][15], perf[1][16]), ("'cash'", "25.00", "80", "20.00"))
        self.assertEqual((perf[2][11], perf[2][12], perf[2][15], perf[2][16]), ("'cash'", "25.00", "80", "20.00"))
        self.assertEqual((perf[3][11], perf[3][12], perf[3][15], perf[3][16]), ("'unionpay'", "0.01", "100", "0.01"))
        self.assertEqual((perf[4][8], perf[4][9], perf[4][10], perf[4][11], perf[4][12], perf[4][16]), ("NULL", "NULL", "NULL", "'wechat'", "100.00", "80.00"))
        self.assertEqual((perf[5][11], perf[5][12], perf[5][15], perf[5][16]), ("'alipay'", "88.00", "100", "88.00"))

        # day_closes 匹配每天的收款金额、备注和系统快照。
        closes = rows["day_closes"]
        self.assertEqual(len(closes), 2)
        self.assertEqual(closes[0][6:10], ["110.00", "0.01", "0.00", "0.00"])
        self.assertEqual(closes[0][10], "'" + history.DAY_CLOSE_PAYMENTS_NOTE + "'")
        self.assertEqual(closes[1][6:10], ["0.00", "0.00", "100.00", "88.00"])
        sys0 = self.decode_day_close_system(closes[0])
        self.assertEqual(sys0["checkout_count"], 3)
        self.assertEqual(sys0["guest_visits"], "3.0000")
        self.assertEqual({m["method"]: m["amount"] for m in sys0["on_site"]}, {"cash": "110.00", "unionpay": "0.01", "wechat": "0.00", "alipay": "0.00"})

    def test_with_payments_includes_walkin_bills_with_unidentified_customers(self):
        bills = [
            {**self.synthetic("M1", "2026-09-01 10:00:00", items="剪发 ¥70", staff="剪发：张岩"), "payment_methods": "卡金"},
            {
                **self.synthetic("W1", "2026-09-01 11:00:00", items="护理 ¥80", staff="护理：张岩、李锦", customer=""),
                "customer_kind": "散客", "gender": "男", "designated": 1, "payment_methods": "微信支付",
            },
            {
                **self.synthetic("W2", "2026-09-02 10:00:00", items="洗吹-造型 ¥60", staff="洗吹-造型：浩宇", customer="G002"),
                "customer_kind": "散客", "gender": "女", "designated": 0, "payment_methods": "支付宝",
            },
        ]
        # 默认模式：仍跳过散客，只导会员。
        default_res = history.plan(bills, history_context(), date(2026, 12, 2), with_payments=False)
        self.assertEqual([v["bill_no"] for v in default_res["visits"]], ["M1"])
        self.assertEqual(default_res["counts"]["skipped_no_customer"], 2)

        # --with-payments 模式：散客单按后端开单口径建未建档 customers 行（无 phone/name）。
        paid_res = history.plan(bills, history_context(), date(2026, 12, 2), with_payments=True)
        self.assertEqual([v["bill_no"] for v in paid_res["visits"]], ["M1", "W1", "W2"])
        self.assertEqual(paid_res["counts"]["imported_bills"], 3)
        self.assertEqual(paid_res["counts"]["imported_walkin_bills"], 2)
        self.assertEqual(paid_res["counts"].get("skipped_no_customer", 0), 0)

        rows = history.table_rows(paid_res, with_payments=True)
        self.assertEqual(len(rows["customers"]), 2)
        for row in rows["customers"]:
            self.assertEqual(len(row), len(history.CUSTOMER_COLUMNS))
        self.assertEqual([r[3] for r in rows["customers"]], ["'male'", "'female'"])
        # orders.customer_id 对应到新建的未建档 customers.id（后两单）。
        self.assertEqual(rows["orders"][0][3], "'" + CUSTOMER + "'")
        self.assertEqual(rows["orders"][1][3], rows["customers"][0][2])
        self.assertEqual(rows["orders"][2][3], rows["customers"][1][2])
        self.assertNotEqual(rows["customers"][0][2], rows["customers"][1][2])
        # performance_entries.member：会员为 true，散客为 false。
        self.assertEqual(rows["performance_entries"][0][18], "true")
        self.assertEqual(rows["performance_entries"][1][18], "false")
        self.assertEqual(rows["performance_entries"][2][18], "false")
        self.assertEqual(rows["performance_entries"][3][18], "false")
        self.assertEqual(len(rows["guest_visits"]), 3)
        self.assertEqual(len(rows["order_payments"]), 3)

        sql = history.build_sql(paid_res, with_payments=True)
        self.assertLess(sql.index("INSERT INTO customers"), sql.index("INSERT INTO orders"))
        for forbidden in ("card_ledger", "card_count_ledger", "red_packets", "TRUNCATE"):
            self.assertNotIn(forbidden, sql)

    def test_with_payments_groupbuy_meituan_and_douyin_wiring(self):
        bills = [
            {
                **self.synthetic("GB1", "2026-09-01 10:00:00", items="洗吹-造型 ¥60、护理 ¥50", staff="洗吹-造型：张岩；护理：李锦", customer=""),
                "customer_kind": "散客", "payment_methods": "点评支付",
            },
            {
                **self.synthetic("GB2", "2026-09-01 11:00:00", items="剪发 ¥88", staff="剪发：浩宇", customer=""),
                "customer_kind": "散客", "payment_methods": "抖音团购",
            },
            {
                **self.synthetic("GB3", "2026-09-01 12:00:00", items="剪发 ¥0", staff="剪发：张岩", customer=""),
                "customer_kind": "散客", "payment_methods": "点评支付",
            },
            {
                **self.synthetic("CASH1", "2026-09-01 13:00:00", items="剪发 ¥70", staff="剪发：张岩"),
                "payment_methods": "现金",
            },
            {
                **self.synthetic("GB4", "2026-09-02 10:00:00", items="护理 ¥99", staff="护理：李锦", customer=""),
                "customer_kind": "散客", "payment_methods": "点评支付",
            },
        ]
        result = history.plan(bills, history_context(), date(2026, 12, 2), with_payments=True)
        self.assertEqual(result["counts"]["groupbuy_meituan_bills"], 3)
        self.assertEqual(result["counts"]["groupbuy_douyin_bills"], 1)

        rows = history.table_rows(result, with_payments=True)
        # 2 个合成团购商品：meituan 和 douyin，active=false，purchase_price=0.00。
        self.assertEqual(len(rows["groupbuy_deals"]), 2)
        self.assertEqual([r[3] for r in rows["groupbuy_deals"]], ["'meituan'", "'douyin'"])
        self.assertEqual([r[5] for r in rows["groupbuy_deals"]], ["0.00", "0.00"])
        self.assertEqual([r[7] for r in rows["groupbuy_deals"]], ["false", "false"])

        # GB3 金额为 0：不建 coupon_redemptions 也不建 order_payments；其余 3 张团购单各建 1 条核销记录。
        self.assertEqual(len(rows["coupon_redemptions"]), 3)
        for row in rows["coupon_redemptions"]:
            self.assertEqual(len(row), len(history.COUPON_REDEMPTION_COLUMNS))
            self.assertEqual(row[6], "'redeemed'")
            self.assertEqual(row[12], row[13])  # purchase_price == store_price
            self.assertEqual(row[15], "NULL")   # 初始为 NULL，随后用 UPDATE 回填 order_payment_id
        self.assertEqual([(r[3], r[12]) for r in rows["coupon_redemptions"]], [("'meituan'", "110.00"), ("'douyin'", "88.00"), ("'meituan'", "99.00")])

        # order_payments：3 笔 groupbuy 指向对应 coupon_redemption_id，1 笔 cash 为 NULL。
        self.assertEqual(len(rows["order_payments"]), 4)
        self.assertEqual([(r[5], r[6]) for r in rows["order_payments"]], [("'groupbuy'", "110.00"), ("'groupbuy'", "88.00"), ("'cash'", "70.00"), ("'groupbuy'", "99.00")])
        self.assertEqual(rows["order_payments"][0][7], rows["coupon_redemptions"][0][2])
        self.assertEqual(rows["order_payments"][1][7], rows["coupon_redemptions"][1][2])
        self.assertEqual(rows["order_payments"][2][7], "NULL")
        self.assertEqual(rows["order_payments"][3][7], rows["coupon_redemptions"][2][2])

        # performance_entries：团购单的 method='groupbuy'。
        gb_perf = [r for r in rows["performance_entries"] if r[11] == "'groupbuy'"]
        self.assertEqual(len(gb_perf), 4)  # GB1(2 行) + GB2(1 行) + GB4(1 行)

        # day_closes：第 1 天现金 70.00，团购 198.00（写入 system.non_site，不进入 on_site/实收列）；第 2 天现场全 0，团购 99.00。
        closes = rows["day_closes"]
        self.assertEqual(len(closes), 2)
        self.assertEqual(closes[0][6:10], ["70.00", "0.00", "0.00", "0.00"])
        self.assertEqual(closes[1][6:10], ["0.00", "0.00", "0.00", "0.00"])
        sys0 = self.decode_day_close_system(closes[0])
        sys1 = self.decode_day_close_system(closes[1])
        self.assertEqual({m["method"]: m["amount"] for m in sys0["on_site"]}, {"cash": "70.00", "unionpay": "0.00", "wechat": "0.00", "alipay": "0.00"})
        self.assertEqual({m["method"]: m["amount"] for m in sys0["non_site"]}["groupbuy"], "198.00")
        self.assertEqual({m["method"]: m["amount"] for m in sys1["non_site"]}["groupbuy"], "99.00")

        # SQL 顺序：deals -> redemptions -> order_payments -> UPDATE coupon_redemptions，绝不碰卡流水。
        sql = history.build_sql(result, with_payments=True)
        self.assertLess(sql.index("INSERT INTO groupbuy_deals"), sql.index("INSERT INTO coupon_redemptions"))
        self.assertLess(sql.index("INSERT INTO coupon_redemptions"), sql.index("INSERT INTO order_payments"))
        self.assertLess(sql.index("INSERT INTO order_payments"), sql.index("UPDATE coupon_redemptions"))
        for forbidden in ("card_ledger", "card_count_ledger", "cards", "red_packets", "TRUNCATE"):
            self.assertNotIn(forbidden, sql)

    def test_with_payments_new_member_cohort_deletes_only_eligible_import_batch_records(self):
        # 合成存档没有 first_visit_at 列时安全返回空字典。
        conn = sqlite3.connect(self.db)
        try:
            self.assertEqual(history.read_member_first_visits(conn), {})
            conn.execute("ALTER TABLE archive_members ADD COLUMN first_visit_at TEXT")
            conn.execute("UPDATE archive_members SET first_visit_at = '2026-05-01 10:30' WHERE customer_id = 'C001'")
            conn.execute("UPDATE archive_members SET first_visit_at = '2026-06-01 12:00:00' WHERE customer_id = 'C002'")
            conn.execute("UPDATE archive_members SET first_visit_at = '2026-01-15 09:00' WHERE customer_id = 'C003'")
            conn.commit()
            first_visits = history.read_member_first_visits(conn)
        finally:
            conn.close()
        self.assertEqual(first_visits, {"C001": date(2026, 5, 1), "C002": date(2026, 6, 1), "C003": date(2026, 1, 15)})

        c2 = "00000000-0000-0000-0000-0000000000c2"
        c3 = "00000000-0000-0000-0000-0000000000c3"
        context = history_context()
        context["customers"] = {"C001": CUSTOMER, "C002": c2, "C003": c3}
        # C001 有手机号且在窗口内；C002 无手机号（不在 customers_with_phone）；C003 在窗口前。
        context["customers_with_phone"] = [CUSTOMER, c3]

        # 默认模式绝不删 import_batch_records。
        default_res = history.plan(self.bills, context, date(2026, 12, 2), with_payments=False, member_first_visits=first_visits)
        self.assertEqual(default_res["new_member_customer_ids"], [])
        self.assertNotIn("DELETE ", history.build_sql(default_res, with_payments=False))

        # --with-payments 模式只清 C001 的 import_batch_records(kind='customer')。
        paid_res = history.plan(self.bills, context, date(2026, 12, 2), with_payments=True, member_first_visits=first_visits)
        self.assertEqual(paid_res["new_member_customer_ids"], [CUSTOMER])
        self.assertEqual(paid_res["counts"]["new_member_cohort"], 1)
        sql = history.build_sql(paid_res, with_payments=True)
        self.assertIn("DELETE FROM import_batch_records", sql)
        self.assertIn("kind = 'customer'", sql)
        self.assertIn("phone IS NOT NULL AND merged_into IS NULL", sql)
        self.assertIn(CUSTOMER, sql)
        self.assertNotIn(c2, sql)
        self.assertNotIn(c3, sql)

        # 端到端 history.run(..., with_payments=True) 读取 first_visit_at 且输出零 PII。
        execute(self.db, "UPDATE archive_visits SET payment_methods = '点评支付' WHERE bill_no = 'B003'")
        execute(self.db, "UPDATE archive_visits SET payment_methods = '抖音团购' WHERE bill_no = 'B004'")
        psql = FakePsql(context)
        summary = history.run(self.db, "http://unused", "boss", "pw", "salon-dev-db-55432", psql=psql, client=FakeHistoryClient(), with_payments=True)
        self.assertEqual(summary["counts"]["new_member_cohort"], 1)
        self.assertEqual(summary["counts"]["walkin_customer_rows"], 7)
        self.assertEqual(summary["counts"]["groupbuy_deal_rows"], 2)
        self.assertEqual(summary["counts"]["coupon_redemption_rows"], 2)
        self.assertIn("DELETE FROM import_batch_records", psql.scripts[0])
        text = history.format_summary(summary)
        for secret in ("老板甲", "张岩", "C001", CUSTOMER):
            self.assertNotIn(secret, text)

    def test_read_bills_reads_payment_methods_and_cli_with_payments_flag(self):
        execute(self.db, "UPDATE archive_visits SET payment_methods = '支付宝' WHERE bill_no = 'B101'")
        execute(self.db, "UPDATE archive_visits SET payment_methods = '现金' WHERE bill_no = 'B104'")
        execute(self.db, "UPDATE archive_visits SET payment_methods = '点评支付' WHERE bill_no = 'B003'")
        execute(self.db, "UPDATE archive_visits SET payment_methods = '抖音团购' WHERE bill_no = 'B004'")
        bills = self.read()
        by_no = {b["bill_no"]: b for b in bills}
        self.assertEqual(by_no["B101"]["payment_methods"], "支付宝")
        self.assertEqual(by_no["B104"]["payment_methods"], "现金")

        # 默认模式：不写收款/客次/业绩，不写散客/团购
        code, _out, _err, psql_default = self.run_cli()
        self.assertEqual(code, 0)
        for forbidden in ("order_payments", "guest_visits", "performance_entries", "groupbuy_deals", "coupon_redemptions"):
            self.assertNotIn(forbidden, psql_default.scripts[0])

        # --with-payments 模式：写入散客、团购核销、收款/客次/业绩，零 PII，不碰卡流水
        code, out_paid, _err, psql_paid = self.run_cli("--with-payments")
        self.assertEqual(code, 0)
        script = psql_paid.scripts[0]
        for expected in (
            "INSERT INTO customers", "INSERT INTO groupbuy_deals", "INSERT INTO coupon_redemptions",
            "INSERT INTO order_payments", "UPDATE coupon_redemptions", "INSERT INTO guest_visits",
            "INSERT INTO performance_entries", "'groupbuy'", "'meituan'", "'douyin'", "'alipay'", "'cash'",
        ):
            self.assertIn(expected, script)
        for forbidden in ("card_ledger", "card_count_ledger"):
            self.assertNotIn(forbidden, script)
        for expected in ("payment_rows", "walkin_customer_rows", "coupon_redemption_rows"):
            self.assertIn(expected, out_paid)
        for secret in ("老板甲", "张岩", "C001", CUSTOMER):
            self.assertNotIn(secret, out_paid)

    def test_dev_sh_rejects_with_payments_without_visits(self):
        import subprocess
        dev_sh = Path(__file__).resolve().parent / "dev.sh"
        for argv in (["reset", "--with-payments"], ["reset", "--real", "--with-payments"]):
            with self.subTest(argv=argv):
                done = subprocess.run(["bash", str(dev_sh), *argv], capture_output=True, text=True, check=False)
                self.assertEqual(done.returncode, 2)
                self.assertIn("--with-payments", done.stderr)
                self.assertIn("--visits", done.stderr)


def revisit_detail(run_id="run-1", status="closed"):
    call = {"id": "t1", "name": "assign_revisit", "arguments": json.dumps({"staff_id": "s1", "customer_id": "c1", "reason": "lapsed", "script": "好久没来了，约个时间吧"}, ensure_ascii=False)}
    return {
        "run": {"id": run_id, "status": status},
        "events": [{"kind": "periodic_due", "status": "done", "payload": {"periodic_key": "revisit_list"}}],
        "steps": [
            {"role": "assistant", "text": "", "tool_calls": [call]},
            {"role": "tool", "text": "已记下", "tool_call_id": "t1", "tool_calls": []},
        ],
    }


OVERVIEW = {
    "c1": {"customer": {"name": "顾客甲"}, "last_visit_date": "2026-08-01", "cycle_days": 30, "overdue_days": 20, "days_since_last_visit": 50,
           "stored_balance": "0.00", "count_remaining": 0, "last_visit_staff": [{"name": "张岩"}]},
    "c2": {"customer": {"name": "顾客乙"}, "last_visit_date": "2026-10-20", "cycle_days": 25, "overdue_days": 3, "days_since_last_visit": 28,
           "stored_balance": "300.00", "count_remaining": 2, "last_visit_staff": [{"name": "李锦"}]},
}


class FakeListsClient:
    """假后端：按登录账号区分老板和员工；list_ai_runs 在设置改过之后才出现新运行。"""

    def __init__(self, state, who="boss"):
        self.state = state
        self.who = who

    def login(self, account, password):
        self.who = account
        return {}

    def op(self, name, payload=None):
        payload = payload or {}
        state = self.state
        state["calls"].append((name, payload))
        if name == "get_settings":
            return {"business_date": "2026-12-02", "settings": [{"key": "ai_revisit_list_at", "is_default": state.get("original") is None, "value": state.get("original") or "09:30"}]}
        if name == "change_setting":
            if state.get("fail_restore") and state["changes"]:
                raise state["fail_restore"]
            state["changes"].append(payload)
            return {}
        if name == "list_ai_runs":
            runs = [{"id": "old", "status": "closed"}]
            if state["changes"] and not state.get("never"):
                runs.append({"id": "run-1", "status": "closed"})
            return {"runs": runs}
        if name == "get_ai_run":
            if payload["id"] == "old":
                events = []
                if state.get("today_run"):
                    events = [{"kind": "periodic_due", "status": "done", "created_at": "2026-12-02T02:00:00Z", "payload": {"periodic_key": "revisit_list"}}]
                return {"run": {"id": "old", "status": "closed"}, "events": events, "steps": []}
            return revisit_detail()
        if name == "list_staff":
            return {"staff": [{"id": "s1", "name": "张岩", "active": True}, {"id": "s2", "name": "李锦", "active": True}, {"id": "s0", "name": "老板甲", "active": True}]}
        if name == "list_customer_overview":
            if "customer_id" in payload:
                return {"items": [OVERVIEW[payload["customer_id"]]], "total": 1}
            if payload["segment"] == "due":
                return {"items": [OVERVIEW["c1"]], "total": 1}
            return {"items": [OVERVIEW["c2"]], "total": 1}
        if name == "list_my_revisits":
            if self.who == "emp1":
                return {"items": [{"customer_id": "c2", "customer_name": "顾客乙", "reason": "card_balance", "script": "卡里还有次数", "status": "open", "reaction": None}]}
            return {"items": []}
        raise AssertionError(name)


class AIListsTests(unittest.TestCase):
    def setUp(self):
        self.tmp = TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.root = Path(self.tmp.name)
        accounts = [{"number": "8", "name": "张岩", "account": "emp1", "password": "pw"}]
        self.accounts = self.root / "accounts.json"
        self.accounts.write_text(json.dumps(accounts, ensure_ascii=False), encoding="utf-8")
        self.state = {"calls": [], "changes": [], "original": None}
        patcher = mock.patch.object(ai_lists, "dev_roots", lambda: [self.root.resolve()])
        patcher.start()
        self.addCleanup(patcher.stop)

    def factory(self, api):
        return FakeListsClient(self.state)

    def now(self):
        return datetime(2026, 12, 2, 10, 0, 20, tzinfo=ai_lists.SHANGHAI)

    def test_trigger_sets_next_minute_polls_and_restores_default(self):
        fake = FakeReal()
        client = FakeListsClient(self.state)
        details, notes, failed = ai_lists.trigger(client, "http://unused", 5, now_fn=self.now, sleep=fake.sleep, monotonic=fake.now)
        self.assertEqual([d["run"]["id"] for d in details], ["run-1"])
        self.assertEqual(notes, [])
        self.assertIsNone(failed)
        self.assertEqual(self.state["changes"][0], {"key": "ai_revisit_list_at", "value": "10:01", "effective_from": "2026-12-02"})
        self.assertEqual(self.state["changes"][-1], {"key": "ai_revisit_list_at", "value": None, "effective_from": "2026-12-02"})

    def test_trigger_restores_custom_value_on_timeout(self):
        self.state["original"] = "08:15"
        self.state["never"] = True
        fake = FakeReal()
        client = FakeListsClient(self.state)
        with self.assertRaises(RuntimeError) as caught:
            ai_lists.trigger(client, "http://unused", 1, now_fn=self.now, sleep=fake.sleep, monotonic=fake.now)
        self.assertIn("AI_AGENT=on", str(caught.exception))
        self.assertIn("每个营业日只能触发一次", str(caught.exception))
        self.assertEqual(self.state["changes"][-1]["value"], "08:15")

    def test_trigger_refuses_too_close_to_midnight_without_touching_settings(self):
        late = lambda: datetime(2026, 12, 2, 23, 55, 0, tzinfo=ai_lists.SHANGHAI)
        with self.assertRaises(RuntimeError) as caught:
            ai_lists.trigger(FakeListsClient(self.state), "http://unused", 10, now_fn=late, sleep=lambda s: None)
        self.assertIn("午夜", str(caught.exception))
        self.assertEqual(self.state["changes"], [])

    def test_trigger_refuses_when_todays_list_already_ran(self):
        self.state["today_run"] = True
        with self.assertRaises(RuntimeError) as caught:
            ai_lists.trigger(FakeListsClient(self.state), "http://unused", 5, now_fn=self.now, sleep=lambda s: None)
        self.assertIn("每个营业日只能触发一次", str(caught.exception))
        self.assertEqual(self.state["changes"], [])

    def test_restore_failure_is_reported_loudly_and_exits_nonzero(self):
        self.state["original"] = "08:15"
        self.state["fail_restore"] = RuntimeError("连不上")
        fake = FakeReal()
        err = io.StringIO()
        with contextlib.redirect_stderr(err):
            details, notes, failed = ai_lists.trigger(FakeListsClient(self.state), "http://unused", 5, now_fn=self.now, sleep=fake.sleep, monotonic=fake.now)
        self.assertEqual(failed, {"value": "08:15"})
        self.assertIn("08:15", err.getvalue())
        self.assertIn("手工改回", notes[-1])
        trigger = lambda client, api, wait: ([revisit_detail()], notes, failed)
        stdout, err2 = io.StringIO(), io.StringIO()
        with mock.patch.object(ai_lists, "Client", self.factory), mock.patch.object(ai_lists, "trigger", trigger), contextlib.redirect_stdout(stdout), contextlib.redirect_stderr(err2):
            code = main(["ai-lists", "--api", "http://unused", "--account", "boss", "--password", "pw", "--out", str(self.root / "out2"), "--accounts-file", str(self.accounts)])
        self.assertEqual(code, 1, err2.getvalue())
        self.assertEqual(json.loads(stdout.getvalue())["restore_failed"], {"value": "08:15"})

    def test_restore_catches_keyboard_interrupt_and_rereads_business_date(self):
        self.state["fail_restore"] = KeyboardInterrupt()
        self.state["changes"].append({"changed": "earlier"})
        notes = []
        with contextlib.redirect_stderr(io.StringIO()):
            failed = ai_lists.restore(FakeListsClient(self.state), "09:00", True, notes)
        self.assertEqual(failed, {"value": "09:00"})
        self.assertTrue(any(c[0] == "get_settings" for c in self.state["calls"]))

    def test_out_must_be_under_dev_dir(self):
        with self.assertRaises(RuntimeError) as caught:
            ai_lists.run("http://unused", "boss", "pw", self.root.parent / "elsewhere", self.accounts, client_factory=self.factory, trigger_fn=lambda *a: ([], [], None))
        self.assertIn(".dev", str(caught.exception))

    def test_failed_revisit_run_and_missing_evidence_are_reported(self):
        failed = revisit_detail()
        failed["run"]["last_error"] = "模型超时"
        self.assertIn("模型超时", ai_lists.revisit_failures([failed])[0])
        detail = revisit_detail()
        detail["steps"][0]["tool_calls"][0]["arguments"] = json.dumps({"staff_id": "s1", "customer_id": "c9", "reason": "lapsed", "script": "x"})
        client = FakeListsClient(self.state)
        client.state["calls"] = []
        original = client.op

        def op(name, payload=None):
            if name == "list_customer_overview" and (payload or {}).get("customer_id") == "c9":
                return {"items": []}
            return original(name, payload)

        client.op = op
        rows = ai_lists.ai_rows(client, [detail], {"s1": "张岩"}, {}, 10)
        self.assertEqual(rows[0][4], ai_lists.MISSING_EVIDENCE)

    def test_four_lists_each_row_has_reason_evidence_and_blank_label(self):
        out = self.root / "out"
        trigger = lambda client, api, wait: ([revisit_detail()], [], None)
        summary = ai_lists.run(
            "http://unused", "boss", "pw", out, self.accounts, client_factory=self.factory, trigger_fn=trigger
        )
        self.assertEqual(summary["rows"], {"AI 回访清单": 1, "该回来了": 1, "卡里有余额": 1, "交给负责员工的提醒": 1})
        self.assertEqual(summary["staff_without_account"], 1)
        self.assertEqual(summary["evidence_missing"], 0)
        self.assertIsNone(summary["restore_failed"])
        sheets = read_workbook(out / "ai-lists.xlsx")
        self.assertEqual(list(sheets), list(ai_lists.LISTS))
        for name in ai_lists.LISTS:
            header, row = sheets[name][0], sheets[name][1]
            self.assertEqual(header, ai_lists.HEADERS)
            self.assertEqual(header[-1], "对 / 不该提 / 漏了谁")
            self.assertNotEqual(row[0], "")
            self.assertNotEqual(row[2], "")  # AI 给的理由
            self.assertNotEqual(row[4], "")  # 上次到店日
            self.assertNotEqual(row[8], "")  # 负责员工
            self.assertEqual(row[-1], "")
        ai_row = sheets["AI 回访清单"][1]
        self.assertEqual(ai_row[0], "顾客甲")
        self.assertIn("好久没来：好久没来了，约个时间吧", ai_row[2])
        self.assertEqual(ai_row[3], "已记下")
        self.assertEqual(ai_row[8], "张岩")
        self.assertIn("超出平时间隔 20 天", sheets["该回来了"][1][2])
        self.assertIn("没有「快用完」的线", sheets["卡里有余额"][1][2])
        self.assertEqual(sheets["卡里有余额"][1][6:8], ["300.00", "2"])
        self.assertEqual(sheets["交给负责员工的提醒"][1][8], "张岩")
        csv_rows = list(csv.reader((out / "ai-lists.csv").read_text(encoding="utf-8-sig").splitlines()))
        self.assertEqual(csv_rows[0], ai_lists.HEADERS)
        self.assertEqual(len(csv_rows), 5)

    def test_cli_no_trigger_reads_existing_runs(self):
        out = self.root / "out"
        err = io.StringIO()
        stdout = io.StringIO()
        with mock.patch.object(ai_lists, "Client", self.factory), contextlib.redirect_stdout(stdout), contextlib.redirect_stderr(err):
            code = main(["ai-lists", "--api", "http://unused", "--account", "boss", "--password", "pw", "--out", str(out),
                         "--accounts-file", str(self.accounts), "--no-trigger"])
        self.assertEqual(code, 0, err.getvalue())
        self.assertEqual(self.state["changes"], [])
        self.assertEqual(json.loads(stdout.getvalue())["revisit_runs"], 0)


class LoadState(RehearsalState):
    """压测测试用后端：在彩排后端上加顾客搜索、轮牌查询、可刷的卡，并让调用串行（内存后端不是线程安全的）。"""

    def __init__(self, clock, real):
        super().__init__(clock, real)
        self.lock = threading.Lock()
        self.counts = {}
        self.fail_op = None
        self.fail_error = None
        self.cards["card-L1"] = {"principal": Decimal("5000"), "bonus": Decimal("0"), "card_type": "无折扣卡"}
        self.cards_available = True

    def handle_as(self, account, operation, payload):
        with self.lock:
            self.counts[operation] = self.counts.get(operation, 0) + 1
            if operation == self.fail_op:
                raise self.fail_error
            if operation == "create_groupbuy_deal":
                deal = super().handle_as(account, operation, payload)
                deal["store_price"] = format(Decimal(deal["store_price"]) - Decimal("10"), "f")  # 等级价差：团购只抵标价
                return deal
            if operation == "search_customers":
                return {"items": [{"id": "cust-L1", "name": "压测甲", "phone": "13900139000", "phone_masked": False}]}
            if operation == "list_customer_cards" and payload["customer_id"] == "cust-L1":
                return {"items": [] if not self.cards_available else [{"id": "card-L1", "status": "active", "kind": "stored_value", "principal": "5000.00", "bonus": "0.00"}]}
            if operation == "get_rotation":
                return {"entries": []}
            return super().handle_as(account, operation, payload)


class LoadtestTests(unittest.TestCase):
    def setUp(self):
        self.tmp = TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.root = Path(self.tmp.name)
        self.db = self.root / "fixture.sqlite"
        fixture.build_fixture(self.db, rehearsal=True)
        self.scheme = Path(__file__).resolve().parent / "mgj" / "replay-scheme.example.json"
        busy = []
        for index, (minute, methods) in enumerate(
            [(0, [("卡金", "60.00")]), (2, [("卡金", "60.00")]), (4, [("卡金", "60.00")]),
             (7, [("点评支付", "88.00")]), (9, [("抖音团购", "88.00")]), (14, [("现金", "70.00")])]
        ):
            busy.append(
                {
                    "bill_no": "LT%03d" % index, "occurred_at": "2026-10-10 18:%02d:00" % minute,
                    "customer_kind": "会员" if methods[0][0] == "卡金" else "散客", "customer_id": "C001" if methods[0][0] == "卡金" else "",
                    "gender": "男", "card_type": "无折扣卡", "items": "洗吹-造型 ¥60、护理 ¥28" if index == 0 else "洗吹-造型 ¥60",
                    "staff": "洗吹-造型：张岩", "designated": 0, "payments": methods,
                }
            )
        # 18:30 的单在窗口之外。
        busy.append({**busy[0], "bill_no": "LT099", "occurred_at": "2026-10-10 18:30:00", "payments": [("现金", "70.00")], "customer_kind": "散客", "customer_id": ""})
        conn = sqlite3.connect(self.db)
        fixture.insert_bills(conn, busy, first_index=100)
        conn.commit()
        conn.close()

    def new_state(self):
        real = FakeReal()
        clock = rehearse.SimClock(rehearse.parse_clock("2026-10-10 09:00:00"), 1, real.now, real.sleep)
        return LoadState(clock, real)

    def smoke(self, **kwargs):
        return self.smoke_with(self.new_state(), **kwargs)

    def smoke_with(self, state, **kwargs):
        state.fail_op = kwargs.pop("fail_op", None)
        state.fail_error = kwargs.pop("fail_error", None)
        calls = []

        def probe():
            calls.append(1)
            return (7 + len(calls) % 3, 1 if len(calls) == 2 else 0, 3 if len(calls) < 4 else 4, 100)

        client = RehearsalClient(state)
        result = loadtest.run(
            self.db, kwargs.pop("api", "http://localhost:8080"), "boss", "pw", self.scheme, self.root / "out",
            factor=2000, duration=0.02, workers=4, client_factory=lambda api: client, probe=kwargs.pop("probe", probe), sample_interval=0.05, stats_flush=0,
            fetch_clock=lambda api: (_ for _ in ()).throw(RuntimeError("no clock")), **kwargs,
        )
        return result, state

    def test_peak_window_is_the_busiest_fifteen_minutes(self):
        peak = loadtest.peak_from_archive(self.db)
        self.assertEqual(peak["window_start"], "2026-10-10T18:00:00+08:00")
        self.assertEqual(peak["counts"], {"open_order": 6, "add_order_item": 7, "checkout": 6, "groupbuy_redeem": 2})
        self.assertEqual(peak["mix"], {"card": 3, "groupbuy": 2, "direct": 1})
        self.assertEqual(peak["platforms"], {"点评支付": 1, "抖音团购": 1})
        self.assertEqual(peak["hourly"]["checkout"]["18"], 7)
        self.assertEqual(peak["hourly"]["groupbuy_redeem"]["18"], 2)
        out = io.StringIO()
        with contextlib.redirect_stdout(out):
            main(["loadtest", "--db", str(self.db), "--peak-only"])
        printed = json.loads(out.getvalue())
        self.assertEqual(printed["counts"]["checkout"], 6)
        self.assertNotIn("合成顾客", out.getvalue())

    def test_unparseable_times_are_counted_and_too_many_abort(self):
        self.assertEqual(loadtest.peak_from_archive(self.db)["bills_unparsed_time"], 0)
        execute(self.db, "UPDATE archive_visits SET occurred_at = '时间不详' WHERE bill_no = 'LT099'")
        peak = loadtest.peak_from_archive(self.db)
        self.assertEqual((peak["bills_unparsed_time"], peak["counts"]["checkout"]), (1, 6))
        execute(self.db, "UPDATE archive_visits SET occurred_at = '时间不详'")
        with self.assertRaisesRegex(RuntimeError, "时间解析不了.*HH:MM:SS"):
            loadtest.peak_from_archive(self.db)

    def test_percentiles_use_nearest_rank(self):
        values = list(range(1, 101))
        self.assertEqual([loadtest.percentile(values, q) for q in (0.5, 0.95, 0.99)], [50, 95, 99])
        self.assertEqual(loadtest.percentile([10, 20, 30, 40], 0.5), 20)
        self.assertIsNone(loadtest.percentile([], 0.5))
        ticks = iter(range(0, 1000))
        recorder = loadtest.Recorder(clock=lambda: next(ticks) / 1000.0)

        class Echo:
            def op(self, name, payload=None):
                return {}

        timed = loadtest.TimedClient(Echo(), recorder)
        for _ in range(3):
            timed.op("x")
        row = loadtest.summarize(recorder.samples["x"])
        self.assertEqual((row["count"], row["errors"], row["p50"], row["max"]), (3, 0, 1.0, 1.0))

    def test_smoke_hits_every_endpoint_and_writes_reports(self):
        result, state = self.smoke()
        for name in ("open_order", "add_order_item", "preview_checkout", "checkout_orders", "redeem_coupon",
                     "link_coupon_order", "search_customers", "get_rotation"):
            self.assertGreater(result["endpoints"][name]["count"], 0, name)
            self.assertEqual(result["endpoints"][name]["errors"], 0, name)
        self.assertEqual(result["bills"]["failed"], 0)
        self.assertEqual(result["endpoints"]["open_order"]["count"], result["bills"]["planned"])
        self.assertEqual(result["endpoints"]["get_rotation"]["count"], result["bills"]["planned"] * 10)
        db = result["database"]
        self.assertGreaterEqual(db["samples"], 2)
        self.assertEqual(db["connections_peak"], 9)
        self.assertEqual(db["lock_waiting_max"], 1)
        self.assertEqual(db["deadlocks_before"], 3)
        self.assertEqual(db["deadlocks_delta"], 1)
        self.assertTrue((self.root / "out" / "loadtest.json").exists())
        text = (self.root / "out" / "loadtest.md").read_text(encoding="utf-8")
        self.assertIn("dev.sh reset --real", text)
        self.assertEqual(result["slow_endpoints"], [])
        # 团购单：假后端的团购额比应收少 10 元，差额现付补上。
        groupbuy_orders = {c["payload"]["order_id"] for c in state.calls if c["op"] == "link_coupon_order"}
        self.assertTrue(groupbuy_orders)
        for call in state.calls:
            if call["op"] == "checkout_orders":
                entry = call["payload"]["orders"][0]
                if entry["order_id"] in groupbuy_orders:
                    self.assertEqual(entry["payments"], [{"method": "cash", "amount": "10.00"}])
        self.assertEqual(sum(result["bills"]["by_kind_actual"].values()), result["bills"]["planned"])
        self.assertEqual(result["bills"]["card_fallback"], 0)

    def test_report_masks_customers_staff_and_phones(self):
        error = ApiError(500, "internal error 顾客 压测甲 员工 张岩 手机 13900139000 / 139-0013-9000 / 139 0013 9000")
        result, _state = self.smoke(fail_op="get_rotation", fail_error=error)
        self.assertGreater(result["internal_errors"], 0)
        self.assertEqual(result["client_timeouts"], 0)
        self.assertGreater(result["bills"]["failed"], 0)
        raw = (self.root / "out" / "loadtest.json").read_text(encoding="utf-8")
        text = (self.root / "out" / "loadtest.md").read_text(encoding="utf-8")
        for report in (raw, text):
            for secret in ("压测甲", "张岩", "13900139000", "139-0013-9000", "139 0013 9000", "合成顾客"):
                self.assertNotIn(secret, report)
        self.assertIn("[顾客]", raw)
        self.assertIn("[手机号]", raw)
        self.assertIn("500 internal error", text)

    def test_timeouts_are_counted_and_one_kind_failing_leaves_the_rest(self):
        # 只让团购核销超时：团购单整单失败，卡单和现付单照常结账。
        result, state = self.smoke(fail_op="redeem_coupon", fail_error=ApiError(0, "timed out"))
        self.assertGreater(result["client_timeouts"], 0)
        self.assertEqual(result["internal_errors"], 0)
        groupbuy = result["bills"]["by_kind_actual"]["groupbuy"]
        self.assertEqual(result["bills"]["failed"], groupbuy)
        self.assertEqual(result["endpoints"]["checkout_orders"]["count"], result["bills"]["planned"] - groupbuy)
        self.assertEqual(result["endpoints"]["checkout_orders"]["errors"], 0)

    def test_unreachable_database_probe_stops_before_any_load(self):
        def broken():
            raise RuntimeError("no such container")

        with self.assertRaisesRegex(RuntimeError, "容器 salon-dev-db-test"):
            self.smoke(probe=broken, db_container="salon-dev-db-test")
        self.assertFalse((self.root / "out" / "loadtest.json").exists())

    def test_card_bills_fall_back_to_cash_without_cards(self):
        state = self.new_state()
        state.cards_available = False
        result, _ = self.smoke_with(state)
        self.assertEqual(result["bills"]["by_kind_actual"].get("card", 0), 0)
        self.assertGreater(result["bills"]["card_fallback"], 0)

    def test_ties_pick_the_latest_window_and_the_right_end_is_open(self):
        db = self.root / "ties.sqlite"
        fixture.build_fixture(db, rehearsal=True)
        base = loadtest.peak_from_archive(db)["counts"]["checkout"]

        def cluster(tag, day, minutes):
            return [
                {"bill_no": "%s%02d" % (tag, i), "occurred_at": "%s %s:00" % (day, m), "customer_kind": "散客", "customer_id": "",
                 "gender": "男", "card_type": "", "items": "洗吹-造型 ¥60", "staff": "洗吹-造型：张岩", "designated": 0,
                 "payments": [("现金", "60.00")]}
                for i, m in enumerate(minutes)
            ]

        conn = sqlite3.connect(db)
        early = ["12:00", "12:02", "12:04", "12:06", "12:08", "12:10", "12:12", "12:14"]
        bills = cluster("TA", "2026-09-01", early) + cluster("TB", "2026-09-02", early)
        # 间隔恰好 15 分钟的两张单不在同一个窗口（右端点不含）。
        bills += cluster("TC", "2026-09-03", ["12:00", "12:15", "12:30"])
        fixture.insert_bills(conn, bills, first_index=500)
        conn.commit()
        conn.close()
        peak = loadtest.peak_from_archive(db)
        self.assertEqual(peak["counts"]["checkout"], 8)
        self.assertGreater(8, base)
        self.assertEqual(peak["window_start"], "2026-09-02T12:00:00+08:00")

    def test_non_local_api_is_refused(self):
        for api in ("https://salon.example.com", "http://10.0.0.5:8080", "http://localhost@evil.example:80", "localhost:8080"):
            with self.subTest(api=api):
                with self.assertRaisesRegex(ValueError, "本机"):
                    self.smoke(api=api)
        loadtest.check_local("http://127.0.0.1:8080")
        loadtest.check_local("http://localhost:8080")
        self.assertFalse((self.root / "out").exists())


if __name__ == "__main__":
    unittest.main()
