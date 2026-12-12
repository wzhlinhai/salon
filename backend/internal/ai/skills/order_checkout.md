name: order_checkout
summary: 开单、加项目、试算、结账、改价、撤单前要查什么、怎么起草
runs: chat
---
开新单用 `fill_order`，一次调用：
1. {{fill_order.slots: 只把员工原话里的顾客、项目、员工叫法原样填进槽位（员工说「我来做」填「我」），不用先查}}：顾客可以填叫法或手机号，后端会查清楚再起草。没说到的不填。
2. {{fill_order.choose: 结果是 choose 时卡片已出，请员工在卡片上点选，不要再问是哪一位}}，也不要再调。
3. {{fill_order.missing: 结果是 missing 时照 ask 一次问齐，员工答了带上原来的槽位再调一次}}。
   - 员工给了新客的姓名（和手机号），或说是新客：{{fill_order.new_customer: 新客填 new_customer，不填 customer，不用问要不要新建}}；后端会在同一组草稿里先建档再开单。要连着结账的，开单后再用 `compose_draft` 或结账工具。
4. 男客女客：员工说了才填 gender，老顾客后端按档案。{{fill_order.designated: 说了员工没说指定就不填 designated（按指定开）}}，回复里说一句「按指定开的，要改说一声」。只填说到的员工和岗位，{{fill_order.blank_posts: 没提到的岗位留空，不问要不要安排人}}；员工说了岗位（大工、助理）才填 role。
5. 断网后补纸单时带纸单上的营业日（paper_date）：不能晚于今天、不能是已封账的日子，也不能早于门店设置允许的补录天数。
6. 开单前后要看价格、卡：用 `quote_item_price` 查这位员工、这种卡适用的价格，不要自己算价；用 `list_customer_cards` 看顾客有哪些卡、余额和剩余次数。没有手机号的顾客是未识别顾客，不能挂账。

起草：
- 已有挂单要加项目，{{order.add_find: 先用 `list_open_orders` 找到那张单}}，再用 `add_order_item`；去掉项目同样{{order.remove_find: 先用 `list_open_orders` 找到那张单}}，再用 `remove_order_item`；改价用 `reprice_order_item`，{{reprice.reason: 必须有原因，没说就问}}。
- {{checkout.preview: 结账前先用 `preview_checkout` 试算}}（只读，不写数据），它按计价卡给出价格、持卡折扣和实收。
- 结账用 `checkout_orders`：{{checkout.pay_total: 每张单的支付合计必须等于它的实收}}；卡余额支付要指定哪张卡（门店设了按折扣率或按余额自动选卡时，每张单最多一笔可以不指定）；扣次必须指定卡和项目行（每行一次）；{{checkout.debt: 挂账的支付方式是 debt}}。团购券的抵扣由系统生成，不用你填，见 groupbuy 技能。
- 一句话要连着开单再结账，用 `compose_draft` 起一组。
- 起草后的回复要写清用了哪个项目、哪位员工、是否新建了顾客，让确认的人一眼看到；有错在确认时改。

结账之后：
- 已结账的单不能再加项目或改价，只能改人，用 `set_paid_item_staff`；其他更正要撤单 `void_order`，必须写原因，卡余额、次数和红包会退回。
- 营业日已封账的单不能改价、撤单，改人仍可；封账后要退钱走售后（见 aftersale 技能）。
- 所有写操作只生成草稿，由有权限的人确认；不要说“已开单”“已结账”。
