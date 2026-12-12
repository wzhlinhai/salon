# 管理后台

Nuxt 4 + Nuxt UI（ADR-0007）。纯前端渲染，所有数据通过后端的业务操作接口读写。页面的布局、颜色、字体和组件用法按 [DESIGN.md](DESIGN.md)。

```bash
npm install
npm run generate:api   # 从后端生成 OpenAPI 文档和 TypeScript 类型（需要 Go）
npm run dev            # http://localhost:3000，/api 代理到 127.0.0.1:8080
npm run lint           # 检查代码格式
npm run typecheck
npm run test:unit      # 单元测试（vitest，test/unit/）
```

多个 worktree 并行开发时，每个 worktree 设置不同的 `DEV_DB_PORT`、`DEV_BACKEND_ADDR`、`DEV_ADMIN_PORT`，即可各用一套数据库容器、后端和前端（容器名随端口变化，形如 `salon-dev-db-55432`）。`.dev/e2e.json`、pid 和日志都在各自 worktree 的 `.dev` 下。`scripts/gate.py` 的重任务锁按 worktree 各一把，不跨 worktree 互斥；同时运行重任务仍会争用 CPU 和 Docker。

- 接口类型 `app/utils/api.d.ts` 由 `npm run generate:api` 生成，不要手改。后端接口有变化时重新生成并提交。
- 页面用 `definePageMeta({ permission: '...' })` 声明所需权限。导航只显示有权限的页面，直接访问会跳到无权限页。权限以后端检查为准，页面只是隐藏入口。
- 生产环境用 `NUXT_PUBLIC_API_BASE` 指定后端地址。
- 营业日和门店设置用 `useStoreToday()` 读（`load` 每次重新问后端，`value(key)` 是这一天执行的值，默认值由后端给，前端不另写）；只有按指定日期取设置（预约页的营业时间）才直接调 `get_settings`。
- 门店墙上的日子和钟点、按门店日子拼时刻、「到点没来」的口径都用 `utils/storeClock.ts`（`storeClock`、`storeCalendarDay`、`storeTime`、`storeDateTime`、`storeInstant`、`minutesLate`、`probablyNotComing`），页面不写时区和 `+08:00`。
- 单元测试只测不依赖 Nuxt 自动导入的模块：逻辑放在 `app/utils/` 里显式 import 的文件，composable 只做接线（例如 `utils/storeToday.ts` 和 `composables/useStoreToday.ts`）。页面和组件靠 e2e。
- 页面一进来几路一起读的用 `usePageLoad({ fetch, apply, hasData, onFail?, optional? })`：`fetch` 返回各路请求（不用写 `Promise.all`），必须的几路都读到才 `apply`；读不到时页面还没有数据（`hasData` 为否）就给 `error` 原地重试并调 `onFail`，已有数据就留着、只弹提示；`optional` 里的几路读不到照样 `apply`，各弹一条提示；只有最后一次 `load` 能改页面，卸载时作废。逻辑在 `utils/pageLoad.ts`。
- AI 或草稿确认改了数据，页面要自己重新取数（#616，ADR-0020）：用 `usePageLoad` 的页面给 `refreshOn`（数据域数组，如 `['catalog']`），其余页面调 `onDataChanged(['appointments'], reload)`，卸载时自动退订。域名见后端 `ops/domains.go`；新页面显示哪类数据就订阅哪个域。
- 页面告诉 AI 自己在看什么：`usePageContext(() => ({ page: '顾客档案', kind: 'customer', id }))`，`kind` 为 `customer`/`order`/`appointment`，还可给选中的 `date`；员工发话时随话带上，后端按权限重新查。没登记的页面不带。
- 其余单次请求用 `useRequestGuard` 判断结果是否过期（加载用 `next`，编辑窗口里的写操作用 `hold`，打开窗口或换对象时 `next`），卸载时自动作废；游标分页用 `useCursorList`。

- 弹窗表单用 `useModalForm`：`begin` 复位并开启一次有效期，`load` 和 `save` 管理加载、保存及 finally 复位；回调写页面状态前检查传入的 `current()`。关闭、重开或卸载使旧请求失效。
- `USelect` / `SelectItem` 的值不能是空字符串（Nuxt UI 会在运行时报错）；可选项用占位值（如 `__all__`），保存时映射为不发送该字段。
- 顾客详情的卡列表、开卡充值、调整、升级转余额和流水在 `CustomerCards` 中，切换顾客时详情先清空 `customer` 使卡面板卸载并重新挂载，卸载失效会丢弃旧响应，因此面板不逐响应比较 ID，保存后的列表和已展开明细统一由 `refreshCards` 刷新。

全套端到端测试须先运行 `scripts/dev.sh reset` 使用全新数据库，因为 `payroll-store` 项目会永久锁定上个月。

同一个 spec 文件里的用例在一个 worker 中按顺序运行，可以共用门店级数据（提成方案、设置）。用 `--repeat-each` 反复运行以复现偶发失败时加 `--workers 1`：多个副本并行会互相改写这些数据，失败与要复现的问题无关。
