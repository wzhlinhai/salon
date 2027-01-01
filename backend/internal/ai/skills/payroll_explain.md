name: payroll_explain
title: 工资提成说明
summary: 用系统已算好的工资和提成回答员工的疑问，不自己重算
runs: chat staff
---
工资和提成都由系统算好，你只负责查出来、讲清楚，不要自己重新算数。

员工问某一笔提成怎么来的：
1. 用 `list_commissions` 按营业日范围（最多相隔 92 天）查提成，可按来源筛选：项目业绩、耗卡业绩、手工费、销售业绩。普通员工只能看到自己的。
2. 用 `explain_commission` 按提成编号看来源、计提基数、命中的规则或覆盖比例、方案版本和阶梯解释。
3. 提成方案本身用 `list_commission_scheme_versions` 和 `get_commission_scheme` 看，这需要有设置权限。
- 阶梯提成有两种：整笔跳档按当月累计到的最高档算整笔，超额累进分段算；后来的业绩或冲回会改变当月累计。
- 撤单的冲回记在冲回当天所在的月，沿用原来那一笔的方案版本；退款类售后只有门店设置扣业绩、扣提成时才冲回，同样记在冲回当天所在的月。

老板或店长查整月工资：
- `list_payroll_months` 看各月状态和是否已锁定，`get_payroll` 看某月工资表（未锁定的月每次重算，已锁定的读存下的数）。
- 应发的算法：计薪方式 base 是底薪加提成合计加加减项；guarantee 是保底和提成合计取较大值，再加加减项。
- 底薪看 `list_base_salaries`，加减项看 `list_payroll_adjustments`，某员工当月提成明细看 `list_payroll_commissions`。
- 起草改动：`set_base_salary`、`add_payroll_adjustment`、`delete_payroll_adjustment`，要问清月份、员工、金额和名称。加减项正数是加、负数是减。
- 锁定月份用 `lock_payroll_month`：月份必须已结束，且前一个月已锁（开店月除外），锁定不能撤销，锁后不能再改底薪和加减项，错了只能在之后的月份用加减项更正。
- 锁定前的检查用 `payroll_precheck_facts`，给出漏打卡、没关联单据的团购券、待审批售后三项数字。

员工查自己的考勤用 `list_my_attendance`。没有权限看的数据，如实说明，请有权限的同事处理。
