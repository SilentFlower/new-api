# 渠道周期预算计数、持续模型累计与用量管理契约

> 约束预算 v2 的 Redis/内存计数存储、Lua 原子累计、`continuous_model` 持续模型用量事实与调整快照、策略缓存并发发布、统一状态以及按行用量/聚合摘要/个人提额 API。策略配置与 HTTP 降级见 [渠道周期预算策略、迁移与额度降级契约](./channel-period-budget-fallback.md)。

---

## 1. 签名与管理 API

- **累计与内核**：
  - `RecordChannelUserQuotaUsage(ctx, channelID, userID, quota)`（委托 `RecordChannelUserModelQuotaUsage(..., "")`）
  - `RecordChannelUserModelQuotaUsage(ctx, channelID, userID, quota, modelName)`（HTTP Relay 经 `RecordRelayChannelUserQuotaUsage` 传 `relayInfo.RoutingModel()`；任务结算传 `task.Properties.OriginModelName`）
  - `newChannelBudgetCounter(channelID, row, res)`、`cacheChannelPeriodPolicy(key, data, revision) []byte`
  - `service/channel_model_usage.go`（来源归一化、原始事实与聚合读取）、`channel_model_usage_adjustment.go`（`setChannelModelBudgetUsage` 保存绝对调整快照）
- **管理服务与 API**：
  - `GET/PUT /api/channel/:id/budgets/:budget_id/usage`（Read / Operate → `GetChannelBudgetUsage` / `SetChannelBudgetUsage`）
  - `GET /api/channel/:id/budgets/usage-summary`（Read → `service.GetChannelBudgetUsageSummary`，`controller/channel_budget_usage_summary.go`；复用 `resolveChannelBudgetRows`/`readChannelBudgetCounter`/`listChannelBudgetUsage`/`GetChannelPeriodStatus`，不新增存储访问路径）
  - `PUT/DELETE /api/channel/:id/budgets/:budget_id/user-overrides/:user_id`（Operate → `ReplaceChannelUserBudgetOverride` / `DeleteChannelUserBudgetOverride`）、`GET /api/channel/:id/budget-user-overrides`（Read）

---

## 2. 计数身份、Lua 存储与持续模型累计

### 既有预算计数语义
- **派生 ID 与计数身份**：迁移派生 ID 固定 `legacy-{user,pool}-{daily,weekly}` 与 `rule-<ruleID>-{user,pool}-{daily,occurrence}`（v1 未填额度不生成）。计数身份为 `(window, occurrence 时的 schedule_id, models)`——同身份行共享计数（scope/limit 不同不建新计数）：
  - 无模型 daily/weekly：个人在旧 `channel_user_{daily,weekly}_quota`，池子 `__pool` 在 `channel_pool_{daily,weekly}_quota`；
  - 无模型 occurrence：`channel_period_quota:{cid}:{ruleID}:{occStart}`；
  - 其余身份：`channel_budget:{cid}:{sha1(window|schedule|models)[:12]}:{windowStart}`。
- **原子性与锁序**：相同渠道 hash tag；Lua 先校验所有 key 类型与 int64 溢出再 `HINCRBY`，ARGV 固定 `(userID, delta, now)` 后接每 key `(expireAt, since, poolFlag)`（`poolFlag=1` 同步累加 `__pool` 并 `HSETNX __since`）。内存锁序固定：**新增计数 → 个人日 → 个人周**。Redis 故障严禁改走内存。
- **软上限与正向记账**：请求只判 `used >= limit`、不预占；正向消费按资金结算成功时刻计入当时全部区间（含停用/遮盖期间，停用 occurrence 仍计但不展示/不拦截），零额/退款/负差额忽略；文本/音频/工具/任务/MJ 必须在资金成功分支调用。人工改个人 `used` 不影响池子、账单或他人。

### `continuous_model` 持续模型用量累计
- **触发与范围**：开启后，每次正向结算按调用方传入模型同步记录个人与池子的日/周原始事实（即使暂无模型预算）；关闭后仅停尚无预算需求的模型/周期，已保存 `continuous_model` 行（含停用行）所需事实继续累计。旧身份保留原来源及人工值；首次开启后新建的非空模型日/周身份用 `continuous_model`（同身份跨 scope/日周时段复用来源）；全模型与 `occurrence` 走原计数。
- **事实与调整存储**：
  - 原始事实 key：`channel_model_usage:{cid}:{daily|weekly}:{完整 SHA-256 模型摘要}:{windowStart}`（Hash 含用户 ID、`__pool`、`__since`），并入同一次结算 Lua（最多追加 2 个 key，不增写 RTT），窗口结束后 `86400s` 过期。
  - 人工调整不改原始事实：`channel_model_adjustment:{cid}:{原计数身份摘要}:{windowStart}` 按用户 ID 或 `__pool` 存十进制字符串数组 `[绝对目标, 各模型当时原始值...]`，后续用量 = 目标 + 各模型快照后增量，仅影响同身份与所选字段。单次 Lua 原子读全部选中模型与调整（请求检查只读当前用户/池子/起点，管理列表用 `HGETALL`），全程保持 **int64 精度**，严禁 Lua `tonumber`/浮点求和导致精度丢失或负数。内存调整附于既有周期桶并复用清理与锁序，不建无界历史表。
- **缺口、起点与发布约束**：开启前及关闭缺口不回填；重开复用当前窗口事实；最近关闭区段与窗口相交保守标 `incomplete`（含跨日/周）；空模型名走旧计数并记缺口、不建空模型事实；新计数始终标 `since_tracking_start`，Redis 已存事实起点不因重启后移，内存模式重启不声称恢复历史。发布须先升全量 new-api 实例再开开关/前端；关闭开关不等于代码回滚，回退不认识新来源的旧程序须同步恢复发布前策略与计数。

---

## 3. 策略缓存并发、统一状态与管理 API

- **策略缓存并发**：本地缓存 TTL 5 秒、上限 4096 项。进程锁**仅保护本地 map 读写与发布**，绝不跨 Redis GET/Lua 或 DB 查询/保存；锁外迟到查询或 Redis 发布必须比较 `revision`，已有更高版本时返回缓存版本、不得回退覆盖。缓存保存失败仍返回 `committed=true`。
- **统一状态 `period_limits`**：保留并发与 v2 `period_limits`（含 `schema_version/revision/timezone/storage_mode/next_change_at/fallback_enabled/blocked/metrics`），移除旧日/周块。`fallback_enabled` 与请求期一致：`blocked=true` 时表示至少一条拦截行的有效动作（行级优先、`inherit` 回落默认）为 fallback，未拦截时才看默认动作。
- **按行用量 `GET/PUT /budgets/:budget_id/usage`**：GET 用 `common.GetPageQuery`（`p`/`page_size` 兼容 `ps/size`，上限 100），user 按用量降序、同值按 `user_id` 升序，pool 返独立汇总；PUT `{scope, user_id, used_quota}` 设绝对目标（旧无模型日/周上限 `common.MaxQuota`，其余 `common.MaxPeriodQuota`），不改 revision/资金；审计 `channel.budget_usage_set` 必含 `before/after`，前值读失败返 503 中止写入，严禁伪记 0。
- **聚合用量 `GET /budgets/usage-summary`**：无参，返回 `{channel_id, revision, storage_mode, now, items:[{budget_id, scope, window_start, window_end, tracking_since, used_quota, pool_used_quota, top_user?}]}`，覆盖全部已保存行（含停用）并保持 `budgets` 顺序；个人行 `used_quota` 取当前窗口最高用量用户（同值 `user_id` 升序）且附 `top_user{user_id, username, display_name, used_quota, effective_limit, override}`（无用量省略），不改 revision、不写审计；策略/计数不可读或状态评估失败返 503 不返部分 items。
- **个人提额 `PUT/DELETE /budgets/:budget_id/user-overrides/:user_id`**：仅允许 user 行，`limit` 必须高于行基础正额度且 ≤`MaxPeriodQuota`，`expires_at=0` 永久或未来正数；不改 revision，审计 `channel.budget_user_override_set/delete` 含 `before/after`。撤销在新表写 `quota_limit=0` 墓碑（查询/分页排除，重启迁移遇唯一键不覆盖，重提额可替换），严禁物理删除致旧表数据复活。

---

## 4. 校验矩阵与回归测试锚点

| 条件 | 结果 |
|---|---|
| 累计开关类型非法 / 非法扩展或来源值 | 400，保留旧配置；省略可选字段不报缺必填 |
| 事实或调整损坏 / 聚合溢出 / 现事实 < 调整快照 | 读取失败关闭（不伪造 0 或负数），Redis 故障不切内存 |
| 提额 ≤ 基础正额度或作用于 pool 行 / `used_quota` 越界 | 400，不写状态或成功审计 |
| 调整前值读失败 / 聚合摘要评估失败 | 503，中止写入或不返部分 items |
| 财务成功、计数写入失败 | 保留业务响应、记缺口与告警，不重试不重复扣费 |

- **测试锚点**：`service/channel_period_policy_test.go`、`service/channel_period_policy_concurrency_test.go`（显式屏障防跨渠道阻塞 + `-race`）、`service/channel_model_usage_test.go`（含 `TestRecordRelayChannelUserQuotaUsageUsesRoutingModel` + `-race`）与 `channel_model_usage_benchmark_test.go`、`service/channel_budget_repair_test.go`、`controller/channel_model_usage_test.go`（输出 `worker/src/fixtures/channel-model-usage-contract.json` + 三库 TEXT 往返）、`controller/channel_budget_test.go`、`controller/channel_budget_usage_summary_test.go`、`router/channel_router_test.go`（`ChannelRead`）。
