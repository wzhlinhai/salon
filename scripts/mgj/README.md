# 美管加存档导入工具（ticket #221 第 1 步）

只用 Python 标准库，把美管加只读存档变成：

1. 门店初始化数据 `catalog.json`（项目 item、卡类型 card type），通过后端 HTTP API 幂等写入；
2. 本店 `dataio` 接受的中间 Excel `import.xlsx`，上传预览、按需提交；
3. 提取报告 `extract-report.json` 和核对报告 `import-report.md`。

## 隐私

工具只以 `file:...?mode=ro` 只读打开传入的 SQLite，不复制、不修改。报告只写条数、金额、卡种/项目名称、工作表名和行号；不写顾客姓名、手机号、来源顾客 ID 或来源卡号。错误行按“工作表 + 行号”举例，不输出接口返回的 `name`、`phone`、`source_key`。测试和本地冒烟只用 `make-fixture` 生成的合成存档。

## 命令

在 `scripts/` 下运行：

```bash
python3 -m mgj extract --db <archive.sqlite> --out <dir>
python3 -m mgj seed --api http://localhost:8080 --account boss --password owner-password --catalog <dir>/catalog.json
python3 -m mgj load --api http://localhost:8080 --account boss --password owner-password --xlsx <dir>/import.xlsx --out <dir> [--commit]
python3 -m mgj replay --db <archive.sqlite> --month 2026-09 --api http://localhost:8080 --account boss --password owner-password --scheme mgj/replay-scheme.example.json --out <dir> [--limit N]
python3 -m mgj make-fixture <fixture.sqlite> [--force] [--orphan] [--no-independent]
python3 -m mgj money-invariants [--db-container <容器名>] [--out <dir>] [--examples 5]
```

`extract` 写 `<dir>/catalog.json`、`<dir>/import.xlsx`、`<dir>/extract-report.json`。`seed` 打印 `{created, existing, conflicts}`。`load` 写 `<dir>/import-report.md`。

## 来源表与列

- `archive_members`：`customer_id, name, mobile, gender, current_points`。
- `archive_member_cards`：`customer_id, card_id, card_name, card_balance, gifted_balance, card_state`。
- `archive_member_packages`：`customer_id, package_instance_id, item_name, remaining_quantity, remaining_amount, valid_until, total_quantity`。
- `ep_api_shair_service_item_get`（`is_latest_copy=1`）：`itemId, name, serviceItemPrice, status`。
- `ep_discount_rule_get_card_type_and_ori_discount`（`is_latest_copy=1`）：`cardTypeName, discount`。
- `ep_shop_proposal_card_types`（可缺）：`cardtypename, discount`，按 distinct 读取，不用 `is_latest_copy`。
- 可选 `ep_member_get_mem_count`：只取 `value`，有 `is_latest_copy` 时只取 1。
- 可选 `ep_report_shop_treat_surplus`：只取 `套餐金总额, 普通项目总额, 普通项目次数, 赠送金总额, 赠送项目次数, 项目结余总额, 项目结余次数`，有 `is_latest_copy` 时只取 1。
- 可选 `business_card_daily_summary`：只取 `summary_date, ending_card_balance, ending_gift_balance`，取 `summary_date` 最大的一行。
- 其他 `ep_*` 视图/列的元数据（`capture_id`、`capture_at`、`phone_like` 等）一律不进入报告。

## 目录决策

### 项目

- 来源项目表的最新副本生成项目：`kind=service`、`discountable=true`、无岗位、无级别价、无会员价（第 2 步再加）。
- 项目名截断到 40 个字符；按截断后的名称去重，先出现的 `itemId` 生效。完全相同的重复名称计入 `duplicate_item_name`；同名但价格不同直接中止提取并指出项目名。
- 套餐引用了项目表里没有的 `itemId` 时，用 `item_name` 第一个 `-` 之后的名称创建项目，价格 `0.00`，每个新项目计一次 `item_from_package_only`。
- `serviceItemPrice` 是 JSON 文本，价格取键 `price`；缺价、负数、NaN/inf 或无法解析时按 `0.00` 并计 `invalid_item_price`，不中止提取。

### 卡类型

- 储值卡卡类型名截断到 40 个字符；截断后两个不同原名相同则中止提取并指出截断名。
- `card_state=正常` 的卡按原样导入；非 `正常` 的卡在本金或赠送金大于 0 时也导入并计 `inactive_card_imported_with_balance`，两项都为 0 才跳过并计 `inactive_card`。
- 每个不同的 `card_name` 生成一个 `stored_value` 卡类型，`validity_kind=none`。
- 折扣率来源依次为：`ep_discount_rule_get_card_type_and_ori_discount`（最新副本）、`ep_shop_proposal_card_types`（distinct）、名称推导。名称匹配 `^([1-9](\.[0-9])?)(折|特惠)?$` 时从开头数字推导并计 `discount_from_name`；仍没有才不设折扣率并计 `card_type_without_discount_rule`。
- 美管加折扣单位是“折”：`5` → 折扣率 `50.00`，`8.5` → `85.00`；`0`、空、`>=10` 都按不设折扣率处理。两个来源或同一来源内同名不同折扣率时中止提取并指出卡类型名。
- 每个有导入套餐的项目生成一个次卡卡类型 `历史次卡-<项目名>`（截断 40 字符），`kind=count`、`validity_kind=none`、一个项目、`paid_count=1`、`gift_count=0`。
- 次卡单次金额取该项目所有导入套餐实例 `remaining_amount / remaining_quantity` 的原始比值中位数，最后只按 `ROUND_HALF_UP` 量化一次到分；没有正的剩余金额时回退到项目价格。

### 中间 Excel

- `顾客`：每条 `archive_members` 一行。手机号先从浮点/文本 `.0` 还原为整数数字，再去掉全部空白；必须匹配 `^1[0-9]{10}$`，否则写空并计 `invalid_phone_blanked`；顾客仍保留。性别只接受 `男`/`女`，其他写空。积分必须是整数，否则写空并计 `invalid_points`。
- `储值卡`：导入的卡一行，`来源卡号=card_id`，金额为 `card_balance`/`gifted_balance`，到期日空。空金额按 0；负金额计 `negative_balance` 并跳过；非空且无法解析、NaN/inf 计 `invalid_balance` 并跳过。顾客的 `current_points` 只写在按 `card_id` 排序的第一张导入卡上；有积分但没有导入卡的顾客计 `points_without_card`，积分合计写入报告的 `points_without_card_total`。
- 顾客不存在于 `archive_members` 的卡仍写出；后端会在预览/提交时报告该行错误。
- `次卡套餐`：`remaining_quantity > 0` 的套餐一行，`来源卡号='P'+package_instance_id`，`卡种=历史次卡-<项目名>`，`项目=项目名`，剩余赠送次数 `0`。数量必须是整数，否则计 `invalid_quantity` 并跳过。
- `valid_until` 为空时写空；非空时必须是 `YYYY-MM-DD`，可带空格或 `T` 分隔的时间部分，否则写空并计 `invalid_date`。
- `remaining_quantity <= 0` 计 `package_used_up`。
- 每张工作表超过 20000 条数据行或生成的 `import.xlsx` 超过 8 MiB 时中止提取并给出明确错误。
- `汇总` 是实际写入文件的行数和金额合计：顾客数、储值卡数、本金合计、赠送金合计、次卡套餐卡数。

金额一律用 `decimal.Decimal` 从数据库文本/数字表示读取，量化到 `0.01`（`ROUND_HALF_UP`），不用浮点做合计。

## 提取报告原因

`extract-report.json` 的 `skipped` 只列非零项，可能包括：

`inactive_card`、`inactive_card_imported_with_balance`、`package_used_up`、`invalid_phone_blanked`、`item_from_package_only`、`card_type_without_discount_rule`、`discount_from_name`、`points_without_card`、`duplicate_item_name`、`invalid_item_price`、`invalid_discount`、`empty_card_name`、`item_without_name`、`empty_package_item_name`、`invalid_points`、`invalid_quantity`、`invalid_balance`、`negative_balance`、`invalid_date`。

## seed

- 登录 `POST /api/auth/login`，之后用 `Authorization: Bearer <token>`。
- 用 `list_items`、`list_card_types` 按名称精确查找；只创建缺失项，不更新已有项。
- 同名项目的 `kind`、`price`、`discountable` 不一致，或同名卡类型的 `kind`、`validity_kind`、折扣率 `discount_percent`、项目/次数/单次金额不一致时，记入 `conflicts`，不调用 `update_*`。
- 第二次运行不应再创建任何东西。

## load

- `POST /api/import/preview`（multipart 字段 `file`），再 `get_import_batch`；带 `--commit` 时调用 `commit_import` 后再次 `get_import_batch`。
- `import-report.md` 含批次 ID/状态、声明/文件/实际写入三组合计、两个差额块、按错误文本分组的错误行（最多 10 个“工作表 + 行号”例子）、提取跳过项、`与美管加门店余额对比`、`与美管加项目结余次数对比`，以及 `mgj_reported` 独立统计。
- 门店余额对比用 `business_card_daily_summary` 最新快照的 `ending_card_balance`/`ending_gift_balance` 对比实际写入本金/赠送金，差额按 Decimal 两位小数显示；项目结余次数对比用 `ep_report_shop_treat_surplus` 的 `项目结余次数`（并列出普通项目次数、赠送项目次数）对比 `package_remaining_total`。来源缺失时显示 `not available`。
- 报告不含任何顾客姓名或手机号。

## 确定性与测试

`import.xlsx` 用 `zipfile` 写最小 OOXML，单元格都是 inline string，ZIP 时间戳固定为 1980-01-01，条目不压缩（ZIP_STORED），两个相同输入产生完全相同的字节。

```bash
python3 -m unittest discover -s scripts -p 'test_*.py'
go test ./internal/dataio/...
```

`scripts/test_mgj.py` 用合成存档覆盖手机号、积分、折扣、中位数、套餐拆分、孤儿卡、确定性和 HTTP 请求；`backend/internal/dataio/mgj_import_test.go` 用 `parseWorkbook` 读取 `testdata/mgj-sample.xlsx`。Python 测试会重新生成该样本并断言字节一致。

`make-fixture` 默认不覆盖已存在的路径，必须显式加 `--force`；这样不会误删上一次的 fixture。

## replay

前提：dev 数据库刚 reset，且第 1 步 `seed` 已写入项目和卡类型。`replay` 会把整月真实服务单
通过 HTTP 重建到**今天的营业日**，再写 `replay-report.md` 和 `replay-result.json`。
没有使用 `paper_date` 补录：提成方案的 `effective_from` 不能早于今天，补录的历史单拿不到提成。
工具要求当天没有挂单、没有已结业绩，期初导入行也没有“已导入”或缺少 `entity_id`；否则
中止并提示 **replay 需要刚 reset 的开发库**。

### 阶段

1. **安装**（按名称幂等）：建岗位 `大工`、`助理`；从 `business_employee_commission_monthly`
   当月 `employee_label` 解析 `<编号> 号 <级别> [<姓名>]`，建级别、员工（级别 `助理` 用岗位
   `助理`，其他用 `大工`）和默认非老板角色 `发型师`。每个项目都补上
   `[大工(必填), 助理(非必填), 助理(非必填)]`，不带岗位比例；同一岗位可以占两个槽位。
   随后按 `scheme.json` 的 `categories` 幂等地建类别并把列出的项目归类，未列出的项目不归类。
   单据员工栏里名字后的括号注释（括号内全是 `已离职`、`推断`，用 `·` 分隔，中英文括号都认，如
   `某某（已离职·推断）`）会先去掉再对应员工；别的括号内容原样保留。单据上有、但当月标签里没有的员工
   （多为离职员工）按名字补建：工号 `LZ` + 姓名 SHA-1 前 8 位（确定性，与标签工号冲突时加后缀）、级别
   `已离职补建`、岗位 `大工`；提成方案按岗位而不按级别计算，所以不影响有标签员工的结果。补建名单写进单月
   报告的「补建员工」一节（含真实姓名，只留本机）；没有补建时报告和结果与以前完全一致。
   先按 `settings` 调 `change_setting`（生效今天），再保存提成方案。
2. **期初余额**：按整月 `archive_visits` 单号和 `business_transaction_payments` 汇总每个
   `(customer_id, card_type)` 的 `卡金`/`赠金`，生成只有这些顾客和储值卡的中间 Excel，
   `preview`、`commit_import`、`get_import_batch` 后按 `source_key → entity_id` 映射。
   顾客名写 `回放顾客<customer_id>`，手机号留空；卡号写 `R<customer_id>-<card_type>`。
3. **逐单回放**：按 `occurred_at` 顺序。`items` 用 `、` 分行，`staff` 用 `；` 分段，按项目名
   出现顺序匹配；第一到第三个员工依次进 slot 1（大工）、slot 2（助理）、slot 3（助理）。
   超过三人记 `too_many_staff`，不回放。每行
   `open_order` → `add_order_item` → 价格不同时 `reprice_order_item`（原因 `美管加回放`）。
   支付：`卡金+赠金` 合并为一笔卡支付；微信/支付宝/现金/银联直接登记；点评支付和抖音团购
   各建一个价格等于金额的团购商品，用假平台核销新券并 `link_coupon_order`，由结账生成
   团购支付。支付合计不等于改价后应收时该单记 `payment_mismatch`。最后 `checkout_orders`；
   卡支付单在关联团购券后用 `preview_checkout {order_id, card_id}` 试算；试算 `net` 与支付
   合计不同时记 `card_discount_mismatch`，不结账。任何单张异常都只记在该单上并继续：
   `ApiError` 记 `api_<状态码>`，其他异常记 `error_<异常类名>`。
   负的支付行按 `invalid_payment_amount` 失败（退款单不回放）。
4. **报告**：逐单记录、支付方式对比、卡本金/赠送金拆分、按员工业绩和提成对比，以及说明段。
   差额一律 `美管加 − 本系统`，全部用 `Decimal`；三张对比表都有合计行。期初某个
   （顾客、卡种）合计出负数时不建卡并计 `negative_opening_balance`。

5. **钱的不变量巡检**：回放结束（含中止）后，对开发库容器只读地跑一遍[钱的不变量](#钱的不变量money-invariants)，
   结果写进 `replay-report.md` 的「钱的不变量」一节和 `replay-result.json` 的 `money_invariants`。
   容器名取 `--db-container`，默认 `salon-dev-db-$DEV_DB_PORT`（55432）；`--no-money-check` 关掉。
   连不上库只在报告里记「巡检没有运行成功」，不让回放失败。

安装或期初阶段任何 `ApiError` / `ReplayError` 都会中止回放，但仍写出两个报告文件，并在
`blockers` 中记录阶段、操作名和原始 detail。

### scheme.json

提成方案由人/Claude 写好，工具只把名称换成编号，不推导规则。顶层：

- `settings`：`{设置项: 值}`，先于所有单通过 `change_setting` 生效今天。
- `categories`：`[{"name": "类别名", "performance_ratio": 100, "items": ["项目名"]}]`，
  按名称创建或更新类别（`performance_ratio` 改变时更新），再把列出的项目设到该类别；
  同一项目出现在两个类别或项目名不存在时中止并指出名称。未列出的项目不归类。
  `category_name` 也能引用门店已有但不在本列表里的类别，和员工/项目名称一样按全店解析。
- `commission`：后端 `CommissionScheme` 的名称版。
  - `rules[].cells[]` 用 `position_name` 代替 `position_id`；`source`、`base`、
    `by_position`、`by_designated`、`by_member`、`tiers`、`percent`、`fixed_amount`
    与后端一致。
  - `overrides[]` 用 `staff_name` / `item_name` 代替 `staff_id` / `item_id`，用
    `position_name` / `category_name` 代替 `position_id` / `category_id`。
    名称和编号不能混写；岗位×类别覆盖只作用于项目业绩、耗卡业绩和手工费。
  - `excluded_staff` 是员工姓名数组（也接受 `{"staff_name": "..."}`）。
  - 未知或重名 → 在回放单据前中止。
- `settings.performance_split` 可以为 `by_position` 或 `full`；`settings.commission_split` 可以为 `same`、`equal` 或 `by_position`，都原样传给 `change_setting`。

- `settings.card_deduction_order` 可以为 `principal_first`、`bonus_first` 或 `proportional`；回放美管加存档用 `proportional`（见下一节）。
- `settings.performance_ratio_card_bonus` 回放美管加存档用 `0`：美管加用卡赠送金付的钱不计业绩
  （2026-09 有 133 对单×员工的差额正好等于赠送金实付）。写成 100 时，每个参与员工都多算一份赠送金，
  2026-09 因此多出 593.18 元业绩（#244）。

最小示例见 `scripts/mgj/replay-scheme.example.json`。

### 卡金拆法

美管加把一笔卡金按扣款**前**这张卡的本金余额 C 和赠送金余额 G 的比例拆成本金和赠送金：

- 赠送金 = 实扣 × G ÷ (C + G)，**向下截到分**；本金 = 实扣 − 赠送金，尾差落在本金一边。
- 扣完后余额更新，下一笔用新余额算，所以同一张卡的拆法会随余额慢慢漂移。例：同一顾客 48 元，
  起点 C=1111.47、G=186.20 时拆成 41.12 + 6.88；一年后余额变了，同样 48 元拆成 41.11 + 6.89。
- 本系统的 `card_deduction_order = proportional` 就是这个算法（`PaymentCard.split`）。

核实依据：顾客甲 19 单里 18 单逐分吻合；顾客乙 47 单前 39 单吻合，之后的偏差可以用中途一笔
未记录到的充值解释。按充值时固定比例、四舍五入到分、本金四舍五入等其他规则都明显更差（顾客甲最多 14/19）。

已知一分钱差异：有一笔 96 元（两个项目）的单，美管加实际是 82.23 + 13.77，按单一次算会得到
82.22 + 13.78，差一分。推测美管加按单里的每个项目分别拆再相加；证据不足，没有实现。

回放里的拆分对照：回放的期初余额按整月卡金、赠金合计建卡（月末归零），不是美管加当时的真实余额，
所以按比例拆出来的比例和美管加逐单不完全一样。2026-09 用 `proportional` 回放，拆分不一致从 43 单
（先扣本金）降到 16 单：15 单差一分，1 单美管加整笔扣本金而回放卡上还有赠送金（真实卡上当时赠送金
已用完）。这 16 单都来自期初余额的近似，不是公式问题；要逐分对上需要按真实卡余额倒推期初。

### 报告口径

- 本系统业绩用 `get_staff_report` 当天的 `item_performance` / `cash_performance` /
  `card_performance`；美管加月度业绩用 `business_employee_commission_monthly.item_total`
  （整月、不去重），再扣除未回放单据的逐行总业绩。
- 逐行流水 `ep_super_operation_report_search__t3`（`is_latest_copy=1`，消费时间按月份）
  按流水单号分成两部分：已回放单用于现金类 / 卡扣参考；未回放单用于从月度总业绩中扣除。
  抓取时会合并同一单、同项目、同一员工、同金额的重复行，所以总业绩偏低，未回放扣减也可能略低。
- 如果月度表缺 `item_total` 列，或当月没有任何可解析的 `item_total`，月度对照列留空，报告说明
  “美管加月度汇总不可用，业绩只按逐行流水对照”，提成/业绩比例回退到逐行流水总业绩。
- 未回放单中出现、但月度员工里没有的姓名不参与扣减；报告会单独统计姓名数和金额，并在说明中提示。
- 本系统提成用 `list_commissions` 当天 `item`/`consume`/`labor` 合计；美管加用
  `business_employee_commission_monthly.item_commission`。卡销售没有回放，
  `card_sales_performance` / `card_sales_commission` 只作参照。
- 美管加提成/业绩比例用整月 `item_commission / item_total`；`item_total` 不可用时回退到
  逐行流水总业绩。
- 报告和 JSON 不含顾客姓名、手机号；单号和员工姓名可以出现。

### 已知限制

- 真实数据没有出现，但工具不拆分项目名里的 `、` 或 `：`，也不识别全角/半角分隔符变体
  （`,`、`;`、`￥` 等）。出现这类数据时该单会按 `invalid_item_line` / `staff_item_mismatch`
  等失败，不会静默改价。
- 美管加 `item_commission` 是整月合计，包含失败或 `--limit` 未回放的单；提成差额包含这些单。
- 未回放单据的业绩扣减来自逐行流水；逐行流水抓取时会合并同单同项目同员工同金额的重复行，
  所以扣减可能略低。
- “员工姓名为空”的计数包含未回放单的逐行流水行。
- `card_discount_mismatch` 是规则差异：美管加按行实收，本系统结账会对非手工改价的可打折行
  套用卡折扣；不是工具 bug。
- 美管加允许收银时逐行手工给每个员工填业绩金额（例如一行 523.5 元分成 174.4 + 348.9）。
  回放只按门店的业绩分配设置算，不还原手工金额；2026-09 只有 1 单（X260923074158），
  本系统多 419.00 元。
- 改价行和带成本的项目有小差异：美管加有的改价行按原价计业绩，有的项目从业绩里扣成本。
  2026-09 共 3 单，合计美管加多 8.52 元，没有还原。
- 2026-09 回放（replay7）的业绩差额 −1,003.58 元已全部归类：赠送金业绩比例 −593.18、
  手工分业绩 −419.00、改价和成本 +8.52，余下 0.08 是逐行合并取整（#244）。

## 工资对账（payroll-recon）

把 `replay` 扩成多个月：每月先重置开发库，再 `seed`、回放（同一个 `replay.run`，不复制回放逻辑）、
试着锁定工资月、取本系统工资表，最后和美管加 `business_employee_commission_monthly.item_commission`
按员工对比。

```bash
python3 -m mgj payroll-recon --db <archive.sqlite> --months 2025-10..2026-09 \
  --api http://localhost:8080 --account boss --password owner-password \
  --scheme <scheme.json> --catalog <catalog.json> --reset-cmd "scripts/dev.sh reset" \
  --out <dir> [--threshold 50] [--rule-change-months 2026-03,2026-04]
```

- `--months`：`YYYY-MM..YYYY-MM`（闭区间）或单个月；起大于止报错。
- `--reset-cmd`：每个月开始前执行（不经 shell，按空格拆词）；输出写 `<out>/logs/reset-<月>.log`，非零退出码中止整个对账。
- `--threshold`：差额阈值，单位元，默认 50；差额绝对值**大于**阈值才算对不上。
- `--rule-change-months`：美管加中途改过提成规则的月份，逗号分隔。存档里没有能直接看出规则变化的字段，所以只能由参数给出。
- `--reset-timeout`：重置命令超时秒数，默认 1800；超时按失败处理，后面的月份记为未执行，已跑完的月份照常写报告。
- `--db-container` / `--no-money-check`：同 replay；每个月回放结束后各巡检一次（每月先 reset，所以每次查的是当月的库）。完整结果在每月 `<out>/replay/<月>/replay-report.md`；`payroll-recon.md/json` 的每月只带各条违反数（不带示例单号）。
- **只有 `payroll-recon.md/json` 可外发**；每月单月回放报告在 `<out>/replay/<月>/`，含真实员工姓名，只留本机，不能把整个 `--out` 目录外发（命令输出也会提醒）。
- 任何一个月出异常只记该月失败并继续；失败说明只留原因类别和打码后的短文本（已知员工姓名、11 位手机号都被抹掉）。工资表里出现重名员工时该月失败。

工资月取回放建单那天（本系统营业日）所在的月，不是存档月。回放的单都在今天，当月还没结束，
后端不允许锁定（`lock_payroll_month` 会被拒绝）；工具照常调用并把结果记在报告的“未能锁定”里，
再用 `get_payroll`（未锁定月现算，数据和锁定后相同）取工资表。

### 怎么读报告

- `payroll-recon.md`：总览、逐月“员工 × 美管加提成 / 本系统提成 / 差额”表、规则变化月份、说明。差额 = 美管加 − 本系统；
  本系统取工资表 item + consume + labor 提成（卡销售没有回放，不计入）。
- 「美管加没有提成记录」一节：本系统工资表里有、但美管加当月提成表里没有的员工（多为按单据补建的离职员工），
  只列月份、打码员工和本系统提成，不计入差额统计、总览和月合计。
- 员工打码成“员工01、员工02…”，先按存档标签里的员工编号、再按姓名排序；真实姓名到编号的对照不写入报告。
- 超过阈值的单元格列出来源类别（每类写单数和涉及业绩，即该员工在涉及行里的份额，不是提成差额的拆分，类别可重叠不相加）：
  `支付方式比例`（已回放单的卡本金/赠送金拆分与美管加不同）、`卡折扣`（因 `card_discount_mismatch` 没回放的单）、
  `多人分业绩`（一行有两人及以上）、`手工改价`（回放时改价的行，另给改价差）、`未能归类`（其他原因没回放的单，
  或该员工当月没有可归属的单据行）。解析阶段就失败的单拿不到员工，只在月份说明里计数。
- 规则变化月份单独一节，不计入总览的“对不上”。回放中止的月份列在“回放未完成”，命令以退出码 1 结束。
- `payroll-recon.json` 含同样的数据（`months[].rows[]` 带 `sources`）。

## 钱的不变量（money-invariants）

`python3 -m mgj money-invariants [--db-container 名] [--out 目录] [--examples N]`：对一个开发库只读地检查钱的账是否自洽，
逐条输出检查对象数、违反数和最多 N 个（默认 5）示例单号/卡号/日期，没有顾客姓名和手机号。有违反或没跑成功时退出码 1。
`--out` 写 `money-invariants.md/json`。回放（含 payroll-recon 的每个月）结束后会自动跑同一组检查，见上。

只读：只发单条 `SELECT`（`WITH` 开头也行，代码里拒绝其他语句），经 `docker exec` 进容器跑 psql，会话带
`PGOPTIONS=-c default_transaction_read_only=on`，库里任何写入都会被拒。用容器里的 `postgres` 超级用户连，绕过行级隔离，所以覆盖全部租户和门店。

后端没有落库「卡余额」「欠款余额」，日结也没有金额列（只有快照 JSON），所以按实际模型给等价检查（每条的 SQL 在 `money_invariants.py`）：

| 名称 | 口径 |
|---|---|
| `card_principal_balance` / `card_bonus_balance` | 卡没有余额列，余额 = 最新一行 `card_ledger` 的 `principal_after` / `bonus_after`（按 `at, id` 取最新）。违反：它不等于该卡全部流水的 `principal_delta` / `bonus_delta` 之和。本金、赠送金各一条。 |
| `card_ledger_chain` | 每行的 `*_before` = 同卡上一行的 `*_after`，首行为 0。只看合计会让两处相反的错相互抵消，这条查接缝。 |
| `order_payments_total` | 每张 `paid`/`voided` 单：`order_payments.amount` 之和（含卡、扣次、红包、团购、挂账）= 未删除项目行 `price - discount` 之和（即结账时的实收，后端「支付合计须等于实收」）。 |
| `card_payment_ledger` | 卡支付的金额 = 它对应那行卡流水扣掉的本金加赠送金。 |
| `debt_matches_payments` | 欠款余额不落库，是欠款流水（`debts`）减还款流水（`debt_repayments`）。所以查：每笔 `method='debt'` 的支付恰有一条同额 `debts`，且 `debts` 指向的支付确实是挂账。 |
| `debt_not_overpaid` | 每笔欠款的还款合计不超过欠款，即余额不为负。 |
| `day_close_system` | 每个已日结营业日的**最新版本**：快照 `system.on_site` 里现金、银联、微信、支付宝各自的金额，等于按原始表重算的当天现场收款：结账非卡支付 + 还款 + 开卡充值收款（`sale_payments`）− 卡退款 − 已批准售后退款 − 作废单的非卡支付（照 `closing/system.go` 的口径）。 |
| `day_close_differences` | 日结差额自洽：每种现场方式 `difference = actual − system`，`system` 与快照一致，`actual` 与 `*_counted/_actual` 列一致。 |

局限：

- 日结没有金额列，只有 `system` 快照 JSON，所以日结两条比较的是「日结当时的快照」和「现在的原始流水」；日结后当天账目又变了会被报出来（后端也会要求重新日结）。只检查已日结的营业日，没日结的天不算违反；回放本身不做日结，回放后这两条检查对象数通常是 0，要看日结用 `rehearse` 之后的库。
- 非现场方式（卡本金、赠送金、挂账、团购等）的日结金额不逐项重算，卡的账由前面卡的几条覆盖。
- 扣次（`card_count_ledger`）、积分、红包余额没有检查。
- 测试（`scripts/test_money_invariants.py`）在同名同列的 SQLite 合成表上跑同一份 SQL，每条不变量一个干净例子和一个违反例子；psql 那一层只测发出的命令，没有连真实库。第一次对真实 PostgreSQL 跑时请留意语法或类型问题。

## real（dev.sh reset --real）

`scripts/dev.sh reset --real`：先做和 `reset` 完全一样的事，再用 `python3 -m mgj real` 把本店真实基础资料导入开发库。普通 `reset` 不变；`--real` 不用于 e2e（e2e 要干净库）。

参数：`--db 存档路径`（默认见下）、`--api`、`--account`、`--password`（老板账号）、`--out`（中间文件和报告目录）、`--accounts-out`（员工账号文件）、`--check-archive`（只检查存档在不在，dev.sh 在清库前先调它）。

存档位置：先看环境变量 `MGJ_ARCHIVE`；没有就用 `<git common dir 的上一级>/../nice-salon/mgj-cli/data/readable.sqlite`（worktree 里也指向主仓库旁边）。不存在就以非零退出并打印路径，不退回假数据。存档以 `mode=ro` 只读打开。

导入顺序与映射（只经后端业务操作写）：

| 资料 | 存档来源 | 系统操作 |
|---|---|---|
| 门店名 | `business_customers.shop_name` 出现最多的非空值 | `rename_store` |
| 项目、卡类型 | 原有 extract + seed | `create_item`、`create_card_type` |
| 项目分类 | `ep_service_item_set_get_service_item_class_list`（只取项目类，旧副本不取） | `create_item_category`，再给还没分类的项目 `update_item` |
| 顾客来源 | `ep_api_shair_customer_source`（停用的跳过） | `create_customer_source` |
| 级别、岗位 | `ep_employee_employee_info` 级别（格子里连着的按钮文字去掉，只留「修改级别」前的词）、在职员工的职务 | `create_level`、`create_position` |
| 在职员工 | `archive_employees` | `create_staff`，再 `set_staff_login`（账号 `emp<工号>`，随机密码） |
| 项目岗位 | 存档没有；没设岗位的服务一律补「人数最多的主做职务（必填）、人数最多的助理职务」 | `update_item` |
| 离职员工 | `archive_departed_employees`（工号 `D<员工id>`） | `create_staff`（无角色）后 `deactivate_staff` |
| 顾客、储值卡、次卡 | 原有 extract + load | 导入预览与 `commit_import`；再按存档来源名 `update_customer_profile` 填来源 |

角色规则：助理或洗护岗位/级别 → 助理 + 前台，其余 → 发型师。老板沿用 bootstrap 的 `boss` 账号，已有登录账号的员工不动。账号和随机密码写 `.dev/real-accounts.json`（权限 0600，`.dev/` 已被 .gitignore 覆盖）。

对不上、保持默认并只计数的：员工入职日期、顾客生日（系统没有这两个字段）、门店营业时间（存档没有来源）；对不上的项目分类/来源记为 unmatched。

幂等：门店名相同不改；分类、来源、级别、岗位按名称认已有；员工按工号（含去前导零）认已有；账号按文件记录认已有，账号在而密码文件丢了只计数 `account_no_password`，不重置；顾客有手机号的由导入按手机号认已有，卡行预览全部为「已导入」就不再提交（没有手机号的顾客每次提交都会新建，所以必须跳过提交）；只有部分卡已导入时停下报错。

输出只有存档抓取时间（取最近一次）和各类条数，不含顾客或员工姓名、手机号。测试见 `scripts/test_mgj_real.py`。

注意：`.dev/real/` 里的 `import.xlsx` 含真实姓名和手机号，只在本机，被 .gitignore 忽略，用完可以删。

重复导入顾客的判据在后端：库里已有提交过的 `import.xlsx` 批次（`list_import_batches`）就不再提交；`reset` 清库后批次消失，会重新导入。没有这个批次时才看预览里的卡行（只看无错误或「已导入」的卡行）。

## 到店记录导入（visits，#431）

`scripts/dev.sh reset --real --visits [--with-payments]` 在 real 导入之后跑 `python3 -m mgj visits`（失败则 reset 失败；`--visits` 只和 `--real` 一起才认，`--with-payments` 只和 `--visits` 一起才认，单独用报错）。普通 `reset --real` 不导历史：彩排（`DEV_CLOCK_START`）和压测库不要加，平移后的历史会和彩排当天重叠；后端带着开发时钟（`GET /dev/clock` 能取到）时 `visits` 直接拒绝。它把存档近 6 个月的到店记录直接补进开发库，让「该回来了」「久未到店」「卡里有余额」和门店 AI 的回访清单有真实底数可评估。开发专用：直接经开发库容器的 `psql` 在一个事务里写，不改后端、不加迁移；后端业务操作只能写当天的单，所以这里不走业务操作。

```
python3 -m mgj visits --api http://127.0.0.1:8080 --account boss --password <老板密码> [--db 存档] [--container salon-dev-db-55432] [--with-payments]
```

`--db` 默认同 real；`--container` 默认 `salon-dev-db-$DEV_DB_PORT`（55432）。老板账号只用来读后端当前营业日（`get_settings.business_date`，遵守开发时钟）。

口径：

- 范围：以存档最后一张单所在日为止往前 6 个日历月（含起始日，日号超出该月天数取月末）。只导会员单，且顾客要已被 real 导入对应上（`import_batch_rows` 里存档顾客 id → 开发库顾客）；散客单、顾客对不上的单、解析不了的单、项目一行都对不上的单跳过并计数；单个项目对不上只跳过那一行。
- 日期平移：`平移天数 = (当前营业日 − 2 天) − 存档最后一张单的日期`，所有到店日期和时刻整体加同样天数。存档最后一天落在当前营业日的前天，昨天和今天不碰（日结简报不会看到「昨天有营业没日结」）。卡余额是 real 按存档截止时导入的，和平移后的「现在」一致。平移天数、导入起止日写进输出。
- 写的表：`checkouts`（无付款）、`orders`（`paid`，指向结账，`designated`、`gender` 取存档，`backfill` 用默认）、`order_items`（单价取存档行价，`price_source='standard'`，项目类型、分类和分类业绩比例取开发库项目）、`order_item_positions`（负责员工，第一位 `required`，最多 3 位）；外加一行空规则的 `settings_snapshots`（orders 要引用）；每个历史营业日再写一行金额全零的 `day_closes`（版本 1，系统数 `{}`、差异 `[]`，备注「历史到店导入」），所以日结列表不会报「有营业没日结」，今天的日结也不被历史日挡住（`seal_day` 要求前面各日有日结）。开发库不支持对这些历史日封账（封账要求存的系统数等于重算值，导入行是 `{}`）。开单人、加项人、结账人都是老板账号。
- 营业日按后端 `business_day_end` 设置算（读 `get_settings`，没设就按默认 `00:00`）：早于当天结束点的时刻归前一营业日。
- 同一个 `bill_no` 为空或重复的单只留第一张，其余跳过并计数（`skipped_bill_no_empty`、`skipped_bill_no_duplicate`）。第一位负责员工对不上时，后面对上的员工顺延，槽位从 1 起连续（第一位 `required`）。
- 默认不写 `order_payments`、`performance_entries`、`guest_visits`、`card_ledger`、`card_count_ledger`：所以营业额、业绩、提成、客数和卡余额都不变。
- 可选 `--with-payments`（`scripts/dev.sh reset --real --visits --with-payments`）：额外导入三类历史经营底数：
  1. **散客单**：一并导入窗口内的 `散客` 单，按后端开单口径每单建一条无姓名无手机号的未建档 `customers` 行（`phone=NULL`），保留项目、价格、员工槽位、性别、点客和时刻；`performance_entries.member` 对散客记 `false`、会员记 `true`。
  2. **团购核销**：`点评支付` → `meituan`、`抖音团购` → `douyin`，按平台各建 1 条停用的历史团购商品（`groupbuy_deals`），每张正价团购单写 `coupon_redemptions`（`status='redeemed'`、`purchase_price=store_price=单总额`，回填 `order_payment_id`），并在 `order_payments` 与 `performance_entries` 记 `method='groupbuy'`。其余正价单按 `payment_methods` 映射到不碰卡流水的现场收款方式（`现金→cash`、`银联→unionpay`、`支付宝→alipay`，`微信支付`/卡/红包/空/其他→`wechat`）。同时写每单一条 `guest_visits`（`share=1.0000`，员工取首位匹配上的服务员工）、每条正价项目行的 `performance_entries`（`kind='item'`，多员工按分均分、余分落首位，无员工记门店行），并把对应历史营业日的 `day_closes` 填成与当日收款一致的现场实收与快照（含 `non_site.groupbuy`，备注「历史到店导入（开发库，含模拟收款）」）。
  3. **真实新客群**：查 `archive_members.first_visit_at >= 窗口起始日` 且开发库里已有手机号未合并的顾客，仅清理其在 `import_batch_records` 中 `kind='customer'` 的记录（不碰 `import_batch_rows` 及任何卡记录），让拉新报表与营收诊断能统计近 6 个月真实新客。
  绝不碰 `card_ledger`、`card_count_ledger`、`cards`、`red_packets`，所以导入的真实卡余额保持不变。
- 匹配：项目按名称（超过 40 字按 extract 的截断）；员工按姓名（去掉「已离职/推断」后缀），重名且不止一个在职的当对不上，对不上只少一位负责员工；员工岗位取其自己的岗位。
- 对过去月份报表的影响：历史月份的单数、项目报表（项目数量和金额）、员工项目行会变多，顾客概览的「累计消费」会含这些项目行金额；收款、业绩、提成、客数、卡余额不变。另外：日结列表和日结预览里的历史日是零金额日结；不要对导入的历史单做作废（没有付款，作废/退款会算错）；售后单、改做的人（结账后改员工）也不要对导入的历史单操作，它们没有付款和业绩底数。
- 幂等：开发库里已有任何单就拒绝并提示先 `scripts/dev.sh reset --real --visits`；不做增量。输出只有条数和日期，不含姓名、手机号。

测试：`scripts/test_mgj.py` 的 `HistoryTests`（合成存档，假 psql，不连库）；后端 `internal/storeai/history_visits_test.go` 用同样形状的 SQL 验证营业额、业绩、提成不变且回访候选看得到。

## AI 名单导出（ai-lists，#431）

```
python3 -m mgj ai-lists --api http://127.0.0.1:8080 --account boss --password <老板密码> --out .dev/ai-lists [--accounts-file .dev/real-accounts.json] [--max-per-list 150] [--wait-minutes 10] [--no-trigger]
```

先触发门店 AI 的回访清单：没有手动触发的操作，所以脚本用老板账号 `change_setting` 把 `ai_revisit_list_at` 临时改成约 90 秒后的那一分钟（时间取后端 `GET /dev/clock`，没带开发时钟就用上海时间），轮询 `list_ai_runs`（门店收件箱）等新出现、事件里 `periodic_key` 是 `revisit_list` 的运行结束，最后（含失败、Ctrl-C、SIGTERM）把设置改回原值（默认值就恢复默认）；恢复前重读当前营业日。恢复失败时在 stderr 醒目打印原值供手工改回，并以非零退出码结束。**每个营业日只能触发一次**回访清单：今天已有回访清单运行（事件创建于今天）就直接报错，不再改设置；等不到时超时错误也提示这条原因。离午夜不足「等待分钟数 + 90 秒」时拒绝启动（会跨日、排到明天）。前提：后端用 `AI_AGENT=on` 和模型密钥启动，`ai_revisit_per_staff` 大于 0；离午夜太近排不到今天时报错，明早再跑。`--out` 必须在仓库 `.dev/` 下，否则拒绝。回访清单运行失败（`failed`）会在输出里注明；依据查不到的行在依据列标「查不到依据」并计数 `evidence_missing`。`--no-trigger` 只读最近 30 次运行里已有的回访清单运行。

四类名单，都用现有只读操作：

| 名单 | 来源 |
|---|---|
| AI 回访清单 | 回访清单运行的 `get_ai_run` 步骤里每次 `assign_revisit` 调用（参数：员工、顾客、原因、话术；「AI 调用结果」列是对应工具步骤的文字，截断） |
| 该回来了 | `list_customer_overview`，`segment=due`，按超期天数排序 |
| 卡里有余额 | `list_customer_overview`，`segment=balance`；系统没有「快用完」的阈值，这里是所有卡里有余额的顾客 |
| 交给负责员工的提醒 | 每位员工用 `--accounts-file` 里的开发账号登录，读自己的 `list_my_revisits`（加老板自己）；没有开发账号的员工跳过并计数 `staff_without_account` |

每条写：顾客（真名）、名单类别、AI 给的理由（原因加话术）、依据（上次到店日、平时间隔天数、储值卡余额、次卡余次、负责员工，取自 `list_customer_overview` 的顾客概览）和一列空的「对 / 不该提 / 漏了谁」。每类最多 `--max-per-list` 条。输出 `ai-lists.xlsx`（每类一张表）和同内容的 `ai-lists.csv`。

**这个目录含顾客真名：只放 `.dev/` 下，不提交、不外发，用完删掉。**测试：`scripts/test_mgj.py` 的 `AIListsTests`（假客户端和假时钟）。

## 营业日彩排（rehearse）

`python3 -m mgj rehearse`：把存档里某个周六一整天的事件，按原时刻加速发给开发库后端，再读 AI 的提醒、草稿和日结结果。前提是开发库已经 `dev.sh reset --real`，后端带着开发时钟（见 `backend/README.md`「开发时钟」）。脚本不造基础数据，只发当天的事件。

参数：`--db 存档`；`--date YYYY-MM-DD`（不给就挑存档最近 12 周内单数最多的周六，同数取最近的）；`--speed`（默认 12，要和后端 `DEV_CLOCK_SPEED` 一致，不一致就报错）；`--print-env`（只读存档，打印后端该用的两行环境变量，不连后端）；`--api --account --password`（老板账号）；`--scheme`（同 replay，用来设门店设置、提成方案和项目岗位）；`--out`；`--accounts-file`（员工开发账号 JSON，默认 `.dev/real-accounts.json`，用来逐个员工登录读自己的提醒；没有就只读老板的）；`--service-minutes`（单据时刻前多少分钟开单，默认 45）。

起后端和跑的步骤（协调者照做）：

1. `python3 -m mgj rehearse --db <存档> --print-env`，得到 `DEV_CLOCK_START`（当天第一件事前 30 分钟）和 `DEV_CLOCK_SPEED`。
2. `scripts/dev.sh down`，然后带着这两个变量重建：`DEV_CLOCK_START=… DEV_CLOCK_SPEED=… scripts/dev.sh reset --real`（首次开店时间以 START 为基准，所以要带着变量 reset）。重启后端别去掉代理，`AI_AGENT=on` 要保留，重启后先实发一句验证。
3. `python3 -m mgj rehearse --db <存档> --api http://127.0.0.1:8080 --account boss --password <老板密码> --scheme <方案> --out <目录>`。脚本启动时读后端 `GET /dev/clock` 对表；业务时钟已经过了第一个事件就报错，要重起后端。
4. 想只换时钟不换数据：`scripts/dev.sh down` 再带新变量 `scripts/dev.sh up`（数据库不动）。

事件（按原时刻排序）：员工上班打卡（`add_punch` + `join_rotation`）、开单（`open_order` 加项目、改价，再 `assign_turn`：一律传单据上第一位服务员工（存档里实际做的人）为 `staff_id`，这样轮牌占用的人和结账时被推进的人是同一个，点客与否只决定 `designated`；单上没有服务员工就不接轮牌；接轮牌失败记 `kind=assign_turn`，不影响开单和结账；结账没成的单调 `release_turn` 撤销它占的轮牌（不算一轮、员工回到等待，否则这名员工一直挂在服务中，后面点他的单都接不上），撤销次数写进报告备注，撤销失败记 `kind=release_turn`）、团购券核销（结账前 `redeem_coupon` + `link_coupon_order`）、结账、开卡、充值、下班打卡（`add_punch` + `leave_rotation`）。存档没有考勤表，打卡由当天各人第一张单前 30 分钟、最后一张单后 30 分钟推出；存档单据只有一个时刻，按它结账，开单提前 `--service-minutes`。开卡和充值来自 `archive_member_value_events`：本金取实收，赠送金取总额超出实收的部分，销售员工是登录账号本人，支付方式取文本里第一个能认出的现场方式、认不出按现金；本金为 0（纯赠送）时 `payments` 传空列表。单据读取、映射和调用复用 replay.py（`prepare_bill`、`open_bill_order`、`checkout_bill_order`）。开卡前如果该顾客已有同卡种的卡（存档导入的），就跳过开卡并在备注里计数，充值和刷卡落在导入的那张卡上；因此开卡前的刷卡用的是导入时的最终余额。单个事件失败只记录，不中断彩排。实际发出比原时刻晚超过 1 个业务分钟的事件，报告备注里给出数量和前几条。存档时刻 `YYYY-MM-DD HH:MM`（真实存档约 92%）和带秒的两种都认，无秒按 :00；读不懂时刻的单据或开卡充值不静默丢：计数写进报告备注，超过 5% 直接报错。员工名取 `list_staff` 全量（含停用）打码，少于 2 个字的顾客名不参与替换。

到营业日换日后跑日结（`preview_day_close` 取系统应收，`close_day` 的实际到账照系统应收填，不制造差异），再等 120 秒让 AI 收尾，读：每个员工自己的 `list_my_reminders`、各人可见的 `list_drafts`、老板的 `list_ai_runs`（门店收件箱）。

输出 `rehearsal.md` 和 `rehearsal.json`：每个整点的单数和 AI 提醒类型、AI 提醒（档位、对象类型、收件人）、AI 草稿（操作和状态）、AI 运行状态计数和失败原因、失败汇总（按调用、状态、文字计数，次数降序）、失败的调用、日结结果，以及和美管加当天合计（单据支付行加开卡充值实收，按系统口径：现金、银联、微信、支付宝、卡本金、赠送金、团购）的对比；再加一张「只算结账成功的单」的对比：美管加侧只算这些单的支付行，系统侧取脚本记下的这些单结账返回的支付行（卡拆本金和赠送金）和团购核销，不查全天数据，所以个别单结账失败时这张表仍应一致；`rehearsal.json` 里是 `settled_comparison` 和 `settled_totals_match`，原来的全天对比和 `totals_match` 保留。卡余额是存档截止日导入的最终余额，不是彩排当天的余额，结账报「卡余额不足」属彩排口径，报告备注里有说明。报告不含顾客姓名、手机号和提醒正文；员工打码成「员工01…」，所有文字里的员工名、顾客名和 11 位手机号都会被抹掉。

测试在 `scripts/test_mgj.py` 的 `RehearsalTests`：`make-fixture --rehearsal` 的合成周六（3 张单、1 次开卡、1 次充值）加假客户端和假时钟，不真的睡眠。

## 高峰压测（loadtest）

按存档里最忙的 15 分钟的密度乘放大系数，并发调开发库后端的真实接口，报告各接口延迟、连接数峰值、锁等待和死锁。只允许本机后端（`--api` 主机必须是 `localhost` 或 `127.0.0.1`，否则直接拒绝）。

```bash
# 第一步：只统计近 12 个月最忙的 15 分钟（只输出计数，可加 --out <dir> 另存 peak.json）
python3 -m mgj loadtest --db <archive.sqlite> --peak-only
# 第二步：压测（后端要用 AI_AGENT=on 起，见 dev.sh 的 AI 环境；开发库刚 dev.sh reset --real；
# 起后端和跑脚本的 shell 里 no_proxy 必须含 localhost,127.0.0.1，否则请求会走代理连不上本机后端）
python3 -m mgj loadtest --db <archive.sqlite> --api http://127.0.0.1:<port> --account <账号> --password <密码> \
  --scheme <scheme.json> --out <dir> [--factor 3] [--duration 15] [--workers 16] \
  [--search-per-bill 3] [--rotation-per-bill 10] [--seed 1] [--db-container salon-dev-db-<DEV_DB_PORT>]
```

### 窗口口径

按单据时刻滑动：窗口 `[t, t+15 分钟)`，起点取每张单自己的时刻，范围是存档最后一张单往前 365 天；单数最多的窗口胜，并列取最近的。存档每张单只有一个时刻，所以开单数和结账数是同一个数；加项目数是窗口内各单项目行数之和；团购核销数是窗口内点评支付、抖音团购支付行数。输出还有每类按整点（00–23）的 12 个月合计，以及窗口里卡支付/团购/现付三类单的比例、两个平台的比例。只有计数，没有任何人名。

### 压测怎么跑

单数 = 窗口结账数 × `--factor` × `--duration` ÷ 15，到达时刻在时长内均匀随机（`--seed` 固定）；类型（卡支付、团购、现付）、项目行数、团购平台按窗口里的分布抽。每张单依次：查顾客 → `open_order` → `add_order_item`（每行一次，员工取在职大工）→ 查轮牌 → 团购单 `redeem_coupon` + `link_coupon_order`（复用 replay 的 `ensure_deal` / `redeem_and_link`）、卡单 `preview_checkout`、现付直接 → `checkout_orders`。线程池 `--workers` 并发；任何一步失败这张单就停并记错误。压测前先调 `rehearse.setup` 准备提成方案、项目岗位和轮牌队列，并预建团购商品、读顾客搜索词和可刷的卡（准备阶段的调用不计入报告）。

- 接口：`open_order`、`add_order_item`、`preview_checkout`、`checkout_orders`、`redeem_coupon`、`link_coupon_order`、`search_customers`（名字前两字或手机后四位，用开发库里已有顾客）、`get_rotation`。不调 `assign_turn`（轮牌只读）。
- 默认值理由：`--factor 3` 取自工单；`--duration 15` 对应窗口长度；`--search-per-bill 3`：前台接客前搜一两次顾客、搜错再搜一次；`--rotation-per-bill 10`：平板和员工手机都在看轮牌，按单从开单到结账约 45 分钟、每 5 分钟刷新一次估；`--workers 16` 高于前台平板+员工手机的同时在线数。
- 团购单结账时，订单应收比团购标价多（等级价差等）的部分用现金补一笔。卡支付单从开发库顾客里挑余额不少于 300 的储值卡，同一张卡同时只给一张单用；没有卡时退成现付，报告里「实际类型」和「卡单退成现付」按实际数计。每张单的轮牌查询是在加项目之后、结账之前连续发的，不是均匀分散在整个单子生命周期里。顾客搜索词只从前 600 个顾客取，但打码名单会翻页覆盖全部顾客。
- 门店 AI：脚本不调模型，AI 要靠后端 `AI_AGENT=on` 开着；报告只记压测前后的开发时钟（有就记）和 `list_ai_runs` 的运行数。

### 数据库观测

每秒用 `docker exec salon-dev-db-$DEV_DB_PORT psql` 查一次 `pg_stat_activity`（本库 client backend 连接数、`wait_event_type='Lock'` 的连接数）和 `pg_stat_database.deadlocks`；报告给连接数峰值、等锁连接数最大值和有等锁的采样次数、死锁前后差。锁等待和死锁**只能靠这些采样和死锁计数判断**：后端把未知错误统一成 HTTP 500 "internal error"，也没设 `lock_timeout`，接口错误文字里基本看不到 `55P03` 之类的原文。所以报告另统计两类错误：「500 internal error」次数和「客户端超时」（status 0 / timed out）次数；文字里匹配到锁超时、死锁的次数保留，但不是主要信号。PG 统计视图刷新有延迟，压测结束后等约 11 秒（`stats_flush`）再采最后一次，死锁数才准。压测前先探一次连接数，探不到（容器名或端口不对）立即报错退出，不会跑完才发现。

### 报告怎么读

`<out>/loadtest.md`、`loadtest.json`：每个接口的次数、错误数、p50/p95/p99/最大（毫秒，最近秩法）；p95 超过 1 秒的接口单独列出；错误摘要（顾客名、员工名、手机号已抹掉，截断 120 字，抹名是尽力而为）；数据库一节；整单失败数和「单据开始时刻 p95 滞后」——滞后超过 1 秒说明 worker 不够，实际密度低于目标，加大 `--workers`。

### 压测后必须 reset

压测会在开发库留下大量单据、消费、核销记录；脚本不自己重置。跑完执行 `scripts/dev.sh reset --real`。
