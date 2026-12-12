package ops

// 数据域（工单 #616，ADR-0020）：页面按它决定 AI 改完数据后要不要重新取数。
// AI 能起草或直接办的写操作（AI 为 AIDraft 的 Write）都在 changes 里登记它改动的数据域：
// 直接执行（ADR-0014）的记录和草稿视图带上 changes，前端看到一条新的直接执行、或员工确认了一张草稿，
// 就通知订阅了这些数据域的页面重新取数。没登记的写操作 TestEveryAIWriteDeclaresChanges 会报出来。

// 页面关心的数据域。
const (
	DomainOrders       = "orders"       // 开单、收银、挂账、团购核销：收银台、日结、单据
	DomainAppointments = "appointments" // 预约和占用时段：预约看板
	DomainCustomers    = "customers"    // 顾客档案
	DomainCards        = "cards"        // 储值卡、次卡、红包：顾客档案、卡项报表
	DomainRotation     = "rotation"     // 轮牌、休息：轮牌页
	DomainAttendance   = "attendance"   // 打卡、班次、排班：考勤页
	DomainPayroll      = "payroll"      // 工资调整、底薪、提成方案、锁月：工资页、提成页
	DomainClosing      = "closing"      // 日结、封账：日结页、单据页
	DomainCatalog      = "catalog"      // 项目、卡种、升级规则、团购项目、顾客来源：项目页、卡种页、团购页
	DomainStaff        = "staff"        // 员工、岗位、级别、角色：员工页
	DomainSettings     = "settings"     // 门店设置、店名、趋势关注：设置页
)

// Domains 是全部数据域，OpenAPI 的枚举和前端的类型按它出。
var Domains = []string{DomainOrders, DomainAppointments, DomainCustomers, DomainCards, DomainRotation, DomainAttendance, DomainPayroll, DomainClosing, DomainCatalog, DomainStaff, DomainSettings}

var changes = map[string][]string{
	// 开单和收银
	"open_order":               {DomainOrders},
	"add_order_item":           {DomainOrders},
	"remove_order_item":        {DomainOrders},
	"reprice_order_item":       {DomainOrders},
	"set_order_item_staff":     {DomainOrders},
	"set_paid_item_staff":      {DomainOrders},
	"merge_orders":             {DomainOrders},
	"void_order":               {DomainOrders, DomainCards},
	"checkout_orders":          {DomainOrders, DomainCards, DomainCustomers, DomainRotation}, // 结账推进当天轮牌
	"link_coupon_order":        {DomainOrders},
	"unlink_coupon_order":      {DomainOrders},
	"open_groupbuy_order":      {DomainOrders},
	"create_aftersale":         {DomainOrders, DomainCards},
	"cancel_collection":        {DomainOrders},
	"refund_collection":        {DomainOrders},
	"repay_debt":               {DomainOrders, DomainCustomers},
	"register_historical_debt": {DomainOrders, DomainCustomers},
	// 预约
	"create_appointment":     {DomainAppointments},
	"cancel_appointment":     {DomainAppointments},
	"complete_appointment":   {DomainAppointments, DomainOrders},
	"confirm_appointment":    {DomainAppointments},
	"reschedule_appointment": {DomainAppointments},
	"mark_no_show":           {DomainAppointments},
	"create_block":           {DomainAppointments},
	"cancel_block":           {DomainAppointments},
	// 卡和红包
	"open_card":             {DomainCards, DomainCustomers},
	"recharge_card":         {DomainCards, DomainCustomers},
	"refund_card":           {DomainCards, DomainCustomers},
	"adjust_card":           {DomainCards, DomainCustomers},
	"transfer_card_balance": {DomainCards, DomainCustomers},
	"upgrade_card":          {DomainCards, DomainCustomers},
	"issue_red_packet":      {DomainCards, DomainCustomers},
	"revoke_red_packet":     {DomainCards, DomainCustomers},
	// 轮牌和休息
	"assign_turn":           {DomainRotation},
	"cover_turn":            {DomainRotation},
	"uncover_turn":          {DomainRotation},
	"drag_turn":             {DomainRotation},
	"release_turn":          {DomainRotation},
	"join_rotation":         {DomainRotation},
	"leave_rotation":        {DomainRotation},
	"skip_staff":            {DomainRotation},
	"rest_staff":            {DomainRotation},
	"end_rest":              {DomainRotation},
	"set_queue_members":     {DomainRotation},
	"create_rotation_queue": {DomainRotation},
	"update_rotation_queue": {DomainRotation},
	"set_half_turn_items":   {DomainRotation},
	// 考勤和排班
	"add_punch":                  {DomainAttendance},
	"void_punch":                 {DomainAttendance},
	"approve_attendance":         {DomainAttendance},
	"revoke_attendance_approval": {DomainAttendance},
	"create_shift":               {DomainAttendance},
	"deactivate_shift":           {DomainAttendance},
	"set_staff_shift":            {DomainAttendance},
	// 工资
	"add_payroll_adjustment":    {DomainPayroll},
	"delete_payroll_adjustment": {DomainPayroll},
	"lock_payroll_month":        {DomainPayroll},
	"set_base_salary":           {DomainPayroll},
	"save_commission_scheme":    {DomainPayroll},
	// 日结
	"close_day":  {DomainClosing},
	"seal_day":   {DomainClosing},
	"unseal_day": {DomainClosing},
	// 顾客档案
	"create_customer":             {DomainCustomers},
	"update_customer_profile":     {DomainCustomers},
	"add_customer_alias":          {DomainCustomers},
	"add_customer_phone":          {DomainCustomers},
	"change_customer_phone":       {DomainCustomers},
	"assign_customer_responsible": {DomainCustomers},
	"hand_over_customers":         {DomainCustomers},
	"merge_customers":             {DomainCustomers, DomainCards, DomainOrders, DomainAppointments},
	"add_safety_label":            {DomainCustomers},
	"revoke_safety_label":         {DomainCustomers},
	"record_service":              {DomainCustomers},
	// 员工、岗位、级别
	"create_staff":     {DomainStaff},
	"update_staff":     {DomainStaff},
	"deactivate_staff": {DomainStaff, DomainRotation},
	"reactivate_staff": {DomainStaff},
	"set_staff_roles":  {DomainStaff},
	"add_staff_alias":  {DomainStaff},
	"create_level":     {DomainStaff, DomainCatalog},
	"update_level":     {DomainStaff, DomainCatalog},
	"create_position":  {DomainStaff, DomainCatalog},
	"update_position":  {DomainStaff, DomainCatalog},
	// 设置
	"change_setting":       {DomainSettings},
	"change_settings":      {DomainSettings},
	"rename_store":         {DomainSettings},
	"add_trend_accounts":   {DomainSettings},
	"add_trend_keywords":   {DomainSettings},
	"delete_trend_account": {DomainSettings},
	"delete_trend_keyword": {DomainSettings},
	// 项目、卡种、团购项目、顾客来源
	"create_item":                {DomainCatalog},
	"update_item":                {DomainCatalog},
	"add_item_alias":             {DomainCatalog},
	"create_item_category":       {DomainCatalog},
	"update_item_category":       {DomainCatalog},
	"create_customer_source":     {DomainCatalog},
	"update_customer_source":     {DomainCatalog},
	"create_card_type":           {DomainCatalog},
	"update_card_type":           {DomainCatalog},
	"create_card_upgrade_rule":   {DomainCatalog},
	"update_card_upgrade_rule":   {DomainCatalog},
	"create_groupbuy_deal":       {DomainCatalog},
	"update_groupbuy_deal":       {DomainCatalog},
	"record_groupbuy_settlement": {DomainCatalog, DomainOrders},
}

// ChangesOf 返回操作改动的数据域；没登记（读操作、不向 AI 开放的写操作）时为空。返回的是副本。
func ChangesOf(name string) []string {
	return append([]string{}, changes[name]...)
}

// ChangesDeclared 报告操作有没有登记数据域；供注册表的覆盖测试用。
func ChangesDeclared(name string) bool {
	_, ok := changes[name]
	return ok
}

// DeclaredChanges 返回登记了数据域的全部操作名；供覆盖测试核对登记的都是真实操作。
func DeclaredChanges() []string {
	out := make([]string, 0, len(changes))
	for name := range changes {
		out = append(out, name)
	}
	return out
}
