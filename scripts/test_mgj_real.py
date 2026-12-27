"""mgj real（dev.sh reset --real 的导入部分）的测试：合成存档加一个模拟后端的 HTTP 桩。

桩模拟后端对这些操作的行为：按编号/名称查重、手机号找到已有顾客、卡号已导入就标「已导入」、
没有手机号的顾客每次都新建。真实后端上的冒烟见 scripts/mgj/README.md。
"""

import contextlib
import hashlib
import io
import json
import os
import stat
import unittest
from pathlib import Path
from tempfile import TemporaryDirectory
from unittest import mock

from mgj import fixture, real
from mgj.__main__ import main
from test_mgj import BaseStubState, parse_multipart_workbook, start_stub_server

PRIVATE_TEXT = ["张三", "李四", "王五", "测试甲", "测试乙", "测试丙", "老板丁", "离职戊", "合成姓名"]
PRIVATE_PHONES = ["13800131234", "13700139999", "13900130000", "13600130000"]


class RealStub(BaseStubState):
    """内存里的开发库：只实现 real 用到的操作。"""

    DEFAULT_ITEM_EXTRA = {
        "positions": [{"position_id": "pos-x", "required": True, "share_percent": 50}],
        "level_prices": [{"level_id": "lvl-x", "price": "88.00"}],
        "member_prices": [{"card_type_id": "ct-x", "price": "66.00"}],
        "duration_minutes": 30,
    }

    def __init__(self):
        super().__init__()
        self.store_name = "本店"
        self.sources = []
        self.staff = [{
            "id": "staff-boss", "name": "王老板", "number": "001", "active": True,
            "login_account": "boss", "level": None, "position": None,
            "roles": [{"id": "role-老板", "name": "老板"}],
        }]
        self.customers = []
        self.imported_cards = set()
        self.batches = {}
        self.commits = 0
        self.hide_batches = False
        self.error_card_keys = set()
        self.no_cards = False
        self.fail_login_on = None

    def customer_by_phone(self, phone):
        return self._by(self.customers, phone, "phone")

    def preview(self, data):
        sheets = parse_multipart_workbook(data)
        rows = []
        for number, row in enumerate(sheets["顾客"][1:], start=2):
            found = self.customer_by_phone(row[2]) if row[2] else None
            rows.append({
                "sheet": "顾客", "row_number": number, "kind": "customer",
                "source_key": row[0], "name": row[1], "phone": row[2] or None,
                "gender": row[3] or None, "error": None, "entity_id": found["id"] if found else None,
            })
        for sheet, kind in (() if self.no_cards else (("储值卡", "stored_value"), ("次卡套餐", "count_package"))):
            for number, row in enumerate(sheets[sheet][1:], start=2):
                err = "已导入" if row[0] in self.imported_cards else ("别的错误" if row[0] in self.error_card_keys else None)
                rows.append({
                    "sheet": sheet, "row_number": number, "kind": kind, "source_key": row[0],
                    "customer_source_key": row[1], "error": err, "entity_id": None,
                })
        batch = {"id": self._id("batch"), "status": "previewed", "file_name": "import.xlsx", "committed_at": None, "rows": rows}
        self.batches[batch["id"]] = batch
        return self.detail(batch)

    def detail(self, batch):
        return {
            "id": batch["id"], "status": batch["status"],
            "declared": {}, "file": {}, "written": {}, "differences": {}, "rows": batch["rows"],
        }

    def commit(self, batch_id):
        batch = self.batches[batch_id]
        self.commits += 1
        batch["status"] = "committed"
        batch["committed_at"] = "2026-12-02T10:00:%02d" % self.commits
        for row in batch["rows"]:
            if row["kind"] != "customer":
                continue
            found = self.customer_by_phone(row["phone"]) if row["phone"] else None
            if found is None:
                found = {
                    "id": self._id("customer"), "name": row["name"], "phone": row["phone"],
                    "gender": {"男": "male", "女": "female"}.get(row["gender"]),
                    "source": None, "note": "备注样例", "hair_texture": "发质样例",
                    "preferences": None, "dislikes": None,
                }
                self.customers.append(found)
            row["entity_id"] = found["id"]
        for row in batch["rows"]:
            if row["kind"] != "customer" and not row["error"]:
                self.imported_cards.add(row["source_key"])
        return self.detail(batch)

    def op_get_store(self, _):
        return {"id": "store-1", "name": self.store_name}

    def op_rename_store(self, payload):
        self.store_name = payload["name"]
        return self.op_get_store(payload)

    def op_list_customer_sources(self, _):
        return {"items": self.sources}

    def op_create_customer_source(self, payload):
        return self._create_named(self.sources, payload, "source")

    def op_create_staff(self, payload):
        if any(s["number"] == payload["number"] for s in self.staff):
            raise ValueError("员工编号已存在")
        level = self._by(self.levels, payload.get("level_id"))
        position = self._by(self.positions, payload.get("position_id"))
        staff = {
            "id": self._id("staff"), "name": payload["name"], "number": payload["number"],
            "active": True, "login_account": None,
            "level": {"id": level["id"], "name": level["name"]} if level else None,
            "position": {"id": position["id"], "name": position["name"]} if position else None,
            "roles": [r for r in self.roles if r["id"] in payload["role_ids"]],
        }
        self.staff.append(staff)
        return staff

    def op_set_staff_login(self, payload):
        assert len(payload["password"]) >= 8
        self.login_calls = getattr(self, "login_calls", 0) + 1
        if self.login_calls == self.fail_login_on:
            raise ValueError("模拟中途失败")
        staff = self._by(self.staff, payload["staff_id"])
        staff["login_account"] = payload["login_account"]
        return staff

    def op_deactivate_staff(self, payload):
        staff = self._by(self.staff, payload["staff_id"])
        staff["active"] = False
        return staff

    def op_list_import_batches(self, _):
        if self.hide_batches:
            return {"items": []}
        return {"items": [{k: b[k] for k in ("id", "status", "file_name", "committed_at")} for b in self.batches.values()]}

    def op_commit_import(self, payload):
        return self.commit(payload["batch_id"])

    def op_get_import_batch(self, payload):
        return self.detail(self.batches[payload["batch_id"]])

    def op_get_customers(self, payload):
        return {"items": [c for c in self.customers if c["id"] in payload["ids"]]}

    def op_update_customer_profile(self, payload):
        # 整行替换：payload 里没有的字段清空。
        old = self._by(self.customers, payload["id"])
        source = self._by(self.sources, payload.get("source_id"))
        customer = {
            "id": old["id"], "phone": old["phone"],
            **{k: payload.get(k) for k in ("name", "gender", "note", "hair_texture", "preferences", "dislikes")},
            "source": {"id": source["id"], "name": source["name"]} if source else None,
        }
        self.customers[self.customers.index(old)] = customer
        return customer


class RealTests(unittest.TestCase):
    def setUp(self):
        self.temp = TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.dir = Path(self.temp.name)
        self.state = RealStub()
        self.api = start_stub_server(self, self.state)
        self.db = self.dir / "archive.sqlite"
        fixture.build_fixture(self.db, real=True)
        self.accounts = self.dir / "dev" / "real-accounts.json"

    def run_real(self, db=None, out="out"):
        return real.run(db or self.db, self.api, "boss", "pw", self.dir / out, self.accounts)

    def test_first_run_imports_each_kind(self):
        summary = self.run_real()
        state = self.state

        self.assertEqual(summary["captured_at"], "2026-10-16 09:30:00")
        self.assertEqual(summary["missing_sources"], [])

        # 门店名
        self.assertEqual(summary["store"], "renamed")
        self.assertEqual(state.store_name, "合成美发店")

        # 项目分类：商品类（classType 2）和旧副本不导入；项目只归到能对上的两个
        self.assertEqual(
            summary["categories"],
            {"created": 3, "item_assigned": 2, "item_unmatched": 0},
        )
        self.assertEqual({c["name"] for c in state.categories}, {"烫发", "洗护", "空类"})
        by_item = {i["name"]: (i["category"] or {}).get("name") for i in state.items}
        self.assertEqual(by_item["洗吹-造型"], "烫发")
        self.assertEqual(by_item["护理"], "洗护")
        self.assertIsNone(by_item["剪发"])

        # 顾客来源：启用的建，停用的不建，旧副本不算
        self.assertEqual(summary["customer_sources"], {"created": 2, "skipped_inactive": 1})
        self.assertEqual({s["name"] for s in state.sources}, {"抖音", "朋友介绍"})

        # 级别、岗位
        self.assertEqual(summary["levels"], {"created": 3, "existing": 0})
        self.assertEqual({x["name"] for x in state.levels}, {"首席", "助理", "总监"})
        self.assertEqual(summary["positions"], {"created": 2, "existing": 0})
        self.assertEqual({x["name"] for x in state.positions}, {"设计师", "洗护师"})

        # 在职员工：同号老板沿用，不另建，也不动他的账号
        self.assertEqual(
            summary["staff_active"],
            {"created": 3, "existing": 1, "account_created": 3, "account_other": 1},
        )
        by_number = {s["number"]: s for s in state.staff}
        self.assertEqual(by_number["001"]["login_account"], "boss")
        self.assertEqual(by_number["8"]["level"]["name"], "首席")
        self.assertEqual(by_number["8"]["position"]["name"], "设计师")
        self.assertEqual([r["name"] for r in by_number["8"]["roles"]], ["发型师"])
        self.assertEqual([r["name"] for r in by_number["21"]["roles"]], ["助理", "前台"])
        self.assertEqual(by_number["21"]["level"]["name"], "助理")

        # 离职员工：建了再停用；没有姓名的用占位名
        self.assertEqual(
            summary["staff_departed"],
            {"created": 2, "deactivated": 2, "name_unknown": 1},
        )
        self.assertFalse(by_number["Dd1"]["active"])
        self.assertFalse(by_number["Dd2"]["active"])
        self.assertEqual(by_number["Dd1"]["level"]["name"], "首席")

        # 员工账号文件
        rows = json.loads(self.accounts.read_text(encoding="utf-8"))
        self.assertEqual({r["number"] for r in rows}, {"8", "21", "9"})
        self.assertEqual({r["account"] for r in rows}, {"emp8", "emp21", "emp9"})
        self.assertTrue(all(len(r["password"]) >= 8 for r in rows))
        self.assertEqual(len({r["password"] for r in rows}), 3)
        self.assertEqual(stat.S_IMODE(self.accounts.stat().st_mode), 0o600)

        # 顾客、卡、来源：已导入；来源按名称填，停用来源和不存在的来源对不上
        self.assertEqual(summary["customers"]["import"], "committed")
        self.assertEqual(summary["customers"]["extract"]["members"], 6)
        self.assertEqual(summary["customers"]["source"], {"unmatched": 2, "set": 2})
        sources = {c["source"]["name"] for c in state.customers if c["source"]}
        self.assertEqual(sources, {"抖音", "朋友介绍"})
        self.assertEqual(state.commits, 1)

        # 对不上、系统没有字段的保持默认并计数
        self.assertEqual(summary["unsupported"]["employee_joined_date"], 4)
        self.assertEqual(summary["unsupported"]["customer_birthday"], 2)

    def test_level_name_drops_button_text(self):
        self.assertEqual(real.level_name("1 首席 修改级别 调店 离职 2 添加此工位 3 添加此工位"), "首席")
        self.assertEqual(real.level_name("1 添加此工位 2 助理 修改级别 调店 离职"), "助理")
        self.assertEqual(real.level_name("总监"), "总监")
        self.assertEqual(real.level_name(None), "")

    def test_items_without_positions_get_main_and_helper(self):
        self.state.DEFAULT_ITEM_EXTRA = {**RealStub.DEFAULT_ITEM_EXTRA, "positions": []}
        self.run_real()
        names = {p["id"]: p["name"] for p in self.state.positions}
        for item in self.state.items:
            self.assertEqual(
                [(names[p["position_id"]], p["required"]) for p in item["positions"]],
                [("设计师", True), ("洗护师", False)],
            )

    def test_second_run_creates_nothing_again(self):
        first = self.run_real()
        before = json.loads(json.dumps(self.state.__dict__, default=str))
        account_file = self.accounts.read_text(encoding="utf-8")
        second = self.run_real(out="out2")

        self.assertEqual(second["store"], "unchanged")
        self.assertEqual(second["catalog"]["created"], 0)
        self.assertEqual(second["catalog"]["existing"], first["catalog"]["created"])
        self.assertEqual(second["categories"].get("created", 0), 0)
        self.assertEqual(second["categories"].get("item_assigned", 0), 0)
        self.assertEqual(second["customer_sources"], {"existing": 2, "skipped_inactive": 1})
        self.assertEqual(second["levels"], {"created": 0, "existing": 3})
        self.assertEqual(second["positions"], {"created": 0, "existing": 2})
        self.assertEqual(
            second["staff_active"],
            {"existing": 4, "account_existing": 3, "account_other": 1},
        )
        self.assertEqual(second["staff_departed"], {"existing": 2, "name_unknown": 1})
        self.assertEqual(second["customers"]["import"], "already_imported")
        self.assertEqual(second["customers"]["source"].get("set", 0), 0)

        state = self.state
        for key in ("items", "card_types", "categories", "sources", "levels", "positions", "staff", "customers"):
            self.assertEqual(json.loads(json.dumps(getattr(state, key))), before[key], key)
        self.assertEqual(state.commits, 1)
        self.assertEqual(self.accounts.read_text(encoding="utf-8"), account_file)

    def test_rerun_after_account_file_lost_resets_only_that_account(self):
        self.run_real()
        self.accounts.unlink()
        # 账号已存在但密码文件丢了：不静默重置，单独计数。
        summary = self.run_real(out="out3")
        self.assertEqual(summary["staff_active"]["account_no_password"], 3)
        self.assertFalse(self.accounts.exists())

    def test_plain_fixture_without_real_tables_keeps_defaults(self):
        plain = self.dir / "plain.sqlite"
        fixture.build_fixture(plain)
        summary = self.run_real(db=plain)
        self.assertEqual(summary["store"], "kept_default")
        self.assertEqual(
            set(summary["missing_sources"]),
            {
                "store_name",
                "employee_levels",
                "active_employees",
                "departed_employees",
                "customer_sources",
                "item_categories",
                "member_source_name",
            },
        )
        self.assertEqual(self.state.store_name, "本店")
        self.assertEqual(len(self.state.staff), 1)
        self.assertEqual(summary["customers"]["import"], "committed")
        self.assertEqual(summary["captured_at"], "未知")

    def test_archive_is_not_modified(self):
        before = hashlib.sha256(self.db.read_bytes()).hexdigest()
        self.run_real()
        self.assertEqual(hashlib.sha256(self.db.read_bytes()).hexdigest(), before)
        self.assertEqual({p.name for p in self.dir.glob("archive.sqlite*")}, {"archive.sqlite"})

    def test_partly_imported_preview_stops_before_commit(self):
        self.run_real()
        self.state.hide_batches = True
        self.state.imported_cards.discard("K001")
        with self.assertRaises(RuntimeError) as caught:
            self.run_real(out="out4")
        self.assertIn("部分卡已导入", str(caught.exception))
        self.assertEqual(self.state.commits, 1)

    def test_card_row_with_other_error_does_not_break_rerun(self):
        self.state.error_card_keys = {"K001"}
        self.state.hide_batches = True  # 只走预览判据，不借批次记录
        self.run_real()
        second = self.run_real(out="out5")
        self.assertEqual(second["customers"]["import"], "already_imported")
        self.assertEqual(self.state.commits, 1)

    def test_no_card_rows_rerun_does_not_duplicate_customers(self):
        self.state.no_cards = True
        self.run_real()
        count = len(self.state.customers)
        self.assertEqual(count, 6)
        second = self.run_real(out="out6")
        self.assertEqual(second["customers"]["import"], "already_imported")
        self.assertEqual(len(self.state.customers), count)
        self.assertEqual(self.state.commits, 1)

    def test_fresh_database_imports_again(self):
        self.run_real()
        self.state.batches.clear()  # 模拟 reset 清库
        self.state.customers.clear()
        self.state.imported_cards.clear()
        again = self.run_real(out="out7")
        self.assertEqual(again["customers"]["import"], "committed")
        self.assertEqual(self.state.commits, 2)

    def test_full_row_updates_keep_item_and_customer_fields(self):
        self.run_real()
        categorized = [i for i in self.state.items if i["category"]]
        self.assertEqual(len(categorized), 2)
        for item in categorized:
            self.assertEqual(len(item["positions"]), 1)
            self.assertEqual(len(item["level_prices"]), 1)
            self.assertEqual(len(item["member_prices"]), 1)
            self.assertEqual(item["duration_minutes"], 30)
        with_source = [c for c in self.state.customers if c["source"]]
        self.assertEqual(len(with_source), 2)
        for customer in with_source:
            self.assertEqual(customer["note"], "备注样例")
            self.assertEqual(customer["hair_texture"], "发质样例")

    def test_accounts_file_keeps_passwords_when_run_fails_midway(self):
        self.state.fail_login_on = 2
        with self.assertRaises(Exception):
            self.run_real()
        rows = json.loads(self.accounts.read_text(encoding="utf-8"))
        self.assertEqual(len(rows), 1)
        self.assertTrue(len(rows[0]["password"]) >= 8)
        self.assertEqual(stat.S_IMODE(self.accounts.stat().st_mode), 0o600)

    def test_output_has_no_names_or_phones(self):
        out, err = io.StringIO(), io.StringIO()
        argv = [
            "real", "--db", str(self.db), "--api", self.api, "--account", "boss",
            "--password", "pw", "--out", str(self.dir / "cli"), "--accounts-out", str(self.accounts),
        ]
        with contextlib.redirect_stdout(out), contextlib.redirect_stderr(err):
            code = main(argv)
        self.assertEqual(code, 0, err.getvalue())
        text = out.getvalue() + err.getvalue()
        report = (self.dir / "cli" / "real-report.json").read_text(encoding="utf-8")
        report += (self.dir / "cli" / "import-report.md").read_text(encoding="utf-8")
        for secret in PRIVATE_TEXT + PRIVATE_PHONES:
            self.assertNotIn(secret, text)
            self.assertNotIn(secret, report)
        self.assertIn("存档抓取时间：2026-10-16 09:30:00", text)

    def test_missing_archive_exits_nonzero_with_path(self):
        missing = self.dir / "nope.sqlite"
        for extra in ([], ["--check-archive"]):
            err = io.StringIO()
            with contextlib.redirect_stderr(err), contextlib.redirect_stdout(io.StringIO()):
                code = main(["real", "--db", str(missing)] + extra)
            self.assertEqual(code, 1)
            self.assertIn(str(missing), err.getvalue())
            self.assertIn("不会退回假数据", err.getvalue())
        self.assertFalse(missing.exists())

    def test_default_archive_resolution(self):
        with mock.patch.dict(os.environ, {"MGJ_ARCHIVE": "/x/y.sqlite"}):
            self.assertEqual(real.default_archive(), Path("/x/y.sqlite"))
        env = {k: v for k, v in os.environ.items() if k != "MGJ_ARCHIVE"}
        path = real.default_archive(env)
        self.assertEqual(path.parts[-4:], ("nice-salon", "mgj-cli", "data", "readable.sqlite"))


if __name__ == "__main__":
    unittest.main()
