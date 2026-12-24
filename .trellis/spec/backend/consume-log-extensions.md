# 消费与错误日志扩展契约

> 约束 API 消费/错误日志的 `other` 扩展字段：原始 `User-Agent` 管理员审计、Anthropic `output_config.effort` 与高级自定义渠道最终思考强度同步。通用日志层级与脱敏见 [日志规范](./logging-guidelines.md)。

---

## 一、API 请求原始 User-Agent 审计

### 1. 适用范围与签名
- **范围**：API 消费日志（`RecordConsumeLog`）与错误日志（`RecordErrorLog`）的 `other.admin_info.user_agent`。登录日志 `other.user_agent`、管理操作审计及异步任务后续结算日志不在本合同内。该值可伪造，不得作身份或安全判定依据。
- **签名**：`appendRequestUserAgent(c *gin.Context, other map[string]any) map[string]any`、`formatUserLogs(logs []*Log, startIdx int)`。

### 2. 核心契约
- `RecordConsumeLog` 与 `RecordErrorLog` 必须在 `common.MapToJsonStr` 序列化 `Other` 之前调用 `appendRequestUserAgent`。
- 唯一写入来源为 `c.Request.Header.Get("User-Agent")`，**不得**解析、trim、截断、改大小写或标准化，也**不得**采用调用方预置的 `admin_info.user_agent`。
- 非空 UA 写入 `other.admin_info.user_agent`（按需建 map，保留 `quota_saturation` 等已有管理员字段）；UA 为空、`c == nil` 或 `c.Request == nil` 时不写该字段，并清除调用方预置的同名值。
- 管理员日志保留 `admin_info`，前端仅在管理员上下文且字段非空字符串时展示（标签走 `User Agent` i18n，历史缺失不显空行）；普通用户与公共 Token 日志必须经 `formatUserLogs` 删除整个 `admin_info`。
- 复用 `Log.Other` JSON 字符串，不新增数据库列或迁移，兼容 SQLite/MySQL/PostgreSQL 与独立日志库。

---

## 二、Anthropic Reasoning Effort 消费日志

### 1. 适用范围与签名
- **文件所有权**：`relay/claude_reasoning_effort.go` 独占解析与渠道门禁；`relay/claude_handler.go` 仅在透传路径与普通路径各保留一次窄调用，主链路不得复制 `gjson` 解析或另建状态。
- **签名**：
  - `syncAnthropicReasoningEffort(info *relaycommon.RelayInfo, outputConfig []byte)`
  - `syncAnthropicReasoningEffortFromRequestBody(info *relaycommon.RelayInfo, requestBody []byte)`

### 2. 核心契约
- 仅对 `constant.ChannelTypeAnthropic` 生效；非 Anthropic 渠道、空 `RelayInfo` 或未初始化 `ChannelMeta` 时不得修改 `RelayInfo.ReasoningEffort`。
- **普通路径**：必须在 `RemoveDisabledFields` 与 `ApplyParamOverrideWithRelayInfo` 之后，从实际发往上游的最终 JSON 的 `output_config.effort` 同步，禁止在参数覆盖前取值。
- **透传路径**：跳过最终 JSON 重建与参数覆盖，直接从已解析的 `dto.ClaudeRequest.OutputConfig` 提取，不得为日志重新读取或编码完整请求体。
- **类型与清空**：只接受 JSON string；缺失、空值或非字符串时清空旧值，避免跨渠道重试残留。严禁根据 `thinking.budget_tokens` 反推 `low/medium/high`。
- **输出**：由 `service.GenerateTextOtherInfo` 将非空 `RelayInfo.ReasoningEffort` 写入 `other.reasoning_effort`。

---

## 三、高级自定义渠道思考强度消费日志

### 1. 适用范围与签名
- **文件所有权**：`relay/advanced_channel_reasoning_effort.go` 独占以下入口（`dto` 来自 `relaykit/dto`），适用于 `constant.ChannelTypeAdvancedCustom` 的 OpenAI Chat、Responses、Claude 与 Gemini 文本请求（不限 GPT 模型前缀，同步与流式共用请求准备阶段）：
  - `syncAdvancedChannelReasoningEffortFromBody(info *relaycommon.RelayInfo, body []byte)`
  - `syncAdvancedChannelReasoningEffortFromRequest(info *relaycommon.RelayInfo, request dto.Request)`
- 复用 `RelayInfo.GetFinalRequestRelayFormat()`、`service.GenerateTextOtherInfo` 与既有 `other.reasoning_effort`，不新增 API、数据库列或环境变量。记录值为出站参数，不代表上游必然遵从；不记录正文、对话、凭据或隐藏思考。

### 2. 协议字段映射与核心契约

| 最终请求协议 | 明确强度字段 |
|---|---|
| OpenAI Chat | `reasoning_effort`；缺失、null 或空串时回退 `reasoning.effort`（顶层非字符串且非 null 时不回退） |
| OpenAI Responses | `reasoning.effort` |
| Claude Messages | `output_config.effort` |
| Gemini GenerateContent | `generationConfig.thinkingConfig.thinkingLevel`，兼容 `thinking_config` / `thinking_level`（蛇形对象优先于驼峰，null 别名不覆盖驼峰；同对象内非空 `thinking_level` 优先） |

- **隔离性**：仅高级渠道 helper 修改高级渠道强度；普通 OpenAI/DeepSeek/OpenRouter/Anthropic 渠道行为不变。
- **取值时机**：非透传路径在转换、模型映射、禁用字段及参数覆盖完成后的最终 JSON 中按 `GetFinalRequestRelayFormat()` 取值（含 Chat 经 Responses 桥接）；透传路径直接从原入站 DTO 提取，不得读取适配器改写副本、重消费 body reader 或为日志重序列化。
- **原值与清理**：只接受 JSON 字符串并保留原大小写；缺失、空串、非字符串或未知最终协议先清空旧值。每次主渠道尝试由 `resetMainRelayAttemptFields` 清空 `ReasoningEffort`、`FinalRequestRelayFormat` 并重建仅含入站协议的 `RequestConversionChain`，防止前次尝试残留。
- **不推导原则**：严禁依据 `enable_thinking`、`thinking.budget_tokens`、reasoning Token 或模型默认值推导强度；日志处理不修改请求正文、模型路由或计费；日志缺失不新增请求错误。

---

## 四、回归测试锚点

- **User-Agent**：`go test ./model -run 'UserAgent' -count=1`（真实 SQLite 写入消费/错误日志、覆盖预置 UA、保留其他 `admin_info`、空 UA/nil 上下文不 panic、`formatUserLogs` 剥离 `admin_info`）。
- **Anthropic & 高级渠道**：`TestSyncAnthropicReasoningEffort`、`TestAdvancedChannelReasoningEffortFields`、`TestAdvancedChannelReasoningEffortHandlers`、`TestResetMainRelayAttemptReasoningEffort`。
- **命令**：`go test -race ./relay ./controller -run 'TestAdvancedChannelReasoningEffort|TestResetMainRelayAttemptReasoningEffort|TestSyncAnthropicReasoningEffort' -count=1`、`go test ./relay/... ./service ./controller -count=1`、`go vet ./model ./relay/... ./service ./controller`、`cd web && bun run typecheck && bun run build && bun run i18n:sync`。
