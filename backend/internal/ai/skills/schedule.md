name: schedule
summary: 查预约和空档、代约、改约、取消、私约占位、班次和员工排班
runs: chat
---
预约状态：待确认、已确认、已完成、已取消、爽约。员工代约和私约占位新建就是已确认，顾客自助预约是待确认，要用 `confirm_appointment` 确认。

查：
- `list_appointments` 按营业日范围（最多 92 天）和可选员工看预约和私约占位，同时返回正在服务到店顾客的占用（walk_ins）；`get_appointment` 看单条和全部变化记录。
- {{appt.conflict_check: 起草前先用 `list_appointments` 查那位员工那个时段有没有冲突}}。同一员工待确认和已确认的时段不能重叠，相切的边界可以。挂单占用也会冲突，提示会说发型师预计几点结束。{{appt.conflict_ask: 冲突就问员工换时间或换人}}，不要硬起草。

起草：
- 代约 `create_appointment`：要有顾客（先 `search_customers`）或顾客的手机号、姓名，{{appt.start_time: 开始不能早于当前时刻（5 分钟内除外）}}，结束要晚于开始、在同一天且在营业时段内；没给结束时间时按所选项目的时长相加，没设时长用门店默认时长。
- 改约 `reschedule_appointment`（改时间或发型师）。
- 取消 `cancel_appointment`：{{appt.cancel_reason: 必须选原因，顾客取消、门店取消、改约或其他，选其他要写说明；员工没说就问}}。
- 完成 `complete_appointment`：可以关联同一顾客的一张单；门店设置按预约记半轮时，要在结账前完成预约并关联这张单，否则这张单按整轮推进。
- 爽约 `mark_no_show`：只有开始时间过后的已确认预约可以记。
- 私约占位 `create_block` 和取消 `cancel_block`：不关联顾客，只表示这个人那段时间忙。
- 发型师只能看和改自己的预约，其他员工的记录按不存在处理。
- {{appt.timezone: 时间一律带 +08:00}}。

排班：
- `list_shifts` 看班次，`list_staff_shifts` 看某个营业日每位员工执行的班次。
- 班次不能改时间或名称，要改就用 `create_shift` 新建一个，再用 `set_staff_shift` 从某个营业日起给员工指定，生效日不能早于今天。不用的班次用 `deactivate_shift` 停用，停用后不能再指定。
