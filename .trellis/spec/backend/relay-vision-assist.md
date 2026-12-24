# Relay 视觉辅助契约

> 约束视觉辅助的主链路薄层接入、Gemini Native 请求构造、Responses 工具输出改写与独立消息审计生命周期。用户意图驱动、有界多图分批、HybridCache 缓存键与 WorkBuddy 过滤见 [Relay 视觉辅助分批与缓存契约](./relay-vision-assist-batching-cache.md)；审计记录关联见 [消息审计控制面契约](./message-audit-control-plane.md)。

---

## 一、主链路薄层接入与错误隔离

### 1. 所有权与签名
- `relay/vision_assist.go` 独占 `ContextKeyVisionAssistPrepared` 读写、渠道元信息初始化、模型映射与视觉辅助 Relay 实现：
  - `PrepareRequestForSelectedChannel(c *gin.Context, info *relaycommon.RelayInfo) *types.NewAPIError`
  - `ResetRequestPreparation(c *gin.Context)`
  - `isRequestPreparationComplete(c *gin.Context) bool` / `markRequestPreparationComplete(c *gin.Context)`
- `controller/relay_error_log.go` 独占 Relay 错误日志门禁与入库：`recordRelayErrorLog(c, err)` / `shouldRecordRelayErrorLog(c, err)`。
- `controller/relay.go` 仅在每次渠道尝试开始调用 `ResetRequestPreparation`，并在既有失败点调用 `recordRelayErrorLog`；`relay/compatible_handler.go` 与 `relay/claude_handler.go` 仅凭 `isRequestPreparationComplete` 决定是否跳过重复 `InitChannelMeta` 与 `ModelMappedHelper`。

### 2. 核心契约
- **准备顺序与重试隔离**：每次渠道重试必须先克隆原请求、清理 `ChannelMeta` 与 attempt 字段，再 `ResetRequestPreparation`。选定渠道后 `PrepareRequestForSelectedChannel` 必须先完成元信息初始化与模型映射，再标记已准备并调用 `service.ApplyVisionAssist`；准备失败必须在主请求预扣费之前返回。
- **独立 handler 兼容**：已准备请求跳过重复初始化与映射并深拷贝已改写 `RelayInfo.Request`；未经过 Controller 主循环的独立调用仍执行原有初始化与映射。
- **嵌套辅助上下文**：切入辅助渠道前必须快照主请求准备状态，切入后重置让辅助 handler 按辅助渠道初始化与映射；返回后必须恢复主请求准备状态与全部原 context key，严禁将辅助渠道 ID、密钥、模型或日志上下文泄漏至主请求。
- **错误日志与封禁隔离**：`recordRelayErrorLog` 仅在 `types.IsRecordErrorLog(err)` 且「全局错误日志开启或 `vision_assist_failure_reason` 非空」时写入（经 `MaskSensitiveErrorWithStatusCode` 脱敏，合并 `ContextKeyLogOther`、亲和性与耗时，不记正文/图片/凭据）。视觉辅助预处理失败直接记日志并结束请求，**严禁调用 `processChannelError` 导致主渠道被自动封禁**。

---

## 二、端点模式与 Gemini Native 请求构造

### 1. 签名
```go
func buildVisionAssistRequest(setting dto.ChannelVisionAssistSettings, prompt, userMessage string, images []VisionAssistImage) *dto.GeneralOpenAIRequest
func (m *Message) SetMediaContent(content []MediaContent)
func (m *Message) ParseContent() []MediaContent
func resolveVisionAssistEndpointMode(configuredMode string, channelType int, modelName string) string
func validateVisionAssistEndpointMode(mode string, channelType int) error
func prepareVisionAssistRequest(c *gin.Context, parent *relaycommon.RelayInfo, request *dto.GeneralOpenAIRequest, channelModel *model.Channel) (*visionAssistPreparedRequest, *types.NewAPIError)
func buildVisionAssistGeminiRequest(c *gin.Context, request *dto.GeneralOpenAIRequest) (*dto.GeminiChatRequest, error)
```

### 2. 核心契约
- **单条 user 辅助消息**：`buildVisionAssistRequest` 只生成一条 `role="user"` 消息，顺序固定为：视觉辅助 prompt →（非空时）用户问题块 →（多图时）多图联合分析说明 → 按序的 `图片 <index>：` 标记与 `MediaContent{Type: ContentTypeImageURL, ImageUrl: *MessageImageUrl}`。
- **媒体内容契约**：写入 `dto.Message.Content` 必须用 `SetMediaContent`，`ParseContent()` 必须可读回 `[]dto.MediaContent`（不可直接赋值后依赖旧 `[]any` 路径）。
- **端点校验**：`gemini_native` 仅允许 Gemini 或 Vertex AI 辅助渠道，其他渠道须提前返回配置错误并禁止重试，不得静默降级。
- **干净 Gemini body**：`buildVisionAssistGeminiRequest` 只生成单个 `contents[0]`（`role="user"`），`parts` 仅含非空 `text` 与经 `service.GetBase64Data` 转出的图片 `inlineData{mimeType, data}`；非空且非 `user` 角色消息（`assistant`/`system`/`tool`）必须跳过（空 role 可兼容读内容但输出仍固定 `user`）；不得携带 OpenAI/Claude 残留字段。
- **错误边界**：`request == nil` 返回 `request is nil`；无有效 part 返回 `vision assist Gemini request has no content`；取图失败返回 `get file data from '<identifier>' failed: ...`。

---

## 三、Responses 工具输出视觉辅助

### 1. 签名
```go
func extractOpenAIResponsesVisionAssistImages(request *dto.OpenAIResponsesRequest) []VisionAssistImage
func rewriteOpenAIResponsesVisionAssistRequest(request *dto.OpenAIResponsesRequest, results []VisionAssistResult, stripImage bool) error
```

### 2. 核心契约
- 普通 Responses 消息扫描 `content` 数组；`function_call_output` 与 `custom_tool_call_output` 必须扫描 `output` 数组。触发仅依据存在有效 `type=input_image`，不得依赖工具名、`call_id` 或相邻调用项。
- `image_url` 兼容字符串与 `{url, detail, mime_type}` 对象；JSON 编解码必走 `common.Marshal/Unmarshal`；无有效图片时 caller 调用 0 次且不得重序列化 `request.Input`。
- `VisionAssistImage.MessageIndex` 为改写前顶层输入项索引，插入新消息不得破坏后续映射；同一顶层工具输出的多图仅生成一条汇总识图文本，保留全部非图片项相对顺序。
- **写回位置**：`function_call_output` 在原 `output` 首图前写 `input_text`；`custom_tool_call_output` 按 `strip_image` 删除或保留图片，并将识图文本写入**紧邻其后的普通 `type=message, role=user` 消息**（防止目标转换器过滤自定义工具项导致描述丢失）。`strip_image=false` 保留原图并仍注入描述。

---

## 四、真实调用的独立消息审计生命周期

- **签名**：`callVisionAssistModel(c, info, request, images)`、`captureVisionAssistMessageAuditWithWriter(c, parent, assistInfo, request, writer) visionAssistMessageAudit`、`(audit) finalize(apiErr)`。
- **capture 时机与 DTO**：必须在 `prepareVisionAssistRequest` 成功之后、token 估算之前 capture，且直接使用已完成协议转换与模型映射的 `prepared.req`（支持 OpenAI Chat/Responses、Claude Messages、Gemini Native 四种最终 DTO），严禁捕获主请求或转换前中间请求。
- **独立 ID 与缓存边界**：每次真实尝试以 `assistInfo.RequestId` 建独立 `vision_assist` 记录，用父 `RelayInfo.RequestId` 建立 `related_request_id` 关联（见 [消息审计控制面契约](./message-audit-control-plane.md)）。缓存命中不进入 caller、不得伪造记录；内部重试每次进入 caller 各生成一条记录。
- **统一 defer finalize**：capture 后立即注册 `defer func() { audit.finalize(apiErr) }()`（使用命名返回值 `apiErr`），确保 token/定价/并发/预扣/上游/响应任意失败路径都能收口为 `failed`（写稳定错误码与 HTTP 状态，缺省 500），成功收口为 `succeeded`（HTTP 200 + 映射后消费日志模型）。`CaptureMessageAudit` 返回 false 或 writer 不完整时 finalize 为 no-op，不阻断业务；不保存上游响应正文。

---

## 五、回归测试锚点

- `TestMessageParseContentSupportsTypedMediaContent`、`TestBuildVisionAssistRequestKeepsTypedMediaContentParsable`、`TestValidateVisionAssistEndpointModeRejectsGeminiNativeUnsupportedChannel`、`TestBuildVisionAssistGeminiRequestUsesCleanUserContent`
- `TestRequestPreparationStateLifecycle`、Controller 错误日志开关与视觉失败隔离测试
- `TestApplyVisionAssistRewritesOpenAIResponsesToolOutputs`、`TestRewriteOpenAIResponsesVisionAssistRequestKeepsCustomToolImage`、`TestApplyVisionAssistSkipsOpenAIResponsesToolOutputWithoutImage`、`TestApplyVisionAssistReusesDuplicateOpenAIResponsesToolImages`
- `TestCaptureVisionAssistMessageAuditUsesPreparedProtocolRequest`、`TestVisionAssistMessageAuditFinalizesFailureAndSkipsUnavailableCapture`、`TestCallVisionAssistModelRejectsConcurrencyBeforeUpstream`
- 命令：`go test -race ./controller ./relay ./service -run 'VisionAssist|RelayErrorLog|RequestPreparationState' -count=1`、`go vet ./controller ./relay ./service`。
