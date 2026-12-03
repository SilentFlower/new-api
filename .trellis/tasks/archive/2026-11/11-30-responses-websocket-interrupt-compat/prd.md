# 兼容 Codex Responses WebSocket 中断

## 目标

恢复 new-api 合并前的 Responses WebSocket 中断、迟到取消与关闭码语义，让客户端能在同一连接正确处理终态后的消息并继续会话。

## 背景

- 11 月 27 日的合并 `7426c5da3` 采用主线 WebSocket 处理器。定制基线 `accb26db3` 会把 `response.interrupt` 交给同一上游连接。线上镜像 `de755affe` 会返回 `400 invalid_request`。证据见 `controller/responses_websocket.go@accb26db3:541` 和 `relay/responses_websocket.go:186`。
- Codex CLI 0.172.0 发送带 `response_id` 和 `mode` 的中断事件。取消路径会等待匹配的上游确认，终态和确认可能先后到达。[Codex CLI 0.172.0 源码](https://github.com/openai/codex/blob/rust-v0.172.0/codex-rs/codex-api/src/endpoint/responses_websocket.rs#L888-L990)

## 需求

1. 接受 `response.interrupt`，将原始事件发往产生目标响应的同一上游连接，保留 `response_id`、`mode` 和扩展字段。覆盖生成中发送与生成刚结束时到达两种正常时序。
2. 向客户端交付上游的 `response.interrupt.accepted` 或 `response.interrupt.failed`，保留它与本轮终态的相对顺序。中断确认只处理对应控制事件。本轮计费、退款和并发释放仍由已经定义的生成终态或异常退出决定。
3. 原有 `response.cancel`、普通和 Compact 多轮、上游连接复用及现有拒绝和重试约束继续生效。中断只关联本连接的目标响应。非法或身份不匹配的事件应得到可关联的错误。
4. 核对合并前后的相邻协议行为，记录确认的差异、触发条件及证据。审查范围涵盖 Responses WebSocket 普通轮次、Compact、握手和错误恢复。关闭码和重试选渠发现记录在 [合并回归审查](research/merge-regressions.md)。
5. 交付终态后紧接着到达的上游连接消息，包括中断确认和 `codex.rate_limits`。在上游连接仍可用时，把迟到的 `response.cancel` 原样交给该上游处理和回复。
6. 保留上游显式发送的 WebSocket `1009` 关闭码。客户端据此识别报文过大，活跃轮次仍执行已有异常退出处理。

## 验收标准

- [ ] 模拟上游收到原始 `response.interrupt`。确认早于终态和确认晚于终态时，客户端均能收到完整事件并在同一连接发起后续请求。
- [ ] 覆盖响应刚结束、上游拒绝中断、无匹配响应、旧响应迟到确认与下一轮的关系。每轮仅发生一次终态账务处理。中断事件本身不会产生新的生成、选渠或账务动作。
- [ ] `response.cancel`、普通多轮、Compact 原始帧及逐轮并发释放相关回归通过。
- [ ] 客户端按序收到终态及后一条限流元数据。响应结束后发送 `response.cancel` 能收到模拟上游的原始拒绝帧，随后可以在同一连接续轮。
- [ ] 上游首个响应帧前和轮次结束后显式关闭为 `1009` 时，客户端均收到 `1009`。未完成的轮次仍按原路径退款，普通断线仍以现有方式处理。
- [ ] 合并审查结论提供可复核的前后版本及代码位置，并标明生产影响的核验状态。

## 范围

本次代码交付集中在 Responses WebSocket 中断、迟到取消、终态后的帧交接和上游 `1009`。普通请求的事件 ID 与重试选渠记录在审查结果中。
