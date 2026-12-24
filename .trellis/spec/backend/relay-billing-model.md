# Relay 计费模型快照与阶梯预扣契约

> 约束渠道模型映射后的计费模型选择、价格阶段冻结、跨重试清理、消费日志模型一致，以及阶梯文本预扣倍率与 Responses WebSocket 单轮退款。流式 `client_gone` 与 Flower2API 零额结算见 [Relay 零额结算契约](./relay-zero-billing-settlement.md)，百炼决策插件结算见 [百炼决策插件计费契约](./task-plugin-bailian-decision.md)。

---

## 一、映射后按上游模型计费（快照冻结）

### 1. 适用范围与签名
- **触发条件**：修改 `use_upstream_model_for_billing`、模型映射或额度降级后查价、`RelayInfo` 路由/计费模型方法、预扣/结算/退款、任务计费上下文、消费日志模型名或 Compact 临时查价。适用于普通文本、音频/实时、图片、异步任务、Alpha Search 与 Responses Compact。
- **签名**：
```go
type ChannelSettings struct {
	UseUpstreamModelForBilling bool `json:"use_upstream_model_for_billing,omitempty"`
}

type RelayInfo struct {
	OriginModelName          string
	RoutingModelName         string
	ResolvedBillingModelName string
	*ChannelMeta
}

func (info *RelayInfo) ShouldUseUpstreamModelForBilling() bool
func (info *RelayInfo) RoutingModel() string
func (info *RelayInfo) ResolveBillingModelName() string
func (info *RelayInfo) FreezeBillingModelName(modelName string)
func (info *RelayInfo) ClearBillingModelName()
func (info *RelayInfo) FrozenBillingModelName() string
func (info *RelayInfo) BillingModelName() string
func ConsumeLogModelName(relayInfo *relaycommon.RelayInfo) string

type TaskBillingContext struct {
	OriginModelName  string `json:"origin_model_name,omitempty"`
	BillingModelName string `json:"billing_model_name,omitempty"`
}
```

### 2. 核心契约
- **文件所有权**：`relay/common/billing_model.go` 独占选择、Compact 后缀处理、冻结、清理与读取；`relay/common/relay_info.go` 仅留 `ResolvedBillingModelName` 字段（不承载 build 逻辑或 `ratio_setting` 依赖）。仓内调用方**严禁直接读写 `ResolvedBillingModelName`**，必须走 `FrozenBillingModelName()` / `FreezeBillingModelName()`。
- **模型语义与解析**：`OriginModelName` 恒为客户端原始请求模型；`RoutingModelName` 仅表额度降级目标（`RoutingModel()` 优先返它，未降级退回 `OriginModelName`）；`UpstreamModelName` 为映射后最终上游模型。`ResolveBillingModelName()` 在开关开启、`IsModelMapped=true` 且上游模型非空时用上游模型，否则用 `RoutingModel()`；原模型带 `-openai-compact` 且走上游模型计费时须经 `ratio_setting.WithCompactModelSuffix` 保留后缀。
- **冻结、重试与临时查价**：`relay/helper/price.go` 先用 `ResolveBillingModelName()` 查价/倍率/表达式，成功后调 `FreezeBillingModelName()`；`BillingModelName()` 优先返非空冻结值（上游响应改写模型名或运行时配置变化不得污染冻结值）。每次主渠道尝试开始必调 `ClearBillingModelName()` 重新解析冻结；Responses Compact 兼容路径临时查价须用 `FrozenBillingModelName()` 保存并在成功/错误返回前恢复；Compact 原始透传固定按当前 `RoutingModel()` 冻结（`use_upstream_model_for_billing` 不生效）。
- **消费方与历史兼容**：预扣、结算、工具/违规费、BillingSession、渠道测试与日志统一调 `BillingModelName()`（实际计费模型缺价格时报错指向该模型，不静默回退原模型）。消费日志主模型与消息审计 finalize 共用 `ConsumeLogModelName()`（仅留 `gpt-4-gizmo*` / `gpt-4o-gizmo*` 展示归一，查价不得用展示值；消息审计 finalize 为空时不覆盖 capture 值）。异步任务提交写入 `TaskBillingContext.BillingModelName`，历史任务缺失时依次回退 `TaskBillingContext.OriginModelName` 与任务属性原始模型。
- **计费安全边界**：本契约只决定价格配置键，不改表达式、倍率、Checked quota conversion 或结算算术；冻结模型与冻结价格快照必须同源，禁止结算阶段按可变配置重查。

### 3. 回归测试锚点
- `relay/common/billing_model_test.go`、价格/文本结算/任务/重试与 `ConsumeLogModelName` 测试、`controller/channel_limit_fallback_compact_test.go`。
- 命令：`go test -race ./relay/common ./relay/helper ./service -run 'BillingModel|MappedUpstreamModel|TaskBilling|TextQuotaSummary' -count=1`、`go test ./relay/common ./relay/helper ./relay ./service ./controller -count=1`、`go vet ./relay/common ./relay/helper ./relay ./service ./controller`。

---

## 二、阶梯文本预扣与 Responses WebSocket 退款

- **入口**：`relay/helper.ModelPriceHelper` 计算预留额度；`GET /v1/responses` 逐轮结算；`(*BillingSession).Refund` 归还本轮占用的钱包/订阅及令牌额度。
- **预扣规则**：`quota_setting.pre_consume_multiplier` 默认 `1`。阶梯文本预扣按「预计输入费用 × 该倍率」计算，预计输出 token 为 `0`（不套用历史 8,192 缺省输出上限误拦低余额用户）；客户端显式声明输出上限时保留协议上限校验，但单独增大输出上限不改变阶梯预扣。最终消费按实际适用价格与用量结算。
- **WebSocket 退款边界**：
  - 普通 WebSocket 收到 `response.created` 后发生失败（如 `response.failed`）、取消、断开或完成事件缺 usage，必须在发送终态、允许下一轮进入之前归还本轮预扣，使钱包及令牌立即恢复可用。
  - 一轮已输出内容后遇可重试上游错误时结束并退款，保证已交付内容不重复。HTTP SSE 另有独立终态与计费规则。
- **回归测试锚点**：`TestModelPriceHelperTieredInputPreConsumeMultiplier`、`TestResponsesStreamOutcomesPreserveAccounting`、`TestResponsesWebSocketRetryBeforeDelivery`。
