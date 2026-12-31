# realtime-binary-audio-billing

## Goal

- 改造 `/root/project/new-api` 的实时 WebSocket 转发与计费链路，完整支持二进制音频帧双工透传、阿里云百炼流式语音识别（`qwen-audio-4-asr-streaming`）按秒计费，根治实时 WebSocket 双重扣费缺陷，并补齐百炼实时对话模型（`qwen3.8-omni-flash-realtime`）复数用量明细与 `pcm` 采样率解析。

## Scope

- **纳入**：
  1. `/v1/realtime` 双向二进制帧透传、无顶层 `type` 文本 JSON 原样透传，以及 `run-task` 帧 `payload.model` 与连接选定模型一致性校验（含渠道模型映射改写）。
  2. 修复实时 WebSocket 双重扣费：将过程预扣与终态结算统一纳入 `BillingSession`，兼顾钱包、订阅与有限/无限令牌；余额不足时中途断开并向客户端返回可读错误帧。
  3. 百炼流式识别按 `result-generated` / `task-finished` 中的 `payload.usage.duration`（累计秒数取末值，不相加）按每分钟 1000 token（`ceil(duration)/60*1000`）折算为输入用量并计入 `TotalTokens`；中途断连未收到累计秒数时按已转发音频字节数估算（16kHz 16位单声道 32000 字节/秒，8kHz 时 16000 字节/秒）。
  4. `dto.RealtimeUsage` 兼容复数字段 `input_tokens_details` / `output_tokens_details`，`service/audio.go` 识别 `pcm`（16kHz 16-bit）与 `pcm24`（24kHz 16-bit）。
  5. 可选扩展（待用户拍板确认）：是否额外暴露 `GET /api-ws/v1/inference` 首帧选渠原生入口供百炼官方 SDK 直连。
- **不做**：
  - 不变更数据库表结构或新增迁移；不修改管理后台前端 UI；不改动录音版 `qwen-audio-4-asr` 离线转写链路与现有 HTTP 插件机制。

## Acceptance Criteria

- 通过 `wss://<host>/v1/realtime?model=qwen-audio-4-asr-streaming` 发送 `run-task`、连续二进制 PCM 帧与 `finish-task`，流式返回中间与整句识别结果及 `task-finished`，全链路不断连。
- `run-task` 中 `payload.model` 与连接模型不一致时被拒绝并返回可读错误；渠道存在模型映射时，客户端传原模型名可正常改写为上游模型名后转发。
- 一次完整的实时语音识别或实时语音对话结束后，用户余额、令牌额度、消费日志三处变动严格一致且仅扣费一次，无双重扣费。
- 客户端中途断连：有上游累计 `duration` 时按最后一次累计值扣一次；未收到过 `duration` 时按已转发音频字节数估算扣一次。
- 余额或令牌额度不足（连接前或流式过程中耗尽）时，连接被主动断开且客户端收到可读错误消息，已消费部分正常结算、未转发部分不超扣。
- 百炼 `qwen3.8-omni-flash-realtime` 返回 `input_tokens_details` / `output_tokens_details` 时音频与文本明细完整解析计费；`parseAudio` 正确按 16kHz 16-bit 计算 `pcm` 时长。
- 回归：OpenAI 文本/音频实时模型与录音版 `qwen-audio-4-asr` 行为及计费不变；新增真实 WebSocket 与数据库计费单测在 `go test -race` 下全绿，`relaykit/` 独立编译 `GOWORK=off go build ./...` 通过。
