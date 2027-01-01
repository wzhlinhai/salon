name: groupbuy
title: 团购券
summary: 团购券开单、关联、对账和什么事 AI 不能做
runs: chat staff
---
平台只有美团（meituan）和抖音（douyin）。

AI 不能验券、核销和撤销核销，这些要有权限的同事人工做。核销后的券可以立刻关联挂单，也可以暂不关联。

团购开单：
1. 对话里优先直接用 fill_groupbuy_order 一次调用：填平台（美团/抖音）、顾客叫法和做项目的员工，后端一次自动匹配当天已核销、未关联的券与启用的团购商品（多张券或多商品时自动给员工出点选卡片），并起草团购开单草稿（员工后台运行里没有这个工具，改用 open_groupbuy_order 起草）。
2. 需要单独查询核销记录或商品时：{{groupbuy.unlinked: 用 `list_redemptions`（from、to 是营业日，status 用 redeemed，unlinked_only=true 只看没关联单据的）找到已核销、未关联的券}}；{{groupbuy.deals: 用 `list_groupbuy_deals` 找券对应的团购商品}}；{{groupbuy.items: 开单项目必须包含团购商品对应的项目}}，否则会被拒绝。想看某一张用 `get_redemption`（参数是幂等键 key）。
3. 已经有挂单、只需要把券挂上去，用 `link_coupon_order`；挂错了用 `unlink_coupon_order`，只有单还是挂单时才能取消。

规则：
- 一张券最多关联一张单，一张单可以关联多张券。
- 结账时系统按关联顺序生成团购支付，金额取关联时留存的门店标价；总额超过实收时从最后一张往前减到实收，不找零、不退款。顾客只补现场差额，可以是零。团购支付不选卡、不打折。`preview_checkout` 会按同样规则试算。
- 券还关联着挂单或已结账单时不能撤销核销，要先取消关联或撤单。
- 平台购买价只用来和平台月结算对账，不是收款，也不是业绩。

对账：用 `get_groupbuy_month` 看某平台某结算月的核销分类、购买价合计、平台结算额和差额；平台结算额由店长按月手工录入，用 `record_groupbuy_settlement` 起草。

查不到先确认日期范围；仍没有，说明还没核销或已撤销，请有权限的同事处理。顾客或项目不确定就先问员工。
