# 渠道周期预算策略、迁移与额度降级契约

> 预算 v2 的权威入口：约束策略模型、时段规则、v1 迁移与回滚以及 HTTP 额度超限一次降级（含 Compact 同渠道降级）。计数存储、`continuous_model` 持续累计、按行/聚合用量与个人提额见 [渠道周期预算计数、用量与提额契约](./channel-period-budget-usage.md)；前端五页签弹窗交互见 [渠道用户限制状态弹窗规范](../frontend/channel-user-limits-dialog.md)。

---

## 1. 适用范围与核心签名

- **权威边界**：策略与执行唯一归属 NewAPI，ai-fund 仅负责映射、鉴权、金额换算、字段裁剪与审计；普通渠道编辑不携带周期策略。旧日/周规范中的自然日/周计数存储与正向结算约束继续适用，旧配置字段、独立检查和管理接口已由本规范替代。
- **数据与服务入口**：
  - `dto/channel_period_policy.go`：`ChannelPeriodPolicyConfig`、`ChannelBudgetSchedule`、`ChannelBudgetRow`、`ChannelBudgetAction`、`ChannelPeriodPolicyInput`、`ChannelPeriodStatus`（旧形状仅留 `dto/channel_period_policy_v1.go` 供兼容转换）。
  - `model/channel_period_policy.go`（唯一 `ChannelId`、`Revision`、TEXT `Config`；`ReplaceChannelPeriodPolicy` 按旧版本 CAS 且首次插入处理唯一键竞争）、`model/channel_user_budget_override.go`（唯一 `(channel_id,user_id,budget_id)`、`quota_limit bigint`；旧表仅留迁移/回滚）、`model/channel_quota_tracking.go`（缺口时间，无金额副本）；三表均须注册普通与快速迁移。
  - 判定与内核：`GetChannelPeriodStatus(ctx, channel, userID)`、`CheckSelectedChannelPeriodLimits(c)`、`buildChannelBudgetPlan`、`resolveChannelBudgetRows`、`evaluateChannelBudgets`、`SelectChannelLimitFallback`、`PreviewChannelBudgetPolicy`、`GetChannelPeriodPolicy`、`SaveChannelPeriodPolicy`、`MigrateChannelBudgetPolicies`、`model.MigrateChannelUserOverridesToBudgets`。
  - 尝试隔离：`controller/relay_attempt.go` 的 `cloneRelayRequest(request dto.Request)`。
- **管理 API**：`GET/PUT /api/channel/:id/period-policy`（Read / Operate）、`POST /period-policy/preview`（Read）、`GET /period-policy/targets`（Read）。

---

## 2. 策略配置、时段规则与迁移回滚

- **写入与额度边界**：写入体为 `{expected_revision, config}`，config 显式含 `{schema_version: 2, default_on_exceed, schedules, budgets}`。`default_on_exceed` 为 `{mode: reject|fallback, channel_id, model}`，行级额外允许 `inherit`。额度为 int64，`limit` 范围 `0..common.MaxPeriodQuota`（`10^15`，位于 `2^53` 内；0 表示不限，不提供零额度封禁，不再支持 `null` 继承）。
- **持续累计扩展字段**：config 可选 `model_usage_tracking_enabled: boolean` 与 `model_usage_tracking: {first_enabled_at, enabled_at, disabled_at}`，行可选 `counter_source: "continuous_model"`；均非必填。无历史配置默认关闭，旧客户端保存省略开关时保留服务端旧值，显式 `false` 才关闭；切换时间与来源由服务端决定，客户端不得篡改历史，持久化复用原 TEXT 配置，无新增表或环境变量。
- **时段与预算行**：行结构 `{id, name, enabled, scope: user|pool, window: daily|weekly|occurrence, schedule_id, models, limit, on_exceed, created_at}`。`models` 去空白/去重/排序，空匹配所有模型，非空按本次预算匹配模型精确匹配（未降级=客户端原始模型，降级后=目标 `RoutingModel()`，普通渠道上游映射别名不参与）。行名 1..80 字；上限 128 行、64 时段（含停用）；`occurrence` 必引有效时段。
- **优先级与时间边界**：分组键 `(scope, window, models)` 内按 `date_range > weekly > 无时段行` 解析，再叠个人提额（日/周按计划行序取首个有效提额，`occurrence` 仅作用于匹配 `budget_id`），其他分组与池子上限仍同时约束。`date_range` 按服务器 `time.Local` 解析 `[start, end)`，存 `start_at/end_at`；`weekly` 用周一=0 + `HH:mm`（支持跨周）；拒绝 DST 不存在/歧义边界与同级同指标相交。
- **身份与生命周期**：ID/`created_at` 服务端生成，`new-` 临时 ID 请求内归一。改名/调额不换计数身份；变更 `models`/窗口/`occurrence` 时段时更新 `created_at`（新身份无计数时据此定 `tracking_since`，已有共享计数仍复用旧起点）。正在计量的时段边界不可修改；已保存行/时段从提交列表移除则转为停用，预览不持久化。
- **错误码与动作归一**：旧错误码仅属 `scope=user` 且 `models` 为空的行（`channel_user_daily_quota_exceeded` / `channel_user_weekly_quota_exceeded`），按模型/池子/整段统一 `channel_period_quota_exceeded`。行级 `on_exceed` 优先，`inherit` 回落 `default_on_exceed`；行级 `channel_id=0` 表示同渠道换模型（要求 `models` 非空且目标不在该集合，显式指向本渠道亦归一为 0），策略级禁止指向自身。
- **统一入口与旧能力下线**：`CheckSelectedChannelPeriodLimits` 不按 `revision=0` 早退，旧日/周独立检查与上下文键已删除；渠道旧日/周列仅留 `json:"-"` 供迁移，旧 `user-daily-quota`/`user-weekly-quota`/`period-rules` 端点返回 404，`user-limit-overrides` 仅管并发，携旧日/周字段返回 HTTP 400 且 `success=false`。
- **迁移与回滚**：主节点启动迁移仅转换显式 `schema_version=1` 或无策略记录的旧列（v2 跳过，单渠失败记日志继续，重入不提 revision；未知/缺失版本、null、空正文读取报 503 不得当不限）。回滚须回退代码并恢复上线前三张旧表备份与新覆盖表状态（首次升级前无新表则删），且必须以旧版实际编译二进制演练验证，不能用新版 v1 兼容代替；两仓同版本发布，ai-fund 以真实响应生成 v2 fixture 对齐。

---

## 3. HTTP 额度超限一次降级

- **触发范围与顺序**：每次超限最多切 1 个目标渠道+模型，默认拒绝；**仅精确 HTTP Chat / Messages / Responses 三入口可降级一次**（与 `RetryTimes` 无关），WebSocket、异步任务与 Midjourney 执行同一额度检查但不自动降级。路由预检早于视觉辅助、预扣与源并发租约（已有普通尝试租约须先释放）；任何上游副作用、输出、资金会话或已降级状态禁止再切；目标失败不走第三渠道，恢复后新请求回到原选渠。
- **目标全量校验**：目标须重新验证 Token 模型、固定渠道、有效组 Ability、启用状态、端点、全部适用预算、资金与并发（503 不可读不降级）。
- **克隆隔离与字段保留**：`cloneRelayRequest` 克隆 Responses 请求时不得调用带业务过滤的 `MarshalJSON`（防止模型映射前别名误删 `thinking_budget:0`），须经无该方法的局部定义类型做 JSON 深复制，最终出站再按映射后模型过滤；普通请求同样须保留显式零值与指针/切片隔离。适配器与出站 JSON 除顶层 `model` 与 `false` `stream` 省略外须保留全部客户端字段；不因 `previous_response_id`、文件、容器、`encrypted_content`、`redacted_thinking` 等上游状态字段提前拒绝（交目标上游判定，拒绝即返回真实错误、不第三跳）。
- **模型归属与审计**：`OriginModelName` 保持客户端原始审计值，`RoutingModelName` 表示目标，价格经 `Resolve/FreezeBillingModelName` 冻结（目标映射计费开关生效）；Advanced Custom 预检/发送与正向结算模型预算累计一律用 `info.RoutingModel()`。阶梯表达式留到真实输入估算阶段，纯预检仅判分组免费语义。成功日志写 `other.admin_info.channel_limit_fallback`，亲和性不把备用误记为原路由成功。
- **HTTP Compact 同渠道降级**：用 `relay.ShouldHandleResponsesCompactPassthrough(info)` 识别全部 Compact 模式（V1 path、历史 body bridge、V2 HTTP，不能只按 URL）。仅允许同物理渠道换模型，跨渠道保持来源 429；目标经 `PrepareResponsesCompactPassthrough` 按目标 `RoutingModel()` 完成能力/价格/预算检查，仅局部替换原始 body 顶层 `model`，保留未知字段/显式零值/加密内容。

---

## 4. 校验矩阵与回归测试锚点

| 条件 | 结果 |
|---|---|
| 策略不存在 / 未知或缺失版本或空正文 | `revision=0` 旧列派生视图 / 503（不改原数据、不当不限） |
| 版本过期 / 参数或时间非法 | `409 channel_period_policy_conflict` / `400 invalid_channel_period_policy` |
| `user-limit-overrides` 带旧日周字段 | HTTP 400 + `success=false` |
| 额度耗尽 / 策略或计数不可读 | `429`（`skipRetry`，三 HTTP 入口可一次降级） / `503`（不降级） |
| 目标无权或停用 / 无法保留请求字段 | `403` 或 `400 channel_limit_fallback_unavailable`（零上游） |
| HTTP Compact 跨渠道目标 / 目标预检失败 | 保持来源 429 / 返回目标预检错误（零上游/扣费/日志，不第三跳） |

- **测试锚点**：`service/channel_budget_plan_test.go`、`service/channel_budget_migrate*_test.go`、`model/channel_period_policy_database_test.go`、`controller/channel_period_policy_test.go`、`controller/channel_limit_fallback*_test.go`（主/preflight/compact/boundary/model）、`controller/relay_attempt_responses_test.go`；`relaykit` 独立 `GOWORK=off go build ./...`。
