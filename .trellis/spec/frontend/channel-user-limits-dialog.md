# 渠道用户限制状态弹窗前端规范

> 约束 `web/src/features/channels/` 中「用户限制状态」五页签弹窗的预算表状态推导、共用计数展示、时段状态推算、草稿保存动线与行级错误定位。后端策略与聚合摘要接口见 [渠道周期预算策略、迁移与额度降级契约](../backend/channel-period-budget-fallback.md) 与 [渠道周期预算计数、用量与提额契约](../backend/channel-period-budget-usage.md)。

---

## 1. 适用范围与纯函数签名

- **路径**：`web/src/features/channels/lib/`
  - `channel-budget-status.ts`：`deriveChannelBudgetStatus`、`groupChannelBudgetCounters`、`channelBudgetEffectiveLimit`
  - `channel-schedule-state.ts`：`resolveChannelScheduleStates(schedules, previewRows, now, timezone)`
  - `channel-policy-error-rows.ts`：`matchChannelPolicyErrorRows(message, rows)`、`channelPolicyErrorDetail(message)`

---

## 2. 核心交互契约

- **五页签与草稿共享**：弹窗页签顺序固定为 **预算（Budgets）/ 时段（Schedules）/ 用量（Usage）/ 个人覆盖（Personal overrides）/ 当前并发（Current concurrency）**，默认「预算」。策略面板只挂载一次，按页签切换预算表与时段列表，共用同一份 RHF 草稿与常驻保存栏，切页签不丢未保存改动。
- **预算表与聚合用量**：预算表与用量页签**只调用一次 `GET /budgets/usage-summary`**（严禁逐行请求 `/budgets/:budget_id/usage` 画进度），行内明细才按行打开。未保存临时行不查用量，聚合读取失败显示重试。
- **状态优先级与共用计数**：
  - 行状态前端推导优先级：**已停用 > 未到时段 > 已超限 > 接近上限（已用 ≥ 生效上限 85%）> 生效中**；停用与未到时段行整体弱化。
  - 生效上限：个人行取 `top_user.effective_limit`（有提额时标注「提额至 X」），池子行取 `limit`；上限为 0 显示不限且不画进度条。
  - 共用计数按 `(scope, window, occurrence 时的 schedule_id, 排序后的 models)` 分组，同组除创建最早的已保存行外不画独立进度条，统一展示「与「X」共用计数 · 当前 Y · 此行上限 Z」。
- **时段状态推算**：优先取预览行 `source.start_at/end_at`（服务器时区当前或下次区间）判断进行中/下次开始；无引用时指定日期按 `start_at/end_at`、每周按 `view.timezone` 前端推算（时区不可识别如 `Local` 时退回浏览器时区）。停用时段 `active=false`，过期指定日期显示已结束。预算表时段列显「下次 时间」，时段列表显「未开始 · 时间」。
- **保存、编辑抽屉与确认**：任何改动出现常驻保存栏（改动数与摘要、放弃、预览并保存）；预览弹窗展示逐字段 diff 与保存后生效结果，确认后按 `revision` 保存且 PUT body 与预览一致；脏草稿执行放弃、重新加载或 Escape/关闭弹窗时先弹确认。编辑、用量、提额从行上以 Sheet 打开，编辑抽屉关闭/Esc 保留草稿；行内校验名称必填、整段必绑时段、本渠道换模型要求本行指定模型，模型输入保留原始文本并通过 `form` 属性关联父表单；「本渠道换模型」写入 `channel_id=0`，读取 `0` 或本渠道 ID 均显「本渠道」；策略级默认动作放工具栏。
- **行级报错定位与锁态**：后端 400/409 原文追加在顶部提示后；400 按行名定位（匹配「<原因>：<行名>」「<行名> 的<原因>：…」「<原因>：<A> / <B>」，先按分隔段精确匹配、无命中再子串匹配），命中行标 `data-error` 高亮并在名称下显示去哨兵前缀原因，编辑抽屉顶部以 `role="alert"` 同步显示。预览失败不锁草稿；保存失败与 409 锁定并要求重新加载。
- **个人覆盖与持续累计开关**：个人覆盖页签拆为「预算提额」与「并发覆盖」两区，并发覆盖为独立 Sheet（`[role=dialog][aria-label="Concurrency override"]`，非 alertdialog）；撤销提额/并发覆盖与调额均先确认。“持续累计模型用量”开关归策略草稿，默认关闭、只读禁用、变更须重预览；比较草稿与预览前须经同一 schema 归一化，不能因可选键顺序差异使有效预览失效；文案说明仅从开启后累计并七语言同步。

---

## 3. 回归测试锚点

- `web/src/features/channels/components/dialogs/__tests__/channel-period-policy-panel.test.tsx`：预算表时段/进度、抽屉关闭与 Esc 留草稿、提额进度、失败重试、新行不查用量、409 与跨渠道迟到响应、持续累计开关与可选键顺序归一、保存栏/diff/PUT 一致性、共用计数单进度条、`channel_id=0`、400 `data-error` 与 `role=alert`。
- `web/src/features/channels/components/dialogs/__tests__/channel-user-limits-dialog.test.tsx`：五页签顺序、切页留保存栏、脏草稿 Escape 确认、并发覆盖 dialog 角色、聚合列表按行打开明细。
- `web/src/features/channels/lib/__tests__/`：`channel-budget-status.test.ts`、`channel-schedule-state.test.ts`、`channel-policy-error-rows.test.ts`。
- 跨仓验证：React 渠道测试、Vue 真实挂载、Worker 全量，以及 `bun run typecheck && bun run lint && bun run build && bun run i18n:sync`。
