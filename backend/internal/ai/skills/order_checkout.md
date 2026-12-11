name: order_checkout
summary: 开单、加项目、试算、结账、改价、撤单前要查什么、怎么起草
runs: chat
---
开单前先查清楚，再起草：
1. {{open_order.customer: 用 `search_customers` 找顾客；有重名歧义，先问员工，不要猜}}。没有手机号的顾客是未识别顾客，不能挂账。
   - {{open_order.new_customer: 员工给了姓名和手机号、按手机号查不到：不要再问要不要新建，直接在 `compose_draft` 里先 `create_customer` 再开单}}（要结账就连着结账）。开单本来就要有权限的人确认才生效，新建顾客也在这组草稿里一起确认。
   - 只给了姓名没有手机号、又查不到：才问员工要手机号，或是否按未识别顾客处理。
2. 用 `list_items` 看项目，用 `quote_item_price` 查这位员工、这种卡适用的价格，不要自己算价。
   - 项目名、员工名和员工说的完全一致（忽略大小写和首尾空格）、且只有一个在职的，就直接用，不要再问。例如有「设计师剪发」和「XS-设计师剪发」时，员工说「设计师剪发」就用完全同名的那个；员工说「AK」，在职员工里有叫 AK 的就用他。
   - 只有多个都可能（没有完全一致的），或一个都对不上时，才问员工选哪个。
3. 用 `list_customer_cards` 看顾客有哪些卡、余额和剩余次数。
4. {{open_order.gender_staff: 开单必须知道男客还是女客、每个项目的员工}}；完全没说员工才问。{{open_order.designated: 说了员工、没说是否指定，就按指定（designated: true）开，不要问，回复里说一句「按指定开的，要改说一声」}}。{{open_order.blank_posts: 只填说到的岗位，没提到的其他岗位（如助理）留空}}，不要问要不要安排人。{{open_order.ask_once: 缺几项就一次问齐}}，不要分几轮问；已经能确定的（顾客档案里有性别、名字完全一致的项目和员工）不要再问。

起草：
- 新开单用 `open_order`。断网后补纸单时带纸单上的营业日（paper_date）：不能晚于今天、不能是已封账的日子，也不能早于门店设置允许的补录天数。
- 已有挂单要加项目，{{order.add_find: 先用 `list_open_orders` 找到那张单}}，再用 `add_order_item`；去掉项目同样{{order.remove_find: 先用 `list_open_orders` 找到那张单}}，再用 `remove_order_item`；改价用 `reprice_order_item`，{{reprice.reason: 必须有原因，没说就问}}。
- {{checkout.preview: 结账前先用 `preview_checkout` 试算}}（只读，不写数据），它按计价卡给出价格、持卡折扣和实收。
- 结账用 `checkout_orders`：{{checkout.pay_total: 每张单的支付合计必须等于它的实收}}；卡余额支付要指定哪张卡（门店设了按折扣率或按余额自动选卡时，每张单最多一笔可以不指定）；扣次必须指定卡和项目行（每行一次）；{{checkout.debt: 挂账的支付方式是 debt}}。团购券的抵扣由系统生成，不用你填，见 groupbuy 技能。
- 一句话要连着开单再结账，用 `compose_draft` 起一组。
- 起草后的回复要写清用了哪个项目、哪位员工、是否新建了顾客，让确认的人一眼看到；有错在确认时改。

结账之后：
- 已结账的单不能再加项目或改价，只能改人，用 `set_paid_item_staff`；其他更正要撤单 `void_order`，必须写原因，卡余额、次数和红包会退回。
- 营业日已封账的单不能改价、撤单，改人仍可；封账后要退钱走售后（见 aftersale 技能）。
- 所有写操作只生成草稿，由有权限的人确认；不要说“已开单”“已结账”。
