# 11 月 27 日合并的 Responses 协议差异

对照 `accb26db3`（合并前）、`7426c5da3`（合并）和 `de755affe`（已核对的线上镜像）。线上镜像与本轮修改前的 `262d2ce93` 在相关控制器和 relay 行为上一致。以下结论来自前后版本代码和已存在的回归记录，线上发生情况以实际会话为准。

| 发现 | 触发及影响 | 证据 |
| --- | --- | --- |
| `response.interrupt` 被本地拒绝 | Codex 发送中断时，合并前原样上送，合并后网关返回 `400 invalid_request`。轮次刚完成时的 `response.cancel` 也从交给上游变为本地拒绝。 | 旧 `controller/responses_websocket.go:541-546`，合并 `relay/responses_websocket.go:185-192`，线上 `relay/responses_websocket.go:186-202`。 |
| 终态之后的上游帧交付 | 复核纠正此前的丢帧判断。`inbox` 是无缓冲通道。若轮次退出而接收方已经离开，上游读取协程会等 `state.done`，再按空闲连接路径交付。带缓冲的是客户端控制队列，迟到的控制需要在轮次与空闲连接之间可靠交接。 | 旧 `controller/responses_websocket.go:606-626`，线上 `relay/responses_websocket.go:204,231-249,683-690,972-1007`。 |
| 上游 `1009` 被改写成 `1011` | 上游在活跃轮次以内用 `1009` 拒绝过大消息时，新处理器统一转成内部错误。Codex 在还没读到响应文本时会按 `1009` 走专门的报文过大错误分支。 | 旧 `controller/responses_websocket.go:574-582,809-821`，合并 `relay/responses_websocket.go:629`，线上 `relay/responses_websocket.go:568-575`。[Codex 关闭码处理](https://github.com/openai/codex/blob/rust-v0.172.0/codex-rs/codex-api/src/endpoint/responses_websocket.rs#L1078-L1088) |
| 普通 `response.create.event_id` 上游可见性变化 | 合并前沿用原始 JSON 中的事件 ID。合并后网关用于本地错误归因，普通上游帧移除该字段。公开的 Responses WebSocket `response.create` 规格列出 `stream_id`。依赖旧 `event_id` 的私有上游及调用方待核实。 | 旧 `controller/responses_websocket.go:345-356`，线上 `relay/responses_websocket.go:1185-1205,1225-1254`。[公开事件规范](https://developers.openai.com/api/reference/resources/responses/websocket-events#response.create) |

此前对 `de755affe` 的隔离审查还复现过两种重试行为。复用备用连接后，唯一一次重试会再次命中备用。上游送空错误对象时可能重发生成请求。旧版已经有空错误归类为 502 的逻辑。备用重选及账务问题的合并前后归因待核实。出处为 Codex 会话 `01a21be2-08e1-7913-bb8f-5e1c6babc3ff` 第 97 轮及现有源码 `relay/responses_websocket.go:386,1287-1338`。

握手查询参数与安全元数据、普通与 Compact 交替、`response.cancel` 在途处理已有受控上游回归。11 月 27 日的验证记录在 `.trellis/tasks/11-27-integrate-main-build-bak/research/verification.md`。

## 修改前基线

在生产转发代码变更前向现有控制器测试补充协议断言。终态后原样收到 `codex.rate_limits` 并在同一连接续轮的场景通过。上游在首帧前及空闲时显式发送 `1009` 的两项用例都收到 `1011`，复现关闭码差异。
