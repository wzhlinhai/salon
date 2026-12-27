"""把存档里本店的基础资料一次导入开发库（dev.sh reset --real）。

只经后端 HTTP 业务操作写数据；存档只读打开。输出和报告只写条数，不写顾客或员工姓名、手机号。
"""

import json
import os
import re
import secrets
import sqlite3
from collections import Counter
from pathlib import Path

from . import extract, load, seed
from .client import Client, item_update_payload

DEFAULT_ARCHIVE_PARTS = ("nice-salon", "mgj-cli", "data", "readable.sqlite")
NAME_LIMIT = 20
ASSISTANT_ROLE = "助理"
FRONT_ROLE = "前台"
STYLIST_ROLE = "发型师"
INACTIVE_SOURCE_STATUS = {"0", "停用", "禁用", "false", "False", "disabled"}
ACCOUNT_PATTERN = re.compile(r"[^A-Za-z0-9_.@-]")

VIEW_SOURCES = "ep_api_shair_customer_source"
VIEW_EMPLOYEE_INFO = "ep_employee_employee_info"
VIEW_CATEGORIES = "ep_service_item_set_get_service_item_class_list"
VIEW_ITEMS = "ep_api_shair_service_item_get"


def default_archive(env=None):
    """MGJ_ARCHIVE，没有就用主仓库（git common dir 的上一级）旁边的 nice-salon 存档。"""
    env = os.environ if env is None else env
    chosen = env.get("MGJ_ARCHIVE")
    if chosen:
        return Path(chosen)
    here = Path(__file__).resolve().parent
    base = extract.git_common_root(here) or here.parent.parent
    return base.parent.joinpath(*DEFAULT_ARCHIVE_PARTS)


def check_archive(path):
    """存档不存在就报错并写明路径，不退回假数据。"""
    path = Path(path)
    if not path.is_file():
        raise RuntimeError(
            f"存档不存在：{path}（用 MGJ_ARCHIVE 指向美管加 readable.sqlite；不会退回假数据）"
        )
    return path


def _text(value):
    return extract._text(value).strip()


def _short(value):
    return _text(value)[:NAME_LIMIT]


def level_name(value):
    """员工页的「级别」是整格文字，连着旁边的按钮：「1 首席 修改级别 调店 离职 2 添加此工位」。只留「修改级别」前面那个词。"""
    text = _text(value)
    found = re.search(r"(\S+)\s+修改级别", text)
    return found.group(1) if found else text


def _view(conn, name):
    """读取 ep_* 视图的最新副本，每行一个 dict；视图不存在返回 None。"""
    columns = extract._columns(conn, name)
    if columns is None:
        return None
    where = " WHERE is_latest_copy = 1" if "is_latest_copy" in columns else ""
    cursor = conn.execute(f'SELECT * FROM "{name}"{where}')
    names = [column[0] for column in cursor.description]
    return [dict(zip(names, row)) for row in cursor.fetchall()]


def _pick(row, *keys):
    for key in keys:
        if key in row and _text(row[key]) != "":
            return row[key]
    return None


def capture_time(conn):
    """最近一次抓取时间；没有 snapshot 表时退到整理库的构建时间。"""
    for sql in (
        "SELECT max(captured_at) FROM snapshot",
        "SELECT max(built_at) FROM build",
    ):
        try:
            row = conn.execute(sql).fetchone()
        except sqlite3.OperationalError:
            continue
        if row and row[0]:
            return str(row[0])
    return "未知"


def store_name(conn):
    """顾客档案里最常出现的所属门店名；没有就返回 None。"""
    try:
        rows = conn.execute(
            "SELECT shop_name, count(*) FROM business_customers "
            "WHERE shop_name IS NOT NULL AND trim(shop_name) <> '' "
            "GROUP BY shop_name ORDER BY count(*) DESC, shop_name"
        ).fetchall()
    except sqlite3.OperationalError:
        return None
    return _text(rows[0][0]) if rows else None


def read_archive(conn):
    """把基础资料从存档读成内存结构；缺的来源记入 missing。"""
    data = {"missing": [], "captured_at": capture_time(conn), "store_name": store_name(conn)}
    if data["store_name"] is None:
        data["missing"].append("store_name")

    levels = {}
    info_rows = _view(conn, VIEW_EMPLOYEE_INFO)
    if info_rows is None:
        data["missing"].append("employee_levels")
    else:
        for row in info_rows:
            number = _text(_pick(row, "编号"))
            if number:
                levels[number] = level_name(_pick(row, "级别"))
    data["levels_by_number"] = levels

    active = []
    if extract._has_table(conn, "archive_employees"):
        for employee_id, name, number, duty, joined in conn.execute(
            "SELECT employee_id, name, employee_number, duty, joined_at "
            "FROM archive_employees ORDER BY CAST(employee_number AS INTEGER), employee_number"
        ):
            number = extract._id_text(number)
            if number == "" or _text(name) == "":
                data.setdefault("employee_unusable", 0)
                data["employee_unusable"] += 1
                continue
            active.append(
                {
                    "number": number,
                    "name": _text(name),
                    "duty": _text(duty),
                    "level": levels.get(number, ""),
                    "joined": _text(joined),
                }
            )
    else:
        data["missing"].append("active_employees")
    data["active"] = active

    departed = []
    if extract._has_table(conn, "archive_departed_employees"):
        for employee_id, name, level in conn.execute(
            "SELECT employee_id, name, deletion_level FROM archive_departed_employees "
            "ORDER BY employee_id"
        ):
            employee_id = extract._id_text(employee_id)
            if employee_id == "":
                continue
            departed.append(
                {
                    "number": ("D" + employee_id)[:20],
                    "name": _text(name) or ("离职员工" + employee_id),
                    "level": _text(level),
                    "named": _text(name) != "",
                }
            )
    else:
        data["missing"].append("departed_employees")
    data["departed"] = departed

    sources = []
    source_rows = _view(conn, VIEW_SOURCES)
    if source_rows is None:
        data["missing"].append("customer_sources")
    else:
        for row in source_rows:
            name = _text(_pick(row, "sourceName", "name"))
            if name:
                status = _text(row.get("status"))
                sources.append({"name": name, "active": status not in INACTIVE_SOURCE_STATUS})
    data["sources"] = sources

    data["categories"] = _read_categories(conn, data)
    data["customer_sources"] = _customer_sources(conn, data)
    data["birthdays"] = _count_non_empty(conn, "archive_members", "birthday")
    return data


def _count_non_empty(conn, table, column):
    columns = extract._columns(conn, table)
    if columns is None or column not in columns:
        return 0
    return conn.execute(
        f'SELECT count(*) FROM "{table}" WHERE "{column}" IS NOT NULL AND trim("{column}") <> \'\''
    ).fetchone()[0]


def _customer_sources(conn, data):
    """顾客来源名：customer_id -> source_name。"""
    columns = extract._columns(conn, "archive_members")
    if columns is None or "source_name" not in columns:
        data["missing"].append("member_source_name")
        return {}
    out = {}
    for customer_id, name in conn.execute(
        "SELECT customer_id, source_name FROM archive_members "
        "WHERE source_name IS NOT NULL AND trim(source_name) <> ''"
    ):
        out[extract._id_text(customer_id)] = _text(name)
    return out


def _item_refs(raw):
    """分类行 serviceItems（JSON 文本或已解析）里每个项目的 (itemId, 名称)。"""
    if isinstance(raw, (str, bytes)):
        try:
            raw = json.loads(raw)
        except ValueError:
            return []
    if not isinstance(raw, list):
        return []
    refs = []
    for entry in raw:
        if not isinstance(entry, dict):
            continue
        item_id = _pick(entry, "itemId", "serviceItemId", "id")
        name = _pick(entry, "name", "itemName", "serviceItemName")
        refs.append((extract._id_text(item_id) if item_id is not None else "", _text(name)))
    return refs


def _read_categories(conn, data):
    """项目分类和项目名到分类名的映射。"""
    rows = _view(conn, VIEW_CATEGORIES)
    if rows is None:
        data["missing"].append("item_categories")
        return {"names": [], "by_item": {}, "unmatched_items": 0}
    names_by_id = {}
    item_rows = _view(conn, VIEW_ITEMS) or []
    for row in item_rows:
        names_by_id[extract._id_text(row.get("itemId"))] = _text(row.get("name"))
    names = []
    by_item = {}
    unmatched = 0
    for row in rows:
        class_type = _text(row.get("classType"))
        if class_type not in ("", "1"):
            continue
        name = _short(_pick(row, "name"))
        if not name or name in names:
            continue
        names.append(name)
        for item_id, item_name in _item_refs(row.get("serviceItems")):
            resolved = names_by_id.get(item_id) or item_name
            resolved = extract._truncate(resolved)
            if resolved:
                by_item.setdefault(resolved, name)
            else:
                unmatched += 1
    return {"names": names, "by_item": by_item, "unmatched_items": unmatched}


def _digits_key(number):
    return number.lstrip("0") if number.isdigit() else number


def _find_staff(existing, number):
    if number in existing:
        return existing[number]
    key = _digits_key(number)
    for other, row in existing.items():
        if _digits_key(other) == key:
            return row
    return None


def _by_name(rows, key="items"):
    return {row["name"]: row for row in (rows.get(key) or [])}


def _role_names_for(person):
    text = person["duty"] + person["level"]
    if "助理" in text or "洗护" in text:
        return [ASSISTANT_ROLE, FRONT_ROLE]
    return [STYLIST_ROLE]


def _import_store(client, data, summary):
    wanted = data["store_name"]
    if not wanted:
        summary["store"] = "kept_default"
        return
    current = client.op("get_store")
    if current.get("name") == wanted[:100]:
        summary["store"] = "unchanged"
        return
    client.op("rename_store", {"name": wanted[:100]})
    summary["store"] = "renamed"


def _import_categories(client, data, summary):
    categories = data["categories"]
    counts = Counter()
    existing = _by_name(client.op("list_item_categories"))
    by_name = {}
    for name in categories["names"]:
        row = existing.get(name)
        if row is None:
            row = client.op("create_item_category", {"name": name, "performance_ratio": 100})
            counts["created"] += 1
        else:
            counts["existing"] += 1
        by_name[name] = row
    items = client.op("list_items").get("items") or []
    for item in items:
        wanted = categories["by_item"].get(item["name"])
        if wanted is None or wanted not in by_name:
            continue
        if item.get("category"):
            counts["item_kept"] += 1
            continue
        client.op("update_item", item_update_payload(item, category_id=by_name[wanted]["id"], keep_category=False))
        counts["item_assigned"] += 1
    counts["item_unmatched"] = categories["unmatched_items"]
    summary["categories"] = dict(counts)


def _import_sources(client, data, summary):
    counts = Counter()
    existing = _by_name(client.op("list_customer_sources"))
    ids = {}
    for source in data["sources"]:
        row = existing.get(source["name"])
        if row is not None:
            counts["existing"] += 1
            ids[source["name"]] = row["id"]
            continue
        if not source["active"]:
            counts["skipped_inactive"] += 1
            continue
        row = client.op("create_customer_source", {"name": source["name"]})
        ids[source["name"]] = row["id"]
        counts["created"] += 1
    summary["customer_sources"] = dict(counts)
    return ids


def _ensure_named(client, list_op, create_op, names):
    """按名称幂等地建级别或岗位，返回名称到编号的映射和 (新建数, 已有数)。"""
    existing = _by_name(client.op(list_op))
    created = 0
    for name in names:
        if name not in existing:
            existing[name] = client.op(create_op, {"name": name})
            created += 1
    return {name: existing[name]["id"] for name in names}, created, len(names) - created


def _random_password():
    return secrets.token_urlsafe(9)


def _load_accounts(path):
    path = Path(path)
    if not path.is_file():
        return {}
    try:
        rows = json.loads(path.read_text(encoding="utf-8"))
    except ValueError:
        return {}
    return {row["number"]: row for row in rows if isinstance(row, dict) and "number" in row}


def _write_accounts(path, accounts):
    path = Path(path)
    path.parent.mkdir(parents=True, exist_ok=True)
    temp = path.with_name(path.name + ".tmp")
    fd = os.open(temp, os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o600)
    with os.fdopen(fd, "w", encoding="utf-8") as target:
        json.dump(sorted(accounts.values(), key=lambda row: row["number"]), target, ensure_ascii=False, indent=2)
        target.write("\n")
    os.replace(temp, path)


def _import_item_positions(client, data, summary):
    """存档的项目没有岗位，开单就选不了做的人：还没设岗位的服务补上「主做（必填）、助理」，和历史单里的做法一致。"""
    duties = Counter(_short(p["duty"]) for p in data["active"] if p["duty"])
    helpers = {_short(p["duty"]) for p in data["active"] if p["duty"] and ASSISTANT_ROLE in _role_names_for(p)}
    main = next((name for name, _ in duties.most_common() if name not in helpers), None)
    helper = next((name for name, _ in duties.most_common() if name in helpers), None)
    counts = Counter()
    if main is None:
        summary["item_positions"] = {"skipped_no_main_position": 1}
        return
    ids = {row["name"]: row["id"] for row in client.op("list_positions")["items"]}
    positions = [{"position_id": ids[main], "required": True, "share_percent": None}]
    if helper is not None:
        positions.append({"position_id": ids[helper], "required": False, "share_percent": None})
    for item in client.op("list_items").get("items") or []:
        if item.get("kind", "service") != "service" or not item.get("active", True):
            continue
        if item.get("positions"):
            counts["existing"] += 1
            continue
        client.op("update_item", item_update_payload(item, positions=positions))
        counts["assigned"] += 1
    summary["item_positions"] = dict(counts)


def _import_staff(client, data, summary, accounts_path):
    roles = {role["name"]: role["id"] for role in client.op("list_roles").get("roles") or []}
    for name in (ASSISTANT_ROLE, FRONT_ROLE, STYLIST_ROLE):
        if name not in roles:
            raise RuntimeError("没有角色 " + name + "；现有角色：" + "、".join(roles))
    level_names = sorted(
        {_short(p["level"]) for p in data["active"] + data["departed"] if p["level"]}
    )
    position_names = sorted({_short(p["duty"]) for p in data["active"] if p["duty"]})
    level_ids, levels_created, levels_existing = _ensure_named(
        client, "list_levels", "create_level", level_names
    )
    position_ids, positions_created, positions_existing = _ensure_named(
        client, "list_positions", "create_position", position_names
    )
    summary["levels"] = {"created": levels_created, "existing": levels_existing}
    summary["positions"] = {"created": positions_created, "existing": positions_existing}

    existing = {row["number"]: row for row in client.op("list_staff").get("staff") or []}
    accounts = _load_accounts(accounts_path)
    staff = Counter()
    for person in data["active"]:
        row = _find_staff(existing, person["number"])
        if row is None:
            payload = {
                "name": person["name"],
                "number": person["number"],
                "role_ids": [roles[name] for name in _role_names_for(person)],
            }
            if person["level"]:
                payload["level_id"] = level_ids[_short(person["level"])]
            if person["duty"]:
                payload["position_id"] = position_ids[_short(person["duty"])]
            row = client.op("create_staff", payload)
            existing[person["number"]] = row
            staff["created"] += 1
        else:
            staff["existing"] += 1
            if not row.get("active", True):
                staff["existing_inactive"] += 1
                continue
        account = "emp" + ACCOUNT_PATTERN.sub("", person["number"])
        current = row.get("login_account")
        kept = accounts.get(person["number"])
        if current == account and kept and kept.get("account") == account:
            staff["account_existing"] += 1
            continue
        if current == account:
            # 账号在，密码文件里没有：不重置，只计数，要重发密码得手工改。
            staff["account_no_password"] += 1
            continue
        if current:
            # 老板或手工设过账号的员工沿用原账号。
            staff["account_other"] += 1
            continue
        password = _random_password()
        client.op(
            "set_staff_login",
            {"staff_id": row["id"], "login_account": account, "password": password},
        )
        accounts[person["number"]] = {
            "number": person["number"],
            "name": person["name"],
            "account": account,
            "password": password,
        }
        staff["account_created"] += 1
        # 每设一个账号就落盘，中途出错已设的密码也不丢。
        _write_accounts(accounts_path, accounts)
    summary["staff_active"] = dict(staff)

    departed = Counter()
    for person in data["departed"]:
        row = existing.get(person["number"])
        if row is None:
            payload = {"name": person["name"], "number": person["number"], "role_ids": []}
            if person["level"]:
                payload["level_id"] = level_ids[_short(person["level"])]
            row = client.op("create_staff", payload)
            existing[person["number"]] = row
            departed["created"] += 1
        else:
            departed["existing"] += 1
        if row.get("active", True):
            client.op("deactivate_staff", {"staff_id": row["id"]})
            departed["deactivated"] += 1
        if not person["named"]:
            departed["name_unknown"] += 1
    summary["staff_departed"] = dict(departed)


def _already_imported(detail):
    """预览里卡行都标了「已导入」，说明这批资料已经导入过。"""
    cards = [
        row
        for row in detail.get("rows") or []
        if row.get("kind") != "customer" and row.get("error") in (None, "", "已导入")
    ]
    if not cards:
        return False
    imported = [row for row in cards if row.get("error") == "已导入"]
    if len(imported) == len(cards):
        return True
    if imported:
        raise RuntimeError("导入预览里部分卡已导入、部分没有；先查清再重跑，不自动提交")
    return False


def _committed_batch(client, file_name):
    """库里最近一个已提交、文件名相同的导入批次 id；没有返回 None。"""
    items = client.op("list_import_batches").get("items") or []
    done = [b for b in items if b.get("status") == "committed" and b.get("file_name") == file_name]
    done.sort(key=lambda b: b.get("committed_at") or "")
    return done[-1]["id"] if done else None


def _import_customers(client, data, report, out, source_ids, summary):
    xlsx_path = Path(out) / "import.xlsx"
    counts = {"extract": report["counts"]}
    # 判据放在后端：这个库里已有提交过的 import.xlsx 批次就不再导入。
    # 库被 reset 清掉后批次随之消失，所以会重新导入；不靠本机标记文件。
    committed = _committed_batch(client, xlsx_path.name)
    if committed:
        detail = client.op("get_import_batch", {"batch_id": committed})
        counts["import"] = "already_imported"
    else:
        preview = client.preview(xlsx_path)
        detail = client.op("get_import_batch", {"batch_id": preview["id"]})
    if not committed and _already_imported(detail):
        counts["import"] = "already_imported"
    elif not committed:
        client.op("commit_import", {"batch_id": preview["id"]})
        detail = client.op("get_import_batch", {"batch_id": preview["id"]})
        counts["import"] = "committed"
    counts["error_rows"] = sum(
        1
        for row in detail.get("rows") or []
        if row.get("error") and row.get("error") != "已导入"
    )
    counts["skipped"] = report["skipped"]
    Path(out).mkdir(parents=True, exist_ok=True)
    (Path(out) / "import-report.md").write_text(load.render(detail, report), encoding="utf-8")
    counts["source"] = _apply_customer_sources(client, data, detail, source_ids)
    summary["customers"] = counts


def _apply_customer_sources(client, data, detail, source_ids):
    """按存档里的来源名给顾客填来源；已是目标来源的不改。"""
    wanted = {}
    unmatched = 0
    for row in detail.get("rows") or []:
        if row.get("kind") != "customer" or row.get("error") or not row.get("entity_id"):
            continue
        name = data["customer_sources"].get(row.get("source_key"))
        if not name:
            continue
        if name in source_ids:
            wanted[row["entity_id"]] = source_ids[name]
        else:
            unmatched += 1
    counts = Counter({"unmatched": unmatched})
    ids = sorted(wanted)
    for start in range(0, len(ids), 200):
        batch = ids[start : start + 200]
        for customer in client.op("get_customers", {"ids": batch}).get("items") or []:
            target = wanted[customer["id"]]
            if (customer.get("source") or {}).get("id") == target:
                counts["existing"] += 1
                continue
            payload = {"id": customer["id"], "source_id": target}
            for key in ("name", "gender", "note", "hair_texture", "preferences", "dislikes"):
                if customer.get(key) is not None:
                    payload[key] = customer[key]
            client.op("update_customer_profile", payload)
            counts["set"] += 1
    return dict(counts)


def run(db_path, api, account, password, out_dir, accounts_path):
    """登录开发库，按存档导入基础资料，返回条数摘要（不含姓名、手机号）。"""
    db_path = check_archive(db_path)
    conn = extract.readonly_connect(db_path)
    try:
        data = read_archive(conn)
    finally:
        conn.close()
    data["db"] = db_path
    client = Client(api)
    client.login(account, password)
    summary = {"captured_at": data["captured_at"], "missing_sources": data["missing"]}
    _import_store(client, data, summary)
    out = Path(out_dir)
    out.mkdir(parents=True, exist_ok=True)

    report = extract.run(db_path, out)
    seeded = seed.run(api, account, password, out / "catalog.json")
    summary["catalog"] = {
        "created": len(seeded["created"]),
        "existing": len(seeded["existing"]),
        "conflicts": len(seeded["conflicts"]),
        "skipped": report["skipped"],
    }
    _import_categories(client, data, summary)
    source_ids = _import_sources(client, data, summary)
    _import_staff(client, data, summary, accounts_path)
    _import_item_positions(client, data, summary)
    _import_customers(client, data, report, out, source_ids, summary)
    summary["unsupported"] = {
        "employee_joined_date": sum(1 for p in data["active"] if p["joined"]),
        "customer_birthday": data["birthdays"],
        "store_settings": "存档没有营业时段等设置的来源，保持默认",
    }
    (out / "real-report.json").write_text(
        json.dumps(summary, ensure_ascii=False, indent=2, sort_keys=True) + "\n", encoding="utf-8"
    )
    return summary


def format_summary(summary):
    """打印用的几行文字；只含条数。"""
    lines = [f"存档抓取时间：{summary['captured_at']}"]
    for key in (
        "store",
        "catalog",
        "categories",
        "customer_sources",
        "levels",
        "positions",
        "staff_active",
        "staff_departed",
        "customers",
        "unsupported",
        "missing_sources",
    ):
        lines.append(f"{key}: {json.dumps(summary.get(key), ensure_ascii=False, sort_keys=True)}")
    return "\n".join(lines)
