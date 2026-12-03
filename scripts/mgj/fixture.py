"""构造与美管加存档同名表、列和取值的合成 SQLite，供测试和本地冒烟使用。"""

import sqlite3
from pathlib import Path

SCHEMA = """
CREATE TABLE archive_members (
    customer_id TEXT PRIMARY KEY,
    name TEXT,
    mobile TEXT,
    gender TEXT,
    current_points INTEGER,
    remark TEXT
);
CREATE TABLE archive_member_cards (
    customer_id TEXT,
    card_id TEXT PRIMARY KEY,
    card_name TEXT,
    card_balance NUMERIC,
    gifted_balance NUMERIC,
    card_state TEXT,
    note TEXT
);
CREATE TABLE archive_member_packages (
    customer_id TEXT,
    package_instance_id TEXT PRIMARY KEY,
    item_name TEXT,
    remaining_quantity NUMERIC,
    remaining_amount NUMERIC,
    valid_until TEXT,
    total_quantity NUMERIC
);
CREATE TABLE ep_api_shair_service_item_get (
    itemId INTEGER,
    name TEXT,
    serviceItemPrice TEXT,
    status INTEGER,
    is_latest_copy INTEGER
);
CREATE TABLE ep_discount_rule_get_card_type_and_ori_discount (
    cardTypeName TEXT,
    discount TEXT,
    is_latest_copy INTEGER
);
"""

INDEPENDENT_SCHEMA = """
CREATE TABLE ep_member_get_mem_count (
    value INTEGER,
    is_latest_copy INTEGER,
    capture_id TEXT,
    phone_like TEXT
);
CREATE TABLE ep_report_shop_treat_surplus (
    套餐金总额 NUMERIC,
    普通项目总额 NUMERIC,
    普通项目次数 NUMERIC,
    赠送金总额 NUMERIC,
    赠送项目次数 NUMERIC,
    项目结余总额 NUMERIC,
    项目结余次数 NUMERIC,
    is_latest_copy INTEGER,
    capture_id TEXT,
    phone_like TEXT
);
CREATE TABLE business_card_daily_summary (
    summary_date TEXT,
    ending_card_balance TEXT,
    ending_gift_balance TEXT,
    capture_id TEXT,
    phone_like TEXT
);
"""

PROPOSAL_SCHEMA = """
CREATE TABLE ep_shop_proposal_card_types (
    cardtypename TEXT,
    discount TEXT,
    note TEXT
);
"""

REPLAY_SCHEMA = """
CREATE TABLE archive_visits (
    bill_id TEXT,
    bill_no TEXT,
    occurred_at TEXT,
    source TEXT,
    customer_kind TEXT,
    customer_id TEXT,
    customer_name TEXT,
    mobile TEXT,
    gender TEXT,
    card_type TEXT,
    counted_visit NUMERIC,
    visit_seq NUMERIC,
    items TEXT,
    item_classes TEXT,
    item_count NUMERIC,
    item_amount NUMERIC,
    consume_fee NUMERIC,
    actual_income NUMERIC,
    payment_methods TEXT,
    online_platform TEXT,
    staff TEXT,
    designated NUMERIC,
    designated_staff TEXT,
    main_employee_id TEXT,
    main_employee_name TEXT,
    card_balance_before NUMERIC,
    remark TEXT
);
CREATE TABLE business_transaction_payments (
    capture_id TEXT,
    read_key TEXT,
    source_endpoint TEXT,
    snapshot_status TEXT,
    captured_at TEXT,
    transaction_id TEXT,
    occurred_at TEXT,
    shop_id TEXT,
    customer_label TEXT,
    transaction_amount_displayed TEXT,
    posted_amount_displayed TEXT,
    payment_index NUMERIC,
    payment_method TEXT,
    payment_amount_displayed TEXT,
    source_class TEXT,
    is_cash_fee NUMERIC,
    payment_text TEXT
);
CREATE TABLE business_employee_commission_monthly (
    capture_id TEXT,
    read_key TEXT,
    source_endpoint TEXT,
    captured_at TEXT,
    window_label TEXT,
    is_stale_fallback NUMERIC,
    source_record_id TEXT,
    period_month TEXT,
    employee_label TEXT,
    source_employee_id TEXT,
    employment_status TEXT,
    base_salary TEXT,
    salary_total TEXT,
    item_total TEXT,
    item_commission TEXT,
    card_sales_performance TEXT,
    card_sales_commission TEXT,
    product_performance TEXT,
    product_commission TEXT,
    package_performance TEXT,
    package_commission TEXT,
    annual_card_performance TEXT,
    annual_card_commission TEXT,
    hidden_commission TEXT,
    recruit_commission TEXT
);
CREATE TABLE ep_super_operation_report_search__t3 (
    is_latest_copy INTEGER,
    "员工项目业绩流水·消费时间" TEXT,
    "员工项目业绩流水·流水单号" TEXT,
    "员工项目业绩流水·总业绩" TEXT,
    "员工项目业绩流水·现金类业绩" TEXT,
    "员工项目业绩流水·卡扣业绩" TEXT,
    "员工项目业绩流水·员工姓名" TEXT
);
"""

MEMBERS = [
    ("C001", "张三", "138 0013 1234", "男", 50, "synthetic"),
    ("C002", "李四", "12345", "女", 30, "synthetic"),
    ("C003", "王五", "", "其他", 70, "synthetic"),
    ("C004", "赵六", "13700139999", "", 0, "synthetic"),
    ("C005", "顾客五", "13900130000", "女", 20, "synthetic"),
    ("C006", "顾客六", "13600130000", "男", 0, "synthetic"),
]

CARDS = [
    ("C001", "K001", "储值卡A", 1000.50, 200, "正常", "synthetic"),
    ("C001", "K002", "储值卡A", 5569.5999999, 0, "正常", "synthetic"),
    ("C002", "K003", "剪发次卡50-70", 500, 50, "正常", "synthetic"),
    ("C002", "K004", "无折扣卡", 0, 0, "正常", "synthetic"),
    ("C005", "K005", "储值卡A", 0, 0, "来源状态 0/失效标记 1", "synthetic"),
    ("C006", "K007", "零折卡", 0, 0, "正常", "synthetic"),
    ("C006", "K008", "十折卡", 0, 0, "正常", "synthetic"),
]

ORPHAN_CARD = ("C999", "K006", "储值卡A", 10, 0, "正常", "synthetic")

PACKAGES = [
    ("C001", "100", "1002-洗吹-造型", 3, 300, "2030-01-31", 10),
    ("C001", "101", "1002-洗吹-造型", 2, 100, "2030-02-30", 10),
    ("C001", "102", "1002-洗吹-造型", 1, 0, "2030-03-01", 10),
    ("C001", "400", "1002-洗吹-造型", 0, 0, "2030-01-31", 10),
    ("C002", "200", "9999-套餐专属项目", 2, 80, "2031-12-31", 5),
    ("C006", "300", "1003-护理", 2, None, "", 5),
]

ITEMS = [
    (1002, "洗吹-造型", '{"price": 120}', 1, 1),
    (1003, "护理", '{"price": "88.00"}', 1, 1),
    (1004, "剪发", '{"price": 5569.5999999}', 1, 1),
    (1004, "剪发旧", '{"price": 1}', 0, 0),
    (1005, "剪发", '{"price": 5569.5999999}', 1, 1),
]

DISCOUNTS = [
    ("储值卡A", "8.5", 1),
    ("储值卡A", "9", 0),
    ("剪发次卡50-70", "5", 1),
    ("零折卡", "0", 1),
    ("十折卡", "10", 1),
]

REPLAY_MONTH = "2026-09"

REPLAY_STAFF = [
    ("8 号 首席 [张岩]", "294.00", "100.00", "0.00", "0.00"),
    ("21 号 助理 [李锦]", "292.00", "50.00", "0.00", "0.00"),
    ("9 号 总监 [浩宇]", "288.00", "80.00", "300.00", "30.00"),
]

REPLAY_BILLS = [
    {
        "bill_no": "B001",
        "occurred_at": "2026-09-01 10:00:00",
        "customer_kind": "会员",
        "customer_id": "C001",
        "gender": "男",
        "card_type": "无折扣卡",
        "items": "洗吹-造型 ¥60、护理 ¥50",
        "staff": "护理：张岩(指定)、李锦；洗吹-造型：张岩",
        "designated": 1,
        "payments": [("卡金", "60.00"), ("赠金", "50.00")],
    },
    {
        "bill_no": "B002",
        "occurred_at": "2026-09-02 10:00:00",
        "customer_kind": "散客",
        "customer_id": "G002",
        "gender": "女",
        "card_type": "",
        "items": "剪发 ¥70",
        "staff": "剪发：张岩(指定)",
        "designated": 1,
        "payments": [("微信支付", "70.00")],
    },
    {
        "bill_no": "B003",
        "occurred_at": "2026-09-03 10:00:00",
        "customer_kind": "散客",
        "customer_id": "G003",
        "gender": "男",
        "card_type": "",
        "items": "洗吹-造型 ¥80",
        "staff": "洗吹-造型：浩宇",
        "designated": 0,
        "payments": [("点评支付", "80.00")],
    },
    {
        "bill_no": "B004",
        "occurred_at": "2026-09-04 10:00:00",
        "customer_kind": "散客",
        "customer_id": "G004",
        "gender": "女",
        "card_type": "",
        "items": "护理 ¥88",
        "staff": "护理：李锦",
        "designated": 0,
        "payments": [("抖音团购", "88.00")],
    },
    {
        "bill_no": "B005",
        "occurred_at": "2026-09-05 10:00:00",
        "customer_kind": "散客",
        "customer_id": "G005",
        "gender": "男",
        "card_type": "",
        "items": "洗吹-造型 ¥30、洗吹-造型 ¥40",
        "staff": "洗吹-造型：张岩、李锦；洗吹-造型：浩宇",
        "designated": 0,
        "payments": [("现金", "70.00")],
    },
    {
        "bill_no": "B006",
        "occurred_at": "2026-09-06 10:00:00",
        "customer_kind": "散客",
        "customer_id": "G006",
        "gender": "其他",
        "card_type": "",
        "items": "洗吹-造型 ¥68、护理 ¥88",
        "staff": "洗吹-造型：浩宇；护理：张岩、李锦",
        "designated": 0,
        "payments": [("支付宝", "156.00")],
    },
    {
        "bill_no": "B007",
        "occurred_at": "2026-09-07 10:00:00",
        "customer_kind": "散客",
        "customer_id": "G007",
        "gender": "男",
        "card_type": "",
        "items": "剪发 ¥100",
        "staff": "剪发：浩宇",
        "designated": 0,
        "payments": [("银联", "100.00")],
    },
    {
        "bill_no": "B008",
        "occurred_at": "2026-09-08 10:00:00",
        "customer_kind": "散客",
        "customer_id": "G008",
        "gender": "女",
        "card_type": "",
        "items": "护理 ¥60",
        "staff": "护理：李锦",
        "designated": 0,
        "payments": [("微信支付", "0.00"), ("现金", "60.00")],
    },
    {
        "bill_no": "B009",
        "occurred_at": "2026-09-09 10:00:00",
        "customer_kind": "会员",
        "customer_id": "C001",
        "gender": "男",
        "card_type": "无折扣卡",
        "items": "护理 ¥30",
        "staff": "护理：张岩",
        "designated": 0,
        "payments": [("卡金", "30.00")],
    },
    {
        "bill_no": "B010",
        "occurred_at": "2026-09-10 10:00:00",
        "customer_kind": "会员",
        "customer_id": "C001",
        "gender": "男",
        "card_type": "储值卡A",
        "items": "洗吹-造型 ¥50、护理 ¥60",
        "staff": "洗吹-造型：张岩；护理：李锦",
        "designated": 0,
        "payments": [("卡金", "80.00"), ("赠金", "30.00")],
    },
]

REPLAY_PERFORMANCE = [
    ("B001", "2026-09-01", "张岩", "85.00", "0.00", "85.00"),
    ("B001", "2026-09-01", "李锦", "25.00", "0.00", "25.00"),
    ("B002", "2026-09-02", "张岩", "70.00", "70.00", "0.00"),
    ("B003", "2026-09-03", "浩宇", "80.00", "0.00", "0.00"),
    ("B004", "2026-09-04", "李锦", "88.00", "0.00", "0.00"),
    ("B005", "2026-09-05", "张岩", "15.00", "15.00", "0.00"),
    ("B005", "2026-09-05", "李锦", "15.00", "15.00", "0.00"),
    ("B005", "2026-09-05", "浩宇", "40.00", "40.00", "0.00"),
    ("B006", "2026-09-06", "浩宇", "68.00", "68.00", "0.00"),
    ("B006", "2026-09-06", "张岩", "44.00", "44.00", "0.00"),
    ("B006", "2026-09-06", "李锦", "44.00", "44.00", "0.00"),
    ("B007", "2026-09-07", "浩宇", "100.00", "100.00", "0.00"),
    ("B008", "2026-09-08", "李锦", "60.00", "60.00", "0.00"),
    ("B009", "2026-09-09", "张岩", "30.00", "0.00", "30.00"),
    ("B010", "2026-09-10", "张岩", "50.00", "0.00", "50.00"),
    ("B010", "2026-09-10", "李锦", "60.00", "0.00", "60.00"),
]


REAL_SCHEMA = """
CREATE TABLE snapshot (capture_id INTEGER PRIMARY KEY, read_key TEXT, captured_at TEXT);
CREATE TABLE business_customers (customer_id TEXT, name TEXT, shop_name TEXT);
CREATE TABLE ep_api_shair_customer_source (
    id INTEGER, status INTEGER, sourceName TEXT, is_latest_copy INTEGER
);
CREATE TABLE ep_employee_employee_info (
    "编号" TEXT, "姓名" TEXT, "级别" TEXT, "入职日期" TEXT, "状态" TEXT, is_latest_copy INTEGER
);
CREATE TABLE archive_employees (
    employee_id TEXT PRIMARY KEY, name TEXT, employee_number TEXT, duty TEXT, joined_at TEXT
);
CREATE TABLE archive_departed_employees (
    employee_id TEXT PRIMARY KEY, name TEXT, deletion_level TEXT, deletion_number TEXT
);
CREATE TABLE ep_service_item_set_get_service_item_class_list (
    id INTEGER, name TEXT, classid INTEGER, shopId INTEGER, classType INTEGER,
    serviceItems TEXT, is_latest_copy INTEGER
);
"""

REAL_STORE_NAMES = [("C001", "合成美发店"), ("C002", "合成美发店"), ("C003", "别的店")]
REAL_SOURCES = [(1, 1, "抖音", 1), (2, 1, "朋友介绍", 1), (3, 0, "旧来源", 1), (4, 1, "抖音", 0)]
# 来源名对不上任何启用来源的顾客也要算进 unmatched。
REAL_MEMBER_SOURCES = {"C001": "抖音", "C002": "朋友介绍", "C004": "旧来源", "C005": "不存在的来源"}
REAL_MEMBER_BIRTHDAYS = {"C001": "1990-01-02", "C002": "1991-03-04"}
REAL_EMPLOYEE_INFO = [
    ("8", "测试甲", "首席", "2020-01-01", "在职", 1),
    ("21", "测试乙", "助理", "2022-02-02", "在职", 1),
    ("9", "测试丙", "总监", "2021-03-03", "在职", 1),
    ("8", "测试甲", "旧级别", "2020-01-01", "在职", 0),
]
# 老板丁的编号 1 与开发库里老板的 001 同号，不另建。
REAL_ACTIVE = [
    ("e8", "测试甲", "8", "设计师", "2020-01-01"),
    ("e21", "测试乙", "21", "洗护师", "2022-02-02"),
    ("e9", "测试丙", "9", "设计师", "2021-03-03"),
    ("e1", "老板丁", "1", "设计师", "2019-01-01"),
]
REAL_DEPARTED = [("d1", "离职戊", "首席", "5"), ("d2", None, None, None)]
REAL_CATEGORIES = [
    (11, "烫发", 11, 1, 1, '[{"itemId": 1002, "name": "洗吹-造型"}]', 1),
    (12, "洗护", 12, 1, 1, '[{"itemId": 1003, "name": "护理"}]', 1),
    (13, "空类", 13, 1, 1, "[]", 1),
    (14, "商品类", 14, 1, 2, '[{"itemId": 1004, "name": "剪发"}]', 1),
    (15, "旧烫发", 11, 1, 1, "[]", 0),
]


def add_real_tables(conn):
    """门店名、员工、岗位、级别、项目分类、顾客来源和抓取时间的合成数据。"""
    conn.executescript(REAL_SCHEMA)
    conn.executemany("INSERT INTO snapshot VALUES (?,?,?)", [(1, "k1", "2026-10-15 14:07:00"), (2, "k2", "2026-10-16 09:30:00")])
    conn.executemany("INSERT INTO business_customers VALUES (?,?,?)", [(c, "合成姓名", shop) for c, shop in REAL_STORE_NAMES])
    conn.executemany("INSERT INTO ep_api_shair_customer_source VALUES (?,?,?,?)", REAL_SOURCES)
    conn.executemany("INSERT INTO ep_employee_employee_info VALUES (?,?,?,?,?,?)", REAL_EMPLOYEE_INFO)
    conn.executemany("INSERT INTO archive_employees VALUES (?,?,?,?,?)", REAL_ACTIVE)
    conn.executemany("INSERT INTO archive_departed_employees VALUES (?,?,?,?)", REAL_DEPARTED)
    conn.executemany("INSERT INTO ep_service_item_set_get_service_item_class_list VALUES (?,?,?,?,?,?,?)", REAL_CATEGORIES)
    conn.execute("ALTER TABLE archive_members ADD COLUMN source_name TEXT")
    conn.execute("ALTER TABLE archive_members ADD COLUMN birthday TEXT")
    for customer_id, name in REAL_MEMBER_SOURCES.items():
        conn.execute("UPDATE archive_members SET source_name = ? WHERE customer_id = ?", (name, customer_id))
    for customer_id, birthday in REAL_MEMBER_BIRTHDAYS.items():
        conn.execute("UPDATE archive_members SET birthday = ? WHERE customer_id = ?", (birthday, customer_id))


def insert_bills(conn, bills, first_index=1):
    """把合成单据和支付行写进 archive_visits 和 business_transaction_payments。"""
    visits = []
    payments = []
    for index, bill in enumerate(bills, start=first_index):
        visits.append(
            (
                "bill-" + bill["bill_no"],
                bill["bill_no"],
                bill["occurred_at"],
                "synthetic",
                bill["customer_kind"],
                bill["customer_id"],
                "合成顾客",
                "",
                bill["gender"],
                bill["card_type"],
                1,
                index,
                bill["items"],
                "",
                0,
                0,
                0,
                0,
                "",
                "",
                bill["staff"],
                bill["designated"],
                "",
                "",
                "",
                0,
                "synthetic",
            )
        )
        for payment_index, (method, amount) in enumerate(bill["payments"], start=1):
            payments.append(
                (
                    "cap-" + bill["bill_no"],
                    "read-" + bill["bill_no"],
                    "synthetic",
                    "ok",
                    bill["occurred_at"],
                    bill["bill_no"],
                    bill["occurred_at"],
                    "shop",
                    "",
                    amount,
                    amount,
                    payment_index,
                    method,
                    amount,
                    "",
                    0,
                    method,
                )
            )
    conn.executemany(
        "INSERT INTO archive_visits VALUES (" + ",".join("?" for _ in range(27)) + ")",
        visits,
    )
    conn.executemany(
        "INSERT INTO business_transaction_payments VALUES ("
        + ",".join("?" for _ in range(17))
        + ")",
        payments,
    )


REHEARSAL_DATE = "2026-10-10"
REHEARSAL_BILLS = [
    {
        "bill_no": "R001",
        "occurred_at": "2026-10-10 10:30",  # 真实存档 92% 的时刻没有秒
        "customer_kind": "会员",
        "customer_id": "C001",
        "gender": "男",
        "card_type": "无折扣卡",
        "items": "洗吹-造型 ¥60",
        "staff": "洗吹-造型：张岩(指定)",
        "designated": 1,
        "payments": [("卡金", "60.00")],
    },
    {
        "bill_no": "R002",
        "occurred_at": "2026-10-10 11:20",
        "customer_kind": "散客",
        "customer_id": "G101",
        "gender": "女",
        "card_type": "",
        "items": "护理 ¥88",
        "staff": "护理：李锦",
        "designated": 0,
        "payments": [("抖音团购", "88.00")],
    },
    {
        "bill_no": "R003",
        "occurred_at": "2026-10-10 15:40:00",
        "customer_kind": "散客",
        "customer_id": "G102",
        "gender": "男",
        "card_type": "",
        "items": "剪发 ¥70",
        "staff": "剪发：浩宇",
        "designated": 0,
        "payments": [("微信支付", "70.00")],
    },
]
# 周五两张单：单数比周六多也不能被挑成默认彩排日。
REHEARSAL_WEEKDAY_BILLS = [
    {**REHEARSAL_BILLS[2], "bill_no": "R901", "occurred_at": "2026-10-09 10:00:00"},
    {**REHEARSAL_BILLS[2], "bill_no": "R902", "occurred_at": "2026-10-09 11:00:00"},
    {**REHEARSAL_BILLS[2], "bill_no": "R903", "occurred_at": "2026-10-09 12:00:00"},
    {**REHEARSAL_BILLS[2], "bill_no": "R904", "occurred_at": "2026-10-09 13:00:00"},
]
# 开卡和充值事件：金额含赠送，实收是本金。
REHEARSAL_VALUE_EVENTS = [
    ("C002", "合成顾客", "2026-10-10 12:00:00", "开卡", "V001", "bill-V001", "储值卡A", 600.0, 500.0, 0.0, 0.0, "现金", "synthetic"),
    ("C001", "合成顾客", "2026-10-10 14:00", "充值", "V002", "bill-V002", "储值卡A", 300.0, 300.0, 1000.5, 200.0, "微信支付", "synthetic"),
    ("C001", "合成顾客", "2026-10-09 14:00:00", "充值", "V003", "bill-V003", "储值卡A", 100.0, 100.0, 1000.5, 200.0, "现金", "synthetic"),
]

VALUE_EVENTS_SCHEMA = """
CREATE TABLE archive_member_value_events (customer_id TEXT, customer_name TEXT, occurred_at TEXT, event_type TEXT,
  bill_no TEXT, bill_id TEXT, card_type TEXT, amount REAL, actual_income REAL, card_balance_before REAL,
  gifted_balance_before REAL, payment_methods TEXT, source TEXT);
"""


def add_rehearsal_day(conn):
    """加一个周六营业日（3 张单、1 次开卡、1 次充值）和一个单数更多的周五，供彩排测试。"""
    conn.executescript(VALUE_EVENTS_SCHEMA)
    insert_bills(conn, REHEARSAL_BILLS + REHEARSAL_WEEKDAY_BILLS, first_index=100)
    conn.executemany(
        "INSERT INTO archive_member_value_events VALUES (" + ",".join("?" for _ in range(13)) + ")",
        REHEARSAL_VALUE_EVENTS,
    )


def build_fixture(path, force=False, orphan=False, independent=True, proposal=True, real=False, rehearsal=False):
    """写出合成 SQLite；已存在路径只有 force 时才覆盖。"""
    path = Path(path)
    if path.exists():
        if not force:
            raise FileExistsError(f"fixture 已存在：{path}；如需覆盖请加 --force")
        path.unlink()
    path.parent.mkdir(parents=True, exist_ok=True)
    conn = sqlite3.connect(path)
    try:
        conn.executescript(SCHEMA)
        if proposal:
            conn.executescript(PROPOSAL_SCHEMA)
        if independent:
            conn.executescript(INDEPENDENT_SCHEMA)
            conn.execute(
                "INSERT INTO ep_member_get_mem_count VALUES (999, 0, 'cap-old', '13900000000')"
            )
            conn.execute(
                "INSERT INTO ep_member_get_mem_count VALUES (20, 1, 'cap-new', '13800131234')"
            )
            conn.execute(
                "INSERT INTO ep_report_shop_treat_surplus VALUES (1, 2, 3, 4, 5, 6, 7, 0, 'cap-old', '13900000000')"
            )
            conn.execute(
                "INSERT INTO ep_report_shop_treat_surplus VALUES (1000, 2000, 7, 200, 3, 3000, 10, 1, 'cap-new', '13800131234')"
            )
            conn.execute(
                "INSERT INTO business_card_daily_summary VALUES ('2026-01-01', '100.00', '10.00', 'cap-old', '13900000000')"
            )
            conn.execute(
                "INSERT INTO business_card_daily_summary VALUES ('2026-02-01', '7070.10', '250.00', 'cap-new', '13800131234')"
            )
        conn.executemany("INSERT INTO archive_members VALUES (?,?,?,?,?,?)", MEMBERS)
        cards = list(CARDS)
        if orphan:
            cards.append(ORPHAN_CARD)
        conn.executemany("INSERT INTO archive_member_cards VALUES (?,?,?,?,?,?,?)", cards)
        conn.executemany("INSERT INTO archive_member_packages VALUES (?,?,?,?,?,?,?)", PACKAGES)
        conn.executemany("INSERT INTO ep_api_shair_service_item_get VALUES (?,?,?,?,?)", ITEMS)
        conn.executemany(
            "INSERT INTO ep_discount_rule_get_card_type_and_ori_discount VALUES (?,?,?)",
            DISCOUNTS,
        )
        conn.executescript(REPLAY_SCHEMA)
        insert_bills(conn, REPLAY_BILLS)
        conn.executemany(
            'INSERT INTO business_employee_commission_monthly '
            '(period_month, employee_label, item_total, item_commission, '
            'card_sales_performance, card_sales_commission) '
            "VALUES (?,?,?,?,?,?)",
            [
                (REPLAY_MONTH, label, item_total, item, card_perf, card_comm)
                for label, item_total, item, card_perf, card_comm in REPLAY_STAFF
            ],
        )
        conn.executemany(
            'INSERT INTO ep_super_operation_report_search__t3 '
            '(is_latest_copy, "员工项目业绩流水·消费时间", "员工项目业绩流水·流水单号", '
            '"员工项目业绩流水·总业绩", "员工项目业绩流水·现金类业绩", '
            '"员工项目业绩流水·卡扣业绩", "员工项目业绩流水·员工姓名") '
            "VALUES (1,?,?,?,?,?,?)",
            [
                (consumed_at, bill_no, total, cash, card, staff)
                for bill_no, consumed_at, staff, total, cash, card in REPLAY_PERFORMANCE
            ],
        )
        if real:
            add_real_tables(conn)
        if rehearsal:
            add_rehearsal_day(conn)
        conn.commit()
    finally:
        conn.close()
    return path
