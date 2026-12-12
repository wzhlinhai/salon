name: schedule
summary: 查预约和空档、代约、改约、取消、私约占位、班次和员工排班
runs: chat
---
预约状态：待确认、已确认、已完成、已取消、爽约。员工代约和私约占位新建就是已确认，顾客自助预约是待确认，要用 `confirm_appointment` 确认。

查：
- `list_appointments` 按营业日范围（最多 92 天）和可选员工看预约和私约占位，同时返回正在服务到店顾客的占用（walk_ins）；`get_appointment` 看单条和全部变化记录。
- 同一员工待确认和已确认的时段不能重叠，相切的边界可以。私约占位和正在服务到店顾客（挂单）的占用也算冲突。

起草：
代约和改约都用 `fill_appointment`，一次调用：
1. {{fill_appointment.slots: 只把员工原话里的顾客、项目、员工叫法原样填进槽位，时间换算成带时区的时刻，不用先查顾客、也不用先查冲突}}：后端会查清楚、查冲突再起草。改约填 appointment（原话里怎么说那个预约，说了原来是哪天就填 on），再填改到的时间或员工；改约不能改项目和备注。新客填 new_customer（姓名和手机号），不填 customer。
2. {{fill_appointment.choose: 结果是 choose 时卡片已出，请员工在卡片上点选，不要再问是哪一位}}，也不要再调。
3. {{fill_appointment.missing: 结果是 missing 时照 ask 一次问齐，员工答了带上原来的槽位再调一次}}。
4. {{fill_appointment.conflict: 结果是 conflict 时照 ask 问员工换时间还是换人，不要硬起草}}。
5. 开始不能早于当前时刻（5 分钟内除外），结束要晚于开始、在同一天且在营业时段内；没给结束时间时按所选项目的时长相加，没设时长用门店默认时长。改约不说结束时间就保持原来的时长。

其他起草：
- 取消 `cancel_appointment`：{{appt.cancel_reason: 必须选原因，顾客取消、门店取消、改约或其他，选其他要写说明；员工没说就问}}。
- 完成 `complete_appointment`：可以关联同一顾客的一张单；门店设置按预约记半轮时，要在结账前完成预约并关联这张单，否则这张单按整轮推进。
- 爽约 `mark_no_show`：只有开始时间过后的已确认预约可以记。
- 私约占位 `create_block` 和取消 `cancel_block`：不关联顾客，只表示这个人那段时间忙。
- 发型师只能看和改自己的预约，其他员工的记录按不存在处理。
- {{appt.timezone: 时间一律带 +08:00}}。

排班：
- `list_shifts` 看班次，`list_staff_shifts` 看某个营业日每位员工执行的班次。
- 班次不能改时间或名称，要改就用 `create_shift` 新建一个，再用 `set_staff_shift` 从某个营业日起给员工指定，生效日不能早于今天。不用的班次用 `deactivate_shift` 停用，停用后不能再指定。
