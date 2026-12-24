# Relay 零额结算契约

> 约束文本计费收口（`PostTextConsumeQuota` → `SettleBilling(..., 0)` + `NeedsRefund()` 兜底门禁）下的两类零额结算：流式 `client_gone` 本地估算 usage 与 Flower2API 可信本地进度标签。计费模型快照与阶梯预扣见 [Relay 计费模型快照与阶梯预扣契约](./relay-billing-model.md)。

---

## 一、流式 client_gone 本地估算 usage 零额结算

### 1. 适用范围与签名
- **触发条件**：修改文本流式 usage 生成、`PostTextConsumeQuota`、本地 token 估算、`StreamStatus`、预扣/结算、用户/渠道/token 统计、消费日志或 `quota_data` 写入。统一在文本计费收口处理，严禁把该判断复制到各渠道 adapter。
- **签名**：
```go
func PostTextConsumeQuota(ctx *gin.Context, relayInfo *relaycommon.RelayInfo, usage *dto.Usage, extraContent []string)
func shouldSkipClientGoneLocalUsageBilling(ctx *gin.Context, relayInfo *relaycommon.RelayInfo, usage *dto.Usage) bool

const ContextKeyLocalCountTokens ContextKey = "local_count_tokens"
const StreamEndReasonClientGone StreamEndReason = "client_gone"
```

### 2. 核心契约
- **六项联合命中条件**：仅当 `relayInfo != nil`、`relayInfo.IsStream == true`、`relayInfo.StreamStatus != nil`、`EndReason == StreamEndReasonClientGone`、`usage != nil` 且 `GetContextKeyBool(ctx, ContextKeyLocalCountTokens) == true` 全部成立时触发。**严禁把所有 `client_gone` 一律免费**——无本地估算标记的可信上游 usage 与正常结束的本地估算均走原消费结算；`usage == nil` 走既有无计费信息路径。
- **零额结算与退款门禁**：在用户/渠道统计、`RecordConsumeLog` 与 tiered billing 之前调用 `SettleBilling(ctx, relayInfo, 0)`。仅当零额结算报错**且** `relayInfo.Billing != nil && relayInfo.Billing.NeedsRefund()` 时调用一次 `Billing.Refund(ctx)` 兜底；`NeedsRefund() == false` 严禁退款，避免资金已提交时二次退款。
- **统计与审计隔离**：命中后严禁调用 `UpdateUserUsedQuotaAndRequestCount`、`UpdateChannelUsedQuota`、token 消费统计或 `RecordConsumeLog`（会间接污染 `quota_data`）。当 `constant.ErrorLogEnabled == true` 时写一条 `type=5`、`quota=0` 错误审计（`ErrorLogEnabled == false` 不强制写库），将 `billing_skipped_reason=client_gone_local_usage`、`local_count_tokens=true`、`usage_billing_path=local` 与 `estimated_*` 放入 `other.admin_info`（普通用户日志会剥离 `admin_info` 与 `stream_status`）；结算失败时额外写 `admin_info.billing_settlement_failed=true` 与 `admin_info.billing_refund_fallback_triggered=true|false`。

### 3. 校验矩阵与测试锚点

| 条件 | 行为 |
|---|---|
| 流式 `client_gone` + `local_count_tokens=true` + `usage != nil` | `SettleBilling(..., 0)`，不写消费日志/统计/`quota_data`；`ErrorLogEnabled=true` 写 `type=5, quota=0` 错误审计 |
| 零额结算失败且 `NeedsRefund()=true` vs `false` | `true` 调 `Refund(ctx)` 一次；`false` 不调退款；均在 `admin_info` 如实标记 |
| `client_gone` 无本地标记 / 本地标记但非 `client_gone` | 走正常消费结算 |

- 命令：`go test -race ./service -run 'ClientGone|TextQuotaGuard' -count=1`、`go test ./service ./model -run 'ClientGone|TextQuota|ConsumeLog|QuotaData' -count=1`。

---

## 二、Flower2API 本地进度标签零额结算

### 1. 适用范围与签名
- **配置与信号**：渠道 `setting` 布尔字段 `trust_flower2api_local_response`（默认关闭）；可信上游返回 HTTP 200 与单一精确响应头 `X-Flower2API-Local-Response: agy_agent_summary`；内部 `dto.Usage.LocalResponse` 标记已确认本地结果，经 `PostTextConsumeQuota` → `SettleBilling(ctx, relayInfo, 0)`。

### 2. 核心契约
- **严格联合判定**：仅管理员在可信 Flower2API 渠道开启；Claude 适配器读取渠道设置与单一精确上游回执并消费该头后再转发正文，客户端请求头与用量 JSON 严禁设置 `LocalResponse`。
  - **JSON**：解析成功 + 文本内容 + `end_turn` + 明确零用量。
  - **SSE**：`message_start` 零用量 + 文本增量 + `message_delta`（`end_turn` 且零用量）+ `message_stop` + 正常结束。
  - 缺省关闭、回执缺失/重复、流未完成、聚合/分时缓存用量或服务端工具用量非零时，一律回落原解析与结算规则（严禁把所有零输出 SSE 当本地回包）。
- **零额归还与对账**：已确认本地结果跳过流式输入估算兜底及倍率/阶梯价/工具附加费；准入仍可预扣，确认成功后以 0 结算归还当笔钱包/订阅与令牌预扣。成功日志入/出/额度为 0，记 `other.local_response=agy_agent_summary` 与上游请求 ID 对账；结算报错记错误日志，且仅 `Billing.NeedsRefund() == true` 时退款兜底。

### 3. 回归测试锚点
- `TestClaudeFlower2APILocalSummaryStreamUsage`、`TestClaudeFlower2APILocalSummaryJSONUsage`、`TestPostTextConsumeQuotaReturnsAgentSummaryReservation`、`TestPostTextConsumeQuotaAgentSummarySettlementFailure`、`TestClaudeLocalSummaryLargeHistorySettlesOnceAsZero`。
