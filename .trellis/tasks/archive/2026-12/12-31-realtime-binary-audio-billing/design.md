## 技术方案设计：realtime-binary-audio-billing

### 1. 现有约束与真实锚点

#### 1.1 现网实测复现证据（ACK `fw.xhgj100.com`）
- 使用 ACK 真实账号（`user_id=59`，`tokens.id=55`，`unlimited=false`）调用 `wss://fw.xhgj100.com/v1/realtime?model=qwen3.8-omni-flash-realtime`（消费日志 `id=11862726`）：
  - **双重扣费实锤**：调用后 `user.quota -2`、`token.remain_quota -2`、`token.used_quota +2`，而 `user.used_quota +1`、`logs.quota = 1`。
  - **复数字段解析丢失实锤**：百炼 `response.done` 返回 `{"total_tokens":27,"input_tokens":25,"output_tokens":2,"input_tokens_details":{"text_tokens":25},"output_tokens_details":{"text_tokens":2}}`，因 `dto.RealtimeUsage` 只声明单数 `input_token_details` / `output_token_details`，日志中 `text_input=0, text_output=0, audio_input=0, audio_output=0`，实际应扣约 3 quota 却被错误钳位为 1 quota。
- 直连百炼 `wss://<WorkspaceId>.cn-beijing.maas.aliyuncs.com/api-ws/v1/inference`（`qwen-audio-4-asr-streaming`）已实测验证真实事件序：`run-task` → `task-started` → 16kHz/8kHz PCM 二进制帧 → 多条 `result-generated`（定稿句带 `payload.usage.duration` 累计秒数）→ `finish-task` → `task-finished`（带最终累计 `payload.usage.duration`）。

#### 1.2 涉及模块与真实符号
- `relay/websocket.go`：`WssHelper`（L18–61）
  - **渠道映射重置隐患**：`controller/relay.go:294` 先执行 `PrepareRequestForSelectedChannel` 完成 `InitChannelMeta` 与 `ModelMappedHelper` 并置 `ContextKeyVisionAssistPrepared=true`；但 `WssHelper:19` 无条件再次调用 `info.InitChannelMeta(c)`（`relay/common/relay_info.go:357–358`），将 `UpstreamModelName` 重置为 `RoutingModel()` 且清除 `IsModelMapped`，会导致渠道模型映射丢失。须参照 `relay/compatible_handler.go:28–31` 通过 `isRequestPreparationComplete(c)` 保留已完成的映射。
- `relay/channel/openai/relay_realtime.go`：`OpenaiRealtimeHandler`、`preConsumeUsage`
  - 当前 L43–52 `writeClient`/`writeTarget` 固定调用 `helper.WssString`（硬编码 `WriteMessage(1, ...)` 文本帧且无写超时）；L84、L157 `ReadMessage()` 丢弃 `messageType`；L94、L167 无条件对每帧调用 `common.Unmarshal` 导致二进制首包即报错断连。
  - 当前 L176 未判空 `realtimeEvent.Response` 存在 nil 解引用风险；L127/L194/L234/L268 跨两个读 goroutine 与主 goroutine 无锁并发读写 `localUsage`/`usage` 存在数据竞争；L262–264 收到 `errChan` 错误后仅打日志不向客户端发送可读错误帧就直接断开连接。
- `service/quota.go`：`calculateAudioQuota`（L49–86）、`PreWssConsumeQuota`（L90–157）、`PostWssConsumeQuota`（L159–273）
  - 双重扣费根因：`PreWssConsumeQuota` 绕过 `relayInfo.Billing` 直接调 `PostConsumeQuota` 扣钱包/令牌，且忽略 `tiered_expr` 与 `relayInfo.PriceData.UsePrice`（误读 legacy `relayInfo.UsePrice`）；断开后 `PostWssConsumeQuota` 调 `SettleBilling` 仅减去 `BillingSession.GetPreConsumedQuota()`（初始为 0），导致余额和令牌再次被扣。
  - 表达式与对账隐患：`PostWssConsumeQuota` 仅传 `P/C/Len` 遗漏 `BuildTieredTokenParams` 的 `ai`/`ao`/`cr` 变量；且在 `SettleBilling` 前就更新了 `UpdateUserUsedQuotaAndRequestCount` 并在结算失败时仍按目标额落消费日志。
- `service/billing_session.go` & `service/funding_source.go` & `relay/common/billing.go`：`BillingSession.ReserveBeforeSubmit`（L172–209）、`BillingSession.Settle`（L48–86）、`WalletFunding.PreConsume`（原子 `model.TryReserveUserQuota`）、`SubscriptionFunding`（`model.PostConsumeUserSubscriptionDelta` 行锁防超扣）
- `service/tiered_settle.go`：`BuildTieredTokenParams`（L75–176）、`TryTieredSettle`（L244–275）
- `service/text_quota.go`：`noteQuotaClamp`（L195–202，包内非导出函数）
- `relay/helper/common.go`：`WssString`（L299）、`WssError`（L321）
- `relaykit/dto/realtime.go`：`RealtimeUsage`（L40–46）、`RealtimeEvent`（L24–34）
- `service/audio.go`：`parseAudio`（L10–33，仅被 `service/token_counter.go:252,264` 调用）
- `relay/channel/advancedcustom/adaptor.go`：`DoRequestWith`（L291–306，已对 `RelayModeRealtime` 走 `channel.DoWssRequest` 并将 `https`/`http` 自动转 `wss`/`ws`）、`doNativeResponse`（L364–373，走 `openaiAdaptor.DoResponse` → `OpenaiRealtimeHandler`）
- `controller/relay.go` & `controller/relay_attempt.go`：`Relay`（L77–375）、`prepareMainRelayBilling`（L127–166）、`finalizeMainRelayBilling`（L20–31）

#### 1.3 遵循的仓库硬约束
- **JSON 规范（`CLAUDE.md`）**：根模块严禁直接用 `encoding/json` 编解码，统一使用 `common.Marshal` / `common.Unmarshal`；`relaykit/` 独立模块使用 `kitutil.Unmarshal` / `kitutil.Marshal`，修改后必须验证 `GOWORK=off go build ./...`。
- **计费安全红线（`.agents/rules/billing.md`）**：严禁裸强转浮点配额，必须使用 `common.QuotaRoundChecked` / `common.QuotaFromDecimalChecked`，捕获 `*common.QuotaClamp` 记录到 `relayInfo.QuotaClamp`（经 `attachQuotaSaturation` 写 `other.admin_info.quota_saturation`）；上游/客户端时长与 token 数须防负数、NaN/Inf 与 int32 溢出。
- **保护标识与零迁移**：不修改 `new-api` / `QuantumNous` 标识；不改数据库 Schema。

---

### 2. 方案对比（最简基准 vs 双入口扩展方案）

| 维度 | 方案 A：聚焦 `/v1/realtime` 完备打通 4 项交接改造（推荐基准） | 方案 B：方案 A + 新增 `GET /api-ws/v1/inference` 原生百炼 SDK 入口 |
| --- | --- | --- |
| 核心思路 | 复用现有 `/v1/realtime?model=...` 完整中间件链（`TokenAuth` + `ModelRequestRateLimit` + `Distribute` + `Relay` + 重试/并发守卫/审计）与「高级自定义」渠道透传，集中修好二进制双工转发、单次精准计费、百炼按秒计费及复数字段/`pcm` 兼容 | 在方案 A 基础上，参照 `controller/responses_websocket.go` + `relay/responses_websocket.go`，新增 `GET /api-ws/v1/inference` 路由、升级后读取首帧 `run-task` 提取 `payload.model` 的内部 Gin runner、`ali` 渠道 WS 拨号适配及 `task-failed` 错误帧封装 |
| 改动范围 | `relay/websocket.go`<br>`relay/channel/openai/relay_realtime.go`<br>`relay/helper/common.go`<br>`service/quota.go`<br>`service/audio.go`<br>`relaykit/dto/realtime.go`<br>对应定向测试文件（约 260–320 行生产代码） | 方案 A 全部文件 +<br>`router/relay-router.go`<br>`controller/dashscope_ws.go`<br>`relay/dashscope_ws.go`<br>`relay/constant/relay_mode.go`<br>`relay/channel/ali/adaptor.go`<br>（额外增加约 380–480 行路由/选渠/重试/超时胶水代码） |
| 优点 | 1. 100% 精准匹配 `flower-enterprise/new-api-handoff.md` 与 `probe.mjs` 契约<br>2. 零新增路由与定制中间件调度器，天然继承渠道重试、软额度、并发守卫、模型映射、计费表达式与监控审计<br>3. 上游合并冲突面最小，验证闭环极清晰 | 额外支持阿里云官方 DashScope Python/Java/Go SDK 通过替换 `base_websocket_api_url` 直接接入，无需客户端改连 `/v1/realtime?model=...` |
| 风险 / 限制 | **限制**：写死路径 `/api-ws/v1/inference` 且不在查询串传 `model` 的阿里云官方 DashScope SDK 无法直连，调用方需连 `/v1/realtime?model=<模型名>`（`flower-enterprise` 与 `probe.mjs` 已按此接入） | 1. 新增独立于 `Relay` 主循环的首帧选渠状态机，需重复维护首帧超时、限流、重试、并发守卫与连接级异常清理<br>2. 上游开源 `QuantumNous/new-api` 尚未确立该路由协议（Issue `#8730` 仍 open），后续同步上游存在长期维护成本 |
| 取舍结论 | ✅ **推荐作为默认基准**：完全覆盖所有既定业务需求与验收脚本，无多余抽象层 | ⏸️ **备选（需用户显式拍板）**：仅当近期确有未改造的阿里云官方 DashScope SDK 必须直连 `new-api` 时启用 |

> **关键待拍板点**：因用户早前曾提及「自己实现下 `GET /api-ws/v1/inference`」，随后又提供明确走 `/v1/realtime?model=qwen-audio-4-asr-streaming` 的交接文档与 `probe.mjs`，将在「开工 Brief」中显式列出方案 A（推荐）与方案 B 的取舍请用户拍板。

---

### 3. 精确契约与数据/接口变更

> **持久化状态与数据库迁移**：**无**（零新表、零新列、零迁移）。消费日志 `logs` 与 `logs.other` 沿用现有结构。

#### 3.1 改动 1：保留渠道映射 + 双向二进制帧透传 + `run-task` 模型防篡改

1. **保留 `WssHelper` 模型映射（`relay/websocket.go`）**：
   - `WssHelper` 开头参照 `relay/compatible_handler.go:28–31` 改为：
     ```go
     prepared := isRequestPreparationComplete(c)
     if !prepared {
         info.InitChannelMeta(c)
         if info.Request != nil {
             if err := helper.ModelMappedHelper(c, info, info.Request); err != nil {
                 return types.NewError(err, types.ErrorCodeChannelModelMappedError, types.ErrOptionWithSkipRetry())
             }
         }
     }
     ```
   - 保护已由 `PrepareRequestForSelectedChannel` 计算好的 `info.UpstreamModelName` 与 `info.IsModelMapped` 不被覆盖。
2. **WS 帧发送辅助（`relay/helper/common.go`）**：
   - 新增 `WssMessage(c *gin.Context, ws *websocket.Conn, messageType int, data []byte) error`：判空后调用 `ws.WriteMessage(messageType, data)`。保留 `WssString` / `WssObject` / `WssError` 原签名兼容不变。
3. **双工转发与写超时（`relay/channel/openai/relay_realtime.go`）**：
   - `writeClient(messageType int, message []byte) error` 与 `writeTarget(messageType int, message []byte) error` 分别持有 `clientWriteMu` / `targetWriteMu`，在写入前设置有限写超时（数据帧 `10s`，错误帧 `2s`，参照 `relay/responses_websocket.go:1120–1132`），再调用 `helper.WssMessage`。
   - `requestplugin.NewRealtime` 的文本回调包装为 `writeClient(websocket.TextMessage, msg)` 与 `writeTarget(websocket.TextMessage, msg)`。
   - **二进制帧（`messageType == websocket.BinaryMessage`）**：
     - 客户端 → 上游：不反序列化 JSON、不经 `plugins.ClientEvent`，先执行流式余额预扣检查（见 3.2/3.3），通过后按 `websocket.BinaryMessage` 原样转发，仅在 `writeTarget` 成功后累加 `audioBytes`。
     - 上游 → 客户端：不反序列化 JSON、不经 `plugins.ServerEvent`，按 `websocket.BinaryMessage` 原样转发（并调用 `info.SetFirstResponseTime()`）。
   - **文本帧（`messageType == websocket.TextMessage`）**：
     - OpenAI 协议消息（含顶层 `"type"`）沿用现有插件与 token 统计逻辑；收到客户端 `session.update` 时同步更新 `info.InputAudioFormat` / `info.OutputAudioFormat`（非空覆盖），与 `session.created`/`session.updated` 对齐。
     - 非 OpenAI 协议文本消息（如百炼 `{"header":{...},"payload":{...}}`，无顶层 `"type"`）：`common.Unmarshal` 到 `dto.RealtimeEvent` 得到 `Type == ""` 后原样透传，不报错。
     - 非法 JSON 文本帧沿用原错误处理。
4. **`run-task` 模型校验与映射改写（`relay/channel/openai/relay_realtime.go`）**：
   - 针对 `realtimeEvent.Type == ""` 的客户端文本帧，解析百炼信封结构体（`header.action`/`header.task_id` 与 `payload.model`/`payload.parameters.{format,sample_rate}`）。
   - 当 `header.action == "run-task"` 时（**包含同一连接后续发起的 `run-task`**）：
     - `reqModel := strings.TrimSpace(payload.model)` 为空直接拒绝（HTTP 400 / `ErrorCodeInvalidRequest`）。
     - 对比 `origin := strings.TrimSpace(info.OriginModelName)` 与 `upstream := strings.TrimSpace(info.UpstreamModelName)`（`upstream == ""` 时取 `origin`）：
       - `reqModel == upstream`：通过，原样转发；
       - `origin != "" && reqModel == origin`：通过，使用 `sjson.SetBytes(message, "payload.model", upstream)` 改写 `payload.model` 后转发，保持其余字段不变；
       - 其余情况：**拒绝**，返回可读错误（`run-task payload.model %q does not match connection model %q`）。
     - **保护利益与影响**：防止客户端按便宜模型建连计费、却在 `run-task` 指定高价模型白嫖上游；合规客户端无感知，带模型映射的别名调用自动改写生效。

#### 3.2 改动 2：根治 Realtime 双重扣费 & 余额不足中途断开（`service/quota.go` + `relay_realtime.go`）

1. **统一单次配额计算函数 `computeWssQuota`（`service/quota.go`）**：
   - `PreWssConsumeQuota` 与 `PostWssConsumeQuota` 共用同一计算口径：
     - 清洗 `usage` 各计数字段（任何 `< 0` 钳位为 `0`，防负扣费）。
     - 将 `*dto.RealtimeUsage` 转换为 `*dto.Usage`（`PromptTokens = InputTokens`, `CompletionTokens = OutputTokens`, `TotalTokens = TotalTokens`, `PromptTokensDetails = InputTokenDetails`, `CompletionTokenDetails = OutputTokenDetails`），并提取 `tieredUsedVars = billingexpr.UsedVarsByHash(snap.ExprString, snap.ExprHash)`，调用 `TryTieredSettle(relayInfo, BuildTieredTokenParams(billingUsage, false, tieredUsedVars))`：
       - 仅用 `p` 的表达式（如 `tier("原价", p * 2.054795)`）：`P = InputTokens`，与录音版 `qwen-audio-4-asr` 完全同构；
       - 使用独立音频变量 `ai`/`ao` 的表达式：`BuildTieredTokenParams` 自动扣除 `p`/`c` 中的音频部分并给 `AI`/`AO` 赋值，过程预扣与终态结算完全一致。
     - 非 `tiered_expr` 时按 `relayInfo.PriceData`（`UsePrice` / `ModelPrice` / `ModelRatio` / `GroupRatioInfo.GroupRatio`，修复原 `PreWssConsumeQuota` 误读 legacy `relayInfo.UsePrice` 与重查不同步倍率的问题）调用 `calculateAudioQuota`：
       - 若 `usage.InputTokens > 0 && InputTokenDetails.TextTokens == 0 && InputTokenDetails.AudioTokens == 0`，将 `usage.InputTokens` 回退计入 `InputDetails.TextTokens`（输出同理），防止缺明细的上游被误钳位为 1 quota。
     - 当 `usage.TotalTokens <= 0`（或免费模型计算为 0）时返回 `quota = 0`。
     - 通过包内 `noteQuotaClamp(relayInfo, clamp)` 记录饱和事件。
2. **改造 `PreWssConsumeQuota` 为累计水位原子预扣（`service/quota.go`）**：
   - 入参 `usage` 为**当前连接累计用量**，返回 `(targetQuota int, err error)`（调用方用 `max(0, targetQuota - prevTargetQuota)` 得到单轮 `quota` 传给 `requestplugin.ServerEvent`）：
     - 若 `relayInfo.PriceData.UsePrice`：按次模型已在 `prepareMainRelayBilling` 预扣全额，直接返回 `(targetQuota, nil)`。
     - 计算 `targetQuota`；若 `targetQuota <= 0` 直接返回 `(0, nil)`。
     - 统一经 `relayInfo.Billing.ReserveBeforeSubmit(targetQuota)` 执行原子预扣（不保留 `Billing == nil` 冗余钱包手动预扣分支，收口单一资金真源；若付费路径异常出现 `relayInfo.Billing == nil` 则直接报错拒绝）：
       - 钱包路径：原子 `model.TryReserveUserQuota` + `PreConsumeTokenQuota`（令牌失败自动回滚钱包）；
       - 订阅路径：原子 `model.PostConsumeUserSubscriptionDelta`（行锁防超额）+ `PreConsumeTokenQuota`（令牌失败自动回滚订阅）；
       - 同步更新 `s.preConsumedQuota`、`s.tokenConsumed`、`s.extraReserved` 与 `relayInfo.FinalPreConsumedQuota`。
     - 失败且为额度不足时，封装为带本地化可读文案的 `*types.NewAPIError`（`http.StatusForbidden` + `ErrOptionWithSkipRetry()` + `ErrOptionWithNoRecordErrorLog()`）。
3. **终态结算 `PostWssConsumeQuota` 与账务一致性（`service/quota.go`）**：
   - 计算目标 `quota`；当 `usage.TotalTokens == 0` 置 `quota = 0`。
   - **先执行 `SettleBilling(ctx, relayInfo, quota)`，再按实际结算结果更新统计与消费日志**：
     - 正常路径（`SettleBilling` 返回 `nil`）：
       - 仅结算 `delta = quota - s.preConsumedQuota`（`0` 零扣、正数补尾差、负数自动退差）；
       - `settledQuota := quota`；更新 `UpdateUserUsedQuotaAndRequestCount(userId, settledQuota)`、`UpdateChannelUsedQuota(channelId, settledQuota)`、`RecordRelayChannelUserQuotaUsage` 并写 `RecordConsumeLog(..., Quota: settledQuota)`；
       - **对已发生单轮费用略超余额的策略**：
         - **二进制音频流（事前守卫）**：每包转发前校验，未转发不计入，故终态必满足 `quota <= preConsumedQuota`，不会超额也不会欠费；
         - **OpenAI `response.done` / 百炼末报时长超估算（事后单轮已由上游执行）**：钱包模式沿用 `new-api` 流式统一策略（`WalletFunding.Settle` 补扣正差额，余额可短暂为负以覆盖已发生上游成本，并立即断连阻止下一轮，`settledQuota == quota` 全链路 1:1 一致）；订阅模式因 `PostConsumeUserSubscriptionDelta` 行锁禁止超额，`SettleBilling` 返回失败时，实际已扣额为 `preConsumedQuota`，此时**不伪装按目标额入账**：`settledQuota` 取 `relayInfo.Billing.GetPreConsumedQuota()`（仅当 `settledQuota > 0` 更新已用统计），消费日志记录实际已扣 `Quota: settledQuota`，并在 `other.SetAdmin("settlement_error", err.Error())` 与 `other.SetAdmin("expected_quota", quota)` 保留未收齐差额供运维核账。
4. **移除 `OpenaiRealtimeHandler` 退出前多余的 `preConsumeUsage`**：
   - 连接结束后不再调用 `PreWssConsumeQuota`，直接汇总未并入的 `localUsage` / `dashScopeTracker` 终态用量返回给 `WssHelper` → `PostWssConsumeQuota` 一次性结算。

#### 3.3 改动 3：百炼流式语音识别按秒计费与中途断连估算（`relay_realtime.go` + `service/audio.go`）

1. **百炼服务端事件解析**：
   - 针对 `realtimeEvent.Type == ""` 的上游文本帧，解析 `header.{event,task_id}` 与 `payload.usage.duration`（`*float64`）。
   - 关注 `result-generated`、`task-finished`、`task-failed`。
   - **累计秒数取末值规则**：仅当 `duration != nil && !math.IsNaN(d) && !math.IsInf(d, 0) && d > 0` 时覆盖写入对应 `task_id` 的 `reportedDuration`（绝不累加，也不让缺失/0/非法值覆盖已有正值）。
2. **单连接多任务跟踪器 `dashScopeUsageTracker`**：
   - 维护 `completedDuration float64`、`activeTaskID string` 与 `tasks map[string]*dashScopeTaskState`（`reportedDuration`、`hasReportedDuration`、`audioBytes`、`bytesPerSecond`）。
   - `bytesPerSecond` 规则：收到 `run-task` 时，仅当 `format` 为空/`"pcm"`/`"wav"` 且 `sample_rate == 8000` 取 `16000`；其余一律取 `32000`（16kHz 16-bit 单声道，不采信任意超大采样率防逃费）。
   - `task-finished` / `task-failed` 到达时，将该任务有效时长折叠进 `completedDuration` 并从 `tasks` 删除（内存 O(1) 有界）。
   - **终态有效秒数**：`completedDuration + Σ(unfinished tasks)`，单任务有 `hasReportedDuration` 取 `reportedDuration`，否则取 `float64(audioBytes) / bytesPerSecond`。
   - **过程预扣估算秒数**：`completedDuration + Σ(unfinished tasks 的 max(reportedDuration, float64(audioBytes)/bytesPerSecond))`，按整秒门槛（`math.Ceil(estSec) > lastReservedSec`）触发 `PreWssConsumeQuota`（每秒最多 1 次，不在 100ms 热路径高频查库）；若终态实报秒数略小，由 `SettleBilling` 自动退差。
3. **秒数折算函数沉入 `service` 包（`service/audio.go`）**：
   - 新增导出函数 `ConvertAudioDurationToTokens(relayInfo *relaycommon.RelayInfo, duration float64) int`：
     - 非法/非正值（`<= 0` / NaN / Inf）返回 `0`；
     - 调用 `tokens, clamp := common.QuotaRoundChecked(math.Ceil(duration) / 60.0 * 1000)`，并通过包内 `noteQuotaClamp(relayInfo, clamp)` 记录饱和审计。
   - 填入 `dto.RealtimeUsage`：`InputTokens += tokens`、`TotalTokens += tokens`、`InputTokenDetails.AudioTokens += tokens`。

#### 3.4 改动 4：百炼实时对话复数字段兼容与 `pcm` 采样率修复

1. **`relaykit/dto/realtime.go`**：
   - 为 `*RealtimeUsage` 实现 `UnmarshalJSON(data []byte) error`（使用 `kitutil.Unmarshal`，不引入根模块依赖）：同时解析单数 `input_token_details`/`output_token_details` 与复数 `input_tokens_details`/`output_tokens_details`（单数优先，缺失回退复数）；`MarshalJSON` 保持默认不变。
2. **`service/audio.go`**：
   - `parseAudio(audioBase64 string, format string)` 对 `format` 做 `strings.ToLower(strings.TrimSpace(format))`：
     - `"pcm16"`, `"pcm24"`：`len(audioData)/2`、24000 Hz；
     - `"pcm"`：`len(audioData)/2`、16000 Hz（修复百炼 4 倍高估）；
     - `"g711_ulaw"`, `"g711_alaw"` 及 `default`：保持 8kHz 8-bit 兼容。

#### 3.5 可选扩展（仅当用户拍板选方案 B 时启用）
- 在 `router/relay-router.go` 注册 `GET /api-ws/v1/inference`，参照 `controller/responses_websocket.go` 升级 WS 后读首帧 `run-task` 提取 `payload.model`，执行标准限流/选渠/预扣并把首帧交接给 `OpenaiRealtimeHandler`，同时在 `relay/channel/ali/adaptor.go` 补充 `RelayModeRealtime` 拨号路径。

---

### 4. 并发、超时与失败回滚路径

#### 4.1 并发安全、写超时与 Goroutine 零泄漏
- **消除原代码数据竞争**：
  - 引入 `stateMu sync.Mutex` 统一保护 `sumUsage`、`localUsage`、`dashScopeTracker`、`lastReservedTarget`、`lastReservedSec`、`fatalAPIErr` 以及 `info` 上跨协程读写字段（`InputAudioFormat`、`OutputAudioFormat`、`RealtimeTools`、`IsFirstRequest`）。
  - 删除无用的死通道 `sendChan` / `receiveChan` 与重复日志行。
- **有限写超时防慢客户端阻塞**：
  - 参照 `relay/responses_websocket.go:1120–1132`，`writeClient` 与 `writeTarget` 每次写前设置有限截止时间（常规帧 `10s`，错误帧 `2s`）；任何一侧写超时即视为连接失败退出，绝不长期持有 `clientWriteMu` 拖死关闭与结算。
  - 关闭流程 `closeSocketsOnce` 参照 `responsesWSSession.shutdown`：直接调用 `WriteControl(websocket.CloseMessage, ..., time.Now().Add(time.Second))`（gorilla 允许控制帧与写锁并发，无需等 `clientWriteMu`）后立刻 `Close()` 双向 socket，唤醒对端阻塞读协程。
- **两类错误终止路径与 `wg.Wait()`**：
  1. **零用量前置拒绝（Path 1）**：首帧 `run-task` 模型不匹配，或首包二进制帧转发前即余额不足且历史已转发/已消费用量为 0。此时仅关闭 `targetConn`（保留 `clientConn` 打开），`wg.Wait()` 后返回 `(fatalAPIErr, nil)`（带 `ErrOptionWithSkipRetry()` + `ErrOptionWithNoRecordErrorLog()`），由 `controller/relay.go` 统一 `finalizeMainRelayBilling`（退还初始预扣）、跳过重试、不禁用渠道、向 `clientConn` 写 `helper.WssError` 后关连。
  2. **会话中途错误（Path 2）**：已转发音频或已有累计用量后触发余额不足，或后续 `run-task` 模型不匹配。先尝试以 `2s` 写超时发送可读 `RealtimeEvent{Type: "error", ...}`（失败或超时不阻塞，直接进入关连），随后 `closeSocketsOnce` 双向发送 `ClosePolicyViolation` 并关闭 socket，`wg.Wait()` 后返回 `(nil, finalUsage)` 给 `WssHelper` → `PostWssConsumeQuota` 结算已消费用量。
  3. **正常关闭 / 客户端强杀 / 上游断连 / `c.Done()`（Path 3）**：`closeSocketsOnce` 双向关闭（上游先关闭时先发 `CloseNormalClosure` 给客户端），`wg.Wait()` 等待双协程退出后再汇总 `finalUsage` 返回结算。
- **二进制帧先验额再转发不变量**：
  - 客户端二进制帧在 `writeTarget` 之前按 `forwardedBytes + len(msg)` 校验整秒水位预扣；余额不足则不转发且不计 `audioBytes`；若预扣成功但 `writeTarget` 失败亦不计 `audioBytes`，终态 `SettleBilling` 自动退还多预扣差额。

#### 4.2 异常值与回滚保护
- `duration` / `tokens` 校验：忽略 NaN/Inf/负数；秒数折算经 `service.ConvertAudioDurationToTokens` → `common.QuotaRoundChecked` + `noteQuotaClamp`，触发饱和自动写入 `other.admin_info.quota_saturation`。
- 原子预扣回滚：完全复用 `BillingSession.ReserveBeforeSubmit`（钱包/订阅成功但令牌失败时自动回滚 funding；Path 1 退费时 `BillingSession.Refund` 同步退还 funding + `extraReserved` + token）。

---

### 5. 真实行为验证计划

所有测试集中在少量聚焦测试文件，使用 `testify/require` + `testify/assert`，基于真实 `httptest.Server` WebSocket 与真实内存 SQLite 数据库（拒绝纯 mock 自嗨断言）：

1. **`relaykit/dto/realtime_test.go`**（独立模块验证）：
   - `RealtimeUsage` 解析 OpenAI 单数键、百炼复数键、两者并存优先级与 `null`/空对象。
   - 运行 `cd relaykit && GOWORK=off go test ./... && GOWORK=off go build ./...`。
2. **`service/wss_quota_test.go`**（真实 SQLite DB + `PreConsumeBilling` 真实 `BillingSession` + `PostWssConsumeQuota` + `RecordConsumeLog`）：
   - **双重扣费回归**：多轮 `PreWssConsumeQuota` + 终态 `PostWssConsumeQuota`，断言 `user.quota` / `user.used_quota` / `token.remain_quota` / `token.used_quota` / `logs.quota` 严格 1× 一致（覆盖 `ModelRatio`、仅 `p` 的 `tiered_expr`、含 `ai`/`ao` 的混合 `tiered_expr`，以及 `trusted=true` 大余额用户）。
   - **多预扣退差**：流式预扣高于最终 `duration` 实报额度时，终态自动退差且三处对账一致。
   - **余额不足与订阅超限终态一致性**：钱包不足、有限令牌不足（验证 funding 回滚）、订阅不足时 `PreWssConsumeQuota` 拒绝；并验证「预扣失败后继续执行完整终态结算」场景下钱包补扣与订阅超限落账（`logs.quota == 实际已扣额` 且 `admin_info` 含 `settlement_error` 与 `expected_quota`）。
   - **`parseAudio` 与 `ConvertAudioDurationToTokens`**：验证 `pcm`（16kHz 16-bit）、`pcm16`/`pcm24`（24kHz 16-bit）、`g711_*` 时长计算及极大秒数触发 `QuotaClamp` 落盘 `admin_info.quota_saturation`。
3. **`relay/channel/openai/relay_realtime_test.go`**（真实 `httptest.Server` WS 环回）与 **`relay/websocket_test.go`**（`WssHelper` 完整映射链）：
   - `WssHelper` 完整链验证：`PrepareRequestForSelectedChannel` 设置模型映射后，经 `WssHelper` 传到 `OpenaiRealtimeHandler` 的 `UpstreamModelName` 不被重置，`run-task` 原模型名自动改写为映射后上游名。
   - 双向二进制帧逐字节原样透传；无顶层 `type` JSON 透传；`result-generated` 多次累计 `duration`（2 → 4 → `task-finished` 4）取末值 4s 折算 67 tokens 不相加。
   - `run-task` 篡改模型名或空模型名被拒（首帧返回非重试 `NewAPIError`，第 2 任务保留第 1 任务用量并发送可读 `error` 帧断开）。
   - 客户端中途断连：有累计 `duration` 按末值结算；无 `duration` 按已转发字节 / 32000（及 8kHz / 16000）估算。
   - 慢客户端/拥塞写超时与中途余额耗尽：验证不会死锁、客户端收到可读错误帧、后续帧不再转发、已转发部分精准扣一次。
   - OpenAI Realtime 回归：含百炼复数 `input_tokens_details` 的 `response.done`、`response == nil` 防 panic、`session.update` 同步 `pcm`。
4. **门禁校验**：
   - `go test -race ./relay/... ./service/...`、`go vet ./...`、`cd relaykit && GOWORK=off go test ./... && GOWORK=off go build ./...`；
   - 写后执行只读红队 `ftl red-team --mode diff`（最多 2 轮停损）；
   - 发版后使用 `probe.mjs` 按交接文档做真机实测验收。
