# Relay Responses WebSocket 生命周期与首帧配置契约

> 约束 `GET /v1/responses` WebSocket 代理的选渠隔离、多轮连接复用、控制事件与关闭码、首响应计时（`frt`）、失败退款可见性以及客户端首帧等待期限配置。Compact 透传规则见 [Relay Responses Compact 契约](./relay-alpha-search-compact.md)，单轮并发租约见 [渠道单用户并发限制契约](./channel-user-concurrency.md)。

---

## 一、选渠隔离、多轮复用、控制事件与首响应

### 1. 签名与文件所有权
- `middleware/responses_websocket_channel.go` 独立承载 WS 选渠（**不得**为与 HTTP 共用而重构抽离上游 `middleware.Distribute`，允许受测试保护的局部重复）：
  - `SelectResponsesWebSocketChannel(c *gin.Context, modelName string, retryParam *service.RetryParam) (*model.Channel, *types.NewAPIError)`
  - `ValidateResponsesWebSocketModelAccess(c *gin.Context, modelName string) *types.NewAPIError`
  - `ResponsesWebSocketChannelSupportsModel(channel *model.Channel, modelName string) bool`
- 首响应计时：`GenRelayInfoResponses(c, request)`、`(*RelayInfo).SetFirstResponseTime()`。

### 2. 选渠与换渠恢复契约
- **首轮与续轮**：非 Upgrade 的 `GET /v1/responses` 返回 `400 invalid_request`。路由先读首个 `response.create` 再验基础 model 权限并选渠；同连接仅允许一个 active turn，后续 turn 优先复用当前渠道并重验模型与分组资格。
- **WS 与 HTTP 分发对齐**：WS 独立实现须与 HTTP 同步复核 Token 权限、指定渠道状态、亲和性命中与失效清理、auto group、随机选渠、Advanced Custom `/v1/responses` path/model 约束及 `SetupContextForSelectedChannel`。普通 HTTP 分发仅无可用渠道返回 `error.code=model_not_found`，其余错误保持空 `error.code`；WS 内部返回标准 `NewAPIError`，本地封套含数字 `status`（与 `NewAPIError.StatusCode` 一致），恢复信号沿用 OpenAI WebSocket 恢复协议。
- **失格恢复**：当前渠道失格时先关旧上游并释放租约；**无 `previous_response_id` 的完整请求**在同客户端连接上复用首轮选渠重连新上游（Token 权限/指定渠道/亲和/Compact/预算仍生效）；**带非空 `previous_response_id` 的增量请求**严禁跨渠或删 ID 重发，必须在预扣与上游前返回 `400 previous_response_not_found`（`error.param=previous_response_id`）并关闭连接。后续 turn 超 Token 模型权限保持 `403 access_denied` 不换渠。
- **首帧重试与计费隔离**：新连与复用连接共用轮次重试——完整输入首帧报告可重试业务错误时按亲和/指定渠道/重试次数换渠并复用同一笔预扣，日志归最终渠道；收到可交付帧、取消、带上游用量/输出的失败帧或带 `previous_response_id` 时保留本轮结果。失败轮次退款必须在发终态给客户端**之前**对下一轮鉴权与预扣可见（计费会话用真实客户端连接识别 WS；并发鉴权在预扣期标耗尽的有效 Key 退款转正时恢复，停用/到期 Key 仍拒）。
- **并发与审计清理**：每 turn 在预扣与上游前获并发租约、终态或异常时释放，空闲连接占 0 名额；`ClearResponsesCompactAudit` 仅清上轮 `admin_info.responses_compact`，不删 `quota_saturation` 等其他管理员字段。

### 3. 控制事件、关闭码与首响应计时
- **关闭码**：发送后直接断线向客户端关 `1011`；上游显式发报文过大 `1009` 时，活动轮与空闲连接均向客户端透传 `1009`（活动轮按失败释租约并退款）。
- **`response.interrupt` 与迟到 `response.cancel`**：
  - `response.interrupt`（`{"type":"response.interrupt","response_id":...,"mode":"discard_partial_items"}`）校验字符串 `response_id` 匹配当前轮（空闲连接可受该物理上游最后一轮 ID）及可选 `stream_id`，保留原始 `mode` 与扩展字段；无效 ID/不匹配/无可用上游返本地 `400 invalid_request`（保留请求 `event_id`/`stream_id`）。
  - 空闲转发迟到 `response.cancel` 时先在同物理上游登记非空 `event_id`（同上游上限 8 个，超出返 `400 invalid_request`），在判新一轮首帧/重试/终态前将匹配上游 `error` 原样返回并删登记；归属当前生成或当前控制的错误仍交本轮处理；换上游清空登记。
  - 请求准备期间控制事件入队后立即返回客户端读循环（及时传播断连），写出生成请求后才等待轮次接手；轮次先结束时未接手控制帧走空闲路径；旧上游退出解除换渠交接等待。
  - 上游 `response.interrupt.accepted` / `failed` 原样返回，使用无缓冲交接保序，不参与下一轮首帧/终态判定，结算与释租仍归生成终态。
- **首响应计时（`frt`）**：普通与 Compact turn 均在首个上游响应消息到达事件入口时调 `SetFirstResponseTime()`（`response.created` 即可触发，仅记一次不覆盖；下一轮新建 `RelayInfo` 独立计时），消费日志写入 `other.frt = FirstResponseTime.UnixMilli() - StartTime.UnixMilli()`；仅 Ping/Pong 或无响应时保留未知，不以总耗时补造。

---

## 二、客户端首帧等待配置

### 1. 签名与管理接口
- 环境变量：`RESPONSES_WEBSOCKET_FIRST_FRAME_TIMEOUT_SECONDS`（正整数秒，仅作启动环境缺省）
- 站点 Option：`ResponsesWebSocketFirstFrameTimeoutSeconds`（`GET/PUT /api/option/`，RootAuth；保存值整数、读出字符串）
- 常量与入口（`common/responses_websocket_setting.go`、`controller/responses_websocket_first_frame.go`）：
  - `DefaultResponsesWebSocketFirstFrameTimeoutSeconds = 60`、`MaxResponsesWebSocketFirstFrameTimeoutSeconds = 9223372036`
  - `initResponsesWebSocketEnv()`、`ParseResponsesWebSocketFirstFrameTimeoutSeconds(string) (int64, error)`、`GetResponsesWebSocketFirstFrameTimeout() time.Duration`、`controller.RelayResponsesWebSocket(c)`

### 2. 核心契约
- **覆盖范围与优先级**：仅覆盖客户端握手后等待首个完整业务消息阶段（不覆盖上游流空闲超时）。有效值优先级：**有效持久化站点值 > 启动规范化环境变量 > 60 秒**；无站点记录时 OptionMap 与新连接同用环境缺省，前端不得硬编码默认值。
- **校验与并发安全**：环境缺失/非法/非正数/溢出回退 60s（0 不代表禁用，改环境须重启）；站点值仅接受 `1..9223372036` 整数秒，先校验再落库发布，历史非法值同步时拒绝不覆盖有效值。单项保存复用 `UpdateOptionsBulk` 事务错检路径（DB 失败不更新内存）。getter 与更新共用 `OptionMapRWMutex`；`constant.ResponsesWebSocketFirstFrameTimeoutSeconds` 仅启动缺省，禁作无锁热更新变量。
- **期限冻结与超时恢复**：每条新连接在读首帧前调用 `GetResponsesWebSocketFirstFrameTimeout()` 冻结 deadline（保存仅影响后续连接，多实例沿用 `SyncOptions`）；读完首帧清除 deadline，无完整首帧不选渠/不预扣/不占租约。
- **错误分类**：网络读超时返回 `type=error` 封套（`status=408`、`error.code=responses_websocket_first_frame_timeout`）并发送关闭码 `1013`（HTTP 升级状态仍为 `101`）。Gorilla 读超时后连接不可复读，须由客户端重连发完整请求，严禁循环重读原连或伪造 `response.create`。`ErrReadLimit` 保留 `1009`，正常关闭保握手，其他协议错直断；诊断仅记请求 ID/阶段/分类/期限/关闭码，不记正文或凭据。前端接入全局模型设置表单（含七语言与整数/上限校验）。

---

## 三、回归测试锚点

- 控制与关闭：`TestResponsesWebSocketRelaysControlEvents`、`TestResponsesWebSocketReusesConnectionAndSettlesEachRequest`、`TestResponsesWebSocketDisconnectWhilePreparingAfterCancel`、`TestResponsesWebSocketCloseCodes`。
- 首响应、选渠与换渠：`TestResponsesWebSocketFirstResponseTiming*`、`TestProxyResponsesWebSocketSupportsOrdinaryCompactAndOrdinaryTurns`、选渠/亲和清理/共享父并发释放与增/全量恢复测试、HTTP 分发 `error.code` 测试。
- 首帧超时与设置：环境/站点优先级、DB 写入失败回滚、期限冻结（旧连与新连独立）、`408/1013` 与重连单次结算、前端设置表单测试。
- 命令：`go test -race ./common ./controller ./middleware ./model -run 'ResponsesWebSocket' -count=1`。
