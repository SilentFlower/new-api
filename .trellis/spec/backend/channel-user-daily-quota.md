# 渠道单用户每日额度底层不变量

> 预算 v2 权威说明：当前配置、Relay 统一判定、按行用量/提额与前端预算表已迁至 [渠道周期预算策略、迁移与额度降级契约](./channel-period-budget-fallback.md) 与 [渠道周期预算计数、持续模型累计与用量管理契约](./channel-period-budget-usage.md)。渠道旧日额度列已 `json:"-"`，旧日限上下文键、`RelayInfo` 限额快照及 `user-daily-quota` 接口均已删除且不得重新接入（历史签名与回滚参考已归档至 `../archive/channel-user-daily-quota-v1.md`）。Redis 持久化迁移与丢失计数恢复见 [渠道额度 Redis 持久化迁移与恢复 SOP](./channel-quota-redis-recovery-sop.md)。

---

## 仍持续生效的核心不变量

### 1. 自然日状态存储与软上限
- **维度与 Redis key**：`channel_user_daily_quota:{channel_id}:YYYY-MM-DD`（Hash，field 为十进制 `user_id`，value 为正向已结算额度整数）；同用户多 Token 共享，不同用户/渠道/自然日隔离。
- **自然日与 TTL**：服务端使用 `time.Local` 计算自然日与 `reset_at`（多实例部署须配置一致时区），新自然日自然换 key，不依赖定时清空；TTL 覆盖自然日结束后至少 24 小时；正向累计与目标值调整均通过原子 Lua 同步更新 TTL。
- **热路径与失败关闭**：Relay 热路径仅单 field 读取，严禁 DB 查询、`KEYS` 或 `SCAN`；未配 Redis 用进程内互斥锁（`storage_mode=memory`），已配 Redis 不可用时必须**失败关闭**（`503`），严禁降级内存放行。
- **软上限语义**：检查顺序固定为「选渠与查价 → 免费请求直接继续 → 预算检查 → 预扣费 → 上游调用」；只判 `used >= limit` 不预占（允许并发在途请求略超上限）。`429/503` 均设 `skipRetry`，不进入 `processChannelError`、自动禁用或普通换渠重试。

### 2. 正向结算累计与跨路径归属
- **始终正向记录**：正向累计只在资金结算成功分支调用并始终记入最终 `channel_id + user_id`（`limit <= 0` 只跳过请求前检查，不跳过正向累计，确保后续开启限额可承接当日已有用量）；零额、退款、负差额与管理员退款不回退累计，与渠道历史 `used_quota` 一致；严禁将累计塞入 `BillingSession.Settle` 或预扣逻辑。
- **一次性记账与异步任务**：复用现有一次性结算保护，重复终止/回调不得重复累计。异步任务初始正向额度计入提交日，后续正向差额计入实际结算日；历史任务 JSON 中残留的 `ChannelUserDailyQuotaTracked` 字段兼容忽略，不扫日志补记。
- **重试与 Midjourney 切渠**：普通重试只累计最终成功渠道（失败渠道无正向结算）；Midjourney 历史操作切回原渠道时须同步 Gin context 与 `RelayInfo.ChannelMeta` 的渠道 ID、类型、Key、Base URL 及限制归属，保证检查、上游与记账同源。
- **独立正向路径**：普通文本、图片、音频、Realtime、Responses、Alpha Search、视觉辅助、异步任务、Midjourney、工具调用与违规费用均须在资金成功分支记账；人工目标值调整只改限额状态，绝不改消费日志、用户/Token 余额或渠道历史 `used_quota`。
- **错误码与模块边界**：`relaykit/` 仅保存稳定错误码（`channel_user_daily_quota_exceeded` / `channel_user_daily_quota_unavailable`），不得反向依赖根模块，变更后须在 `relaykit/` 内执行 `GOWORK=off go build ./...`。

### 3. 前端可编辑额度金额精度
- 渠道表单与个人调整回填使用 `quotaUnitsToEditableAmount`，提交使用 `parseQuotaFromDollars`；金额输入 `onChange` 保留原始字符串以支持 Backspace 清空，提交 Schema 再将空串归一为 `0`。
- 数字输入 `step` 必须取自 `getEditableQuotaStep()` 的稳定十进制值，严禁直接使用未经十进制归一的浮点幂结果（防 `600` 等合法金额触发浏览器原生步长校验失败）。
