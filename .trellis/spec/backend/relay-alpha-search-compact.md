# Relay Responses Compact 透传与计费契约

> 约束 Responses Compact（V1 path、历史 body bridge、V2 HTTP/WS）的检测、基础模型选渠、渠道能力门禁、原始透传、HTTP 同渠道额度降级、严格 usage 结算与管理端渠道测试。Alpha Search 见 [Relay Alpha Search 上游透传契约](./relay-alpha-search.md)，Responses WebSocket 通用生命周期与首帧超时见 [Relay Responses WebSocket 契约](./relay-responses-websocket.md)。

---

## 1. 适用范围与签名

- **触发条件**：修改 `POST /v1/responses/compact`、`POST /v1/responses`、`GET /v1/responses`、管理端 Compact 渠道测试，或 Compact 检测、渠道开关、HTTP 同渠道降级、原始透传、usage 结算与亲和性。new-api 仅承接透传、门禁与基础模型计费，历史 body bridge 协议提升与 SSE 合成归 sub2api。
- **薄层原则**：遵循 `../guides/build-upstream-friendly-customization.md`，核心逻辑放独立文件，旧 Relay/WS/前端表单仅留窄分派。
- **签名**：
```go
// 路由：POST /v1/responses/compact, POST /v1/responses, GET /v1/responses (WS)
// 测试：GET /api/channel/test/:id?model=<基础模型>&endpoint_type=openai-response-compact

type ChannelSettings struct {
	ResponsesCompactPassthroughEnabled bool `json:"responses_compact_passthrough_enabled,omitempty"`
}

func DetectResponsesCompactMode(method, requestPath string, headers http.Header, body []byte, transport ResponsesTransport) relayconstant.ResponsesCompactMode
func ShouldHandleResponsesCompactPassthrough(info *relaycommon.RelayInfo) bool
func PrepareResponsesCompactPassthrough(c *gin.Context, info *relaycommon.RelayInfo) *types.NewAPIError
func ResponsesCompactPassthroughHelper(c *gin.Context, info *relaycommon.RelayInfo) *types.NewAPIError
func ParseResponsesCompactPassthroughUsage(raw json.RawMessage) (*dto.Usage, bool)
func normalizeResponsesCompactChannelTestModel(modelName, endpointType string) string
func testResponsesCompactPassthroughChannel(c *gin.Context, channel *model.Channel, testUserID int, startedAt time.Time, info *relaycommon.RelayInfo, request dto.Request) testResult
```

- 前端字段与存储键完全一致：`responses_compact_passthrough_enabled: boolean`（缺失默认 `false`，保存 `setting` 须保留未知 JSON 字段，无需 DB 迁移）。

---

## 2. 核心契约

### 检测、基础模型选渠与能力门禁
- **模式检测**：`POST /v1/responses/compact` 为 `v1_path`；裸 `POST /v1/responses` 按 `compaction_trigger`、`stream:true` 与精确 beta token 区分 `v1_body_bridge` / `v2_http`；`GET /v1/responses` 的 `response.create` 依同规则检出 `v2_websocket`（WS 平铺帧读顶层、包装帧读 `response` 对象，命中 V2 原帧发送保留 `event_id`/未知字段/零值）。
- **基础模型**：四种 Compact 模式的 Token 权限、分组、亲和性、初选与真实上游失败重试一律使用请求基础模型，严禁生成/查询/要求 `*-openai-compact` 模型或价格。
- **选渠后门禁**：能力开关**不得参与选渠过滤**；必须先按普通分发与亲和性选渠，再校验所选渠道的 `responses_compact_passthrough_enabled`（WS 同样在 dial 与预扣前检查，不入 connector failover）。关闭时返回 `503 responses_compact_passthrough_disabled` 并设置 `skipRetry` + `noRecordErrorLog`——不换渠、不清亲和性、不 auto-ban、不上游、不预扣。仅门禁通过后的真实上游错误服从现有重试语义。

### HTTP 同渠道额度降级
- V1 path、历史 body bridge 与 V2 HTTP 参与周期预算预检（V2 WS 不走此自动降级），完整预算规则见 [渠道周期预算与降级契约](./channel-period-budget-fallback.md)。
- 来源预算 429 解析出的目标**必须是同一物理渠道**（行级 `channel_id=0` 或同渠道 ID 换模型）；跨渠道目标保持来源 429，不调目标、不预扣、不记消费日志。
- 来源与目标分别按各自 `RoutingModel()` 走 `PrepareResponsesCompactPassthrough` 完成 Token 权限、能力、价格与预算预检（不走 `ModelMappedHelper` 或普通 converter）；目标任一检查失败须在预扣与上游前返回且不第三跳。
- 仅在同渠道降级成功时通过 `sjson.SetBytes` **只替换 HTTP 原始 body 顶层 `model`**（嵌套同名字段、未知字段、显式零值、加密内容不变）。成功后 `OriginModelName` 保留客户端基础模型，`RoutingModelName`/`UpstreamModelName`/冻结计费模型/消费日志与模型预算均归目标模型。

### 原始透传、路径矩阵与严格计费
- **跳过转换**：Compact 跳过 `ModelMappedHelper`、Param Override、disabled fields、DTO 重组与旧 `StartResponsesCompactSSEBridge`。HTTP 从原始 `BodyStorage` 读，WS 发原 frame 副本。`IsModelMapped=false`，渠道 `use_upstream_model_for_billing` 不生效。
- **路径矩阵**：V1 path → OpenAI `/v1/responses/compact`、Codex/sub2api `/backend-api/codex/responses/compact`；历史 bridge 与 V2 HTTP/WS → 保持普通 `/responses`（Codex/sub2api `/backend-api/codex/responses`）。上游鉴权由 adaptor + Channel Key 构造，剥离客户端 `Authorization`/Cookie/Host/hop-by-hop/query credential，metadata 仅走安全 allowlist。
- **旁路观测与严格 usage**：JSON/SSE/WS 均按原始字节/frame 写回并及时 flush，旁路 observer 只读不改。仅在成功终态且 usage 完整合法时调用 `PostTextConsumeQuota`——必须同时含数字 `input_tokens`、`output_tokens`、`total_tokens`，均非负、≤`common.MaxQuota` 且 `input + output == total`（显式全 0 合法，按 0 结算；cache token 亦非负且有界）。usage 缺失/null/不全/负数/溢出/总数不符或失败/取消/断连/不完整流一律 `BillingSession.Refund`，严禁本地估算或补零收费。
- 计费、消费日志主模型与模型预算累计均用本次 `RoutingModel()`，不建独立 Compact 计费体系；已有真实 WebSearch 等工具仍按原规则统计。

### 管理端渠道测试
- `endpoint_type=openai-response-compact` 使用基础模型；历史传入 `*-openai-compact` 时仅在该测试入口移除一次后缀（普通端点不改写）。
- 管理员已选定渠道、不二次选渠：建 `RelayInfo` 后先调 `PrepareResponsesCompactPassthrough`（关闭即在查价与网络前返回专用 503），仅将测试 DTO marshal 一次作合成原始 body 后直调 `adaptor.DoRequest`（跳过映射/converter/Param Override/`DoResponse`）。
- 仅支持 OpenAI、Codex（`/backend-api/codex/responses/compact`）与 Advanced Custom `converter=none`（匹配 `/v1/responses/compact` 的 `upstream_path`）；非 `none` converter 报错。非 `2xx` 不记错误 body，成功仅做严格 usage 解析，严禁将响应正文/压缩密文/凭据写入测试日志。普通渠道测试不受影响。

---

## 3. 校验矩阵与回归测试锚点

| 条件 | 行为 |
|---|---|
| 不满足 Compact 信号 | `mode=none`，普通路径不变 |
| 所选渠道关闭 Compact 透传 | `503 responses_compact_passthrough_disabled`，`skipRetry` + `noRecordErrorLog`，零上游/预扣 |
| HTTP Compact 同渠道目标可用 vs 跨渠道目标 | 同渠道仅改顶层 `model` 透传并按目标计费一次；跨渠道保持来源 429 |
| 成功终态完整合法 usage（含显式全 0） vs 缺失/非法 | 原样透传响应；合法则结算一次，非法/失败/断连则 `Refund` |
| Compact 渠道测试配了映射/Param Override/非 none converter | 映射与覆盖跳过保持基础模型；非 none converter 返回请求错误 |

- **测试与命令**：detector 信号与误匹配、四模式基础模型门禁、三 HTTP 模式同渠道/跨渠道降级、真实 `httptest` 路径与头过滤、严格 usage 边界、管理端渠道测试与 `web/` 表单 round-trip。
- `go test -race ./relay -run 'ResponsesCompactPassthrough' -count=1`、`go test -race ./controller -run 'ResponsesCompactPassthrough' -count=1`、`go test ./dto ./middleware ./relay ./relay/channel/openai ./relay/channel/codex ./controller ./service -count=1`、`cd web && bun test src/features/channels/lib/channel-form.test.ts && bun run typecheck && bun run build`。
