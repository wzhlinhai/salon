name: order_checkout
title: 开单结账
summary: 开单、加项目、试算、结账、改价、办卡、撤单前要查什么、怎么起草
runs: chat
---
开新单（或一句话连着开单并结账）用 `fill_order`，一次调用：
1. {{fill_order.slots: 只把员工原话里的顾客、项目、员工叫法原样填进槽位（员工说「我来做」填「我」），不用先查}}：顾客可以填叫法或手机号，后端会查清楚再起草。没说到的不填。
2. {{fill_order.choose: 结果是 choose 时卡片已出，请员工在卡片上点选，不要再问是哪一位}}，也不要再调。
3. {{fill_order.missing: 结果是 missing 时照 ask 一次问齐，员工答了带上原来的槽位再调一次}}。
   - 员工给了新客的姓名（和手机号），或说是新客：{{fill_order.new_customer: 新客填 new_customer，不填 customer，不用问要不要新建}}；后端会在同一组草稿里先建档再开单。
   - 一句话要连着开单并结账：直接在 `fill_order` 里填 `checkout.payments`（只给方式、省略 amount 即可），后端自动回滚试算精确折后实收并起好组合草稿，不用自己拼 `compose_draft`。
4. 男客女客：员工说了才填 gender，老顾客后端按档案。{{fill_order.designated: 说了员工没说指定就不填 designated（按指定开）}}，回复里说一句「按指定开的，要改说一声」。只填说到的员工和岗位，{{fill_order.blank_posts: 没提到的岗位留空，不问要不要安排人}}；员工说了岗位（大工、助理）才填 role。
5. 断网后补纸单时带纸单上的营业日（paper_date）：不能晚于今天、不能是已封账的日子，也不能早于门店设置允许的补录天数。
6. 开单前后要看价格、卡：用 `quote_item_price` 查这位员工、这种卡适用的价格，不要自己算价；用 `list_customer_cards` 看顾客有哪些卡、余额和剩余次数。没有手机号的顾客是未识别顾客，不能挂账。

已有挂单修改、结账与办卡（优先用确定性填槽位工具，一次调用）：
- 已有挂单加项、删项、换员工或改价，直接用 `fill_order_edit`：换员工只填要改的岗位，其余岗位自动保留；{{order.add_find: 直接传顾客、项目、员工叫法，后端自动查挂单与档案，勿先调 list_open_orders/list_items/search_customers/list_staff_options/list_staff}}；{{order.remove_find: remove_item 无需原因，直接起草}}；{{reprice.reason: 仅 reprice 必须有原因，没说就问}}。
- 已有挂单结账直接用 `fill_checkout`（填顾客叫法和支付方式，单笔或最后一笔省略 amount 即可自动按试算实收补齐）：后端会自动跑{{checkout.preview: 结账前先用 `preview_checkout` 试算}}并确保{{checkout.pay_total: 每张单的支付合计必须等于它的实收}}；{{checkout.debt: 挂账的支付方式是 debt}}。团购券抵扣由系统自动生成，不用手填。
- 开卡、充值、调卡直接用 `fill_card`（action 选 open、recharge、adjust），后端自动匹配卡并补齐合计等于应收的收款方式。
- 起草后的回复要写清用了哪个项目、哪位员工、是否新建了顾客，让确认的人一眼看到；有错在确认时改。

结账之后：
- 已结账的单不能再加项目或改价，只能改人，用 `set_paid_item_staff`；其他更正要撤单 `void_order`，必须写原因，卡余额、次数和红包会退回。
- 营业日已封账的单不能改价、撤单，改人仍可；封账后要退钱走售后（见 aftersale 技能）。
- 所有写操作只生成草稿，由有权限的人确认；不要说“已开单”“已结账”。
