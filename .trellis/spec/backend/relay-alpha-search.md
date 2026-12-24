# Relay Alpha Search 上游透传契约

> 约束 standalone `POST /v1/alpha/search` 的透明转发、路由路径、query 冲突优先级、错误日志安全、跨重试单 BillingSession 与纯工具计费冻结快照。它不等于 Responses hosted `web_search` tool 或 Claude WebSearch 本地模拟。

---

## 1. 适用范围与签名

- **触发条件**：修改 `POST /v1/alpha/search` 的路由、校验、分发、上游 URL、响应透传、重试或纯工具计费。
- **签名**：
```go
type AlphaSearchRequest struct {
	ID              *string `json:"id,omitempty"`
	Model           string  `json:"model"`
	MaxOutputTokens *uint   `json:"max_output_tokens,omitempty"`
}

func GetAndValidateAlphaSearchRequest(c *gin.Context) (*dto.AlphaSearchRequest, error)
func AlphaSearchHelper(c *gin.Context, info *relaycommon.RelayInfo) *types.NewAPIError
func ComputeToolCallQuota(usage ToolCallUsage, groupRatio float64) ToolCallResult
func PostToolCallConsumeQuota(ctx *gin.Context, relayInfo *relaycommon.RelayInfo)
```

---

## 2. 核心契约

### 请求透传、路径与 Query
- 路由必须经过 `SystemPerformanceCheck`、`TokenAuth`、`ModelRequestRateLimit` 与 `Distribute`，不设渠道类型白名单。
- 入口仅解析调度与计费边界字段；上游 body 必须取自原始 `BodyStorage`，只写入最终模型映射并应用 Param Override，完整保留未知字段、嵌套结构与显式 `0` / `false`（严禁用封闭 DTO 重序列化）。
- 顶层 `model` 必须为唯一非空字符串（重复 `model` 拒绝，避免 `Distribute` 与 Relay 解析不一致）；`max_output_tokens` 用指针类型并复用统一 `maxTokensLimit`。
- **上游路径**：Codex 走 `<base>/backend-api/codex/alpha/search`；Advanced Custom 走匹配 route 的 `upstream_path`；其余渠道走 `<base>/v1/alpha/search`。
- **Query 冲突优先级**：渠道 URL 固定 query 优先，客户端同名键不得追加（防污染鉴权）；无冲突入站 query 保留。上游请求头由 adaptor 与 Header Override 构造，不得透传客户端 `Authorization`。

### 响应、错误与日志安全
- 任意 `2xx` 视为成功：透传原始状态码、响应 body 与允许响应头，过滤 hop-by-hop、`Content-Length` 与本实例 Request ID。
- 非 `2xx` 须在响应提交前返回 `NewAPIError` 进入现有状态码映射与重试。内部与客户端错误消息统一为 `bad response status code <status>`（可保留上游错误类型/码），**严禁记录或回传**上游错误 body、完整 URL 或 query；网络错误返回安全消息 `do request failed`。
- 作为单个非流式 JSON 值，仅在显式加入非流式保活允许列表后才允许空白心跳，且心跳不得阻断渠道重试。

### 纯工具计费快照
- 每次最终成功请求固定计为 1 次 `web_search` 工具调用，不猜测/伪造 token usage；价格经 `operation_setting.GetToolPriceForModel("web_search", billingModelName)` 解析并乘以当前分组倍率。
- 请求上游前计算并冻结 `relayInfo.ToolCallBilling = &result`，再执行预扣；结算只读该快照，严禁成功后重读可变价格。
- quota 换算使用 Checked helper；发生 `QuotaClamp`（NaN/溢出/饱和）时必须在调用 `BillingSession.Reserve` 之前返回 `400 model_price_error`（带 `skipRetry`）。
- 跨渠道重试复用同一 `BillingSession`：最终 `2xx` 才 `SettleBilling`，最终失败才 `Refund`（重试后成功不得退款）。成功消费日志记 0 token、工具次数、单价、冻结额度与分组倍率，不含请求/响应正文或凭据。

---

## 3. 校验矩阵与回归测试锚点

| 条件 | 行为 |
|---|---|
| `model` 缺失、空白或重复 / `max_output_tokens` 超上限 | `400 invalid_request`，不发上游 |
| 模型映射或 Param Override 非法 | 返回不可重试 Relay 错误 |
| 渠道固定 query 与客户端同名 | 只发渠道固定值 |
| quota 换算发生 NaN/溢出/饱和 | `400 model_price_error`（`Reserve` 之前） |
| 上游网络错误 / 非 `2xx` | 安全错误、未提交响应、按策略重试、最终失败退款、不记 body/URL/query |
| 上游任意 `2xx` | 透传成功响应并按冻结的 1 次 WebSearch 费用结算 |

- **测试覆盖**：路由与重复 `model`/零值/`max_output_tokens`；未知字段透传、三类上游路径、query 冲突优先级与 Authorization 替换；非 `2xx` 未提交与日志脱敏；`503` 重试成功不退款、最终失败退款、`QuotaClamp` 早于 `Reserve` 与冻结结算。
- **回归命令**：`go test ./controller ./dto ./relay ./relay/channel/openai ./relay/helper ./router ./service -count=1`（相关用例加 `-race`）。
