# 实施与验证

1. 复核 `responsesWSCallState`、`startTargetReader` 和 `readResponsesTurn` 的并发所有权。核对 Codex 发送的原始 `response.interrupt` 及终态后等待确认的实现。
2. 在独立的 `relay/responses_websocket_interrupt.go` 实现控制事件兼容。通过 `relay/responses_websocket.go` 的控制接入和事件分派复用现有上游连接。保证处在活动轮与刚释放轮之间的中断与取消只发送一次。终态后的确认和元数据继续按序交付。
3. 在上游读帧错误和空闲关闭分支保留显式 `1009`，复用既有退出与退款流程。
4. 扩展 `controller/responses_websocket_test.go`，用本地真实 WebSocket 覆盖确认在终态前后、迟到中断与取消、上游拒绝、非法响应标识、终态后元数据、显式 `1009` 和原连接续轮。使用消息或同步点安排事件顺序，检查帧、调用次数和账务。
5. 使用 `gofmt` 格式化修改的 Go 文件。执行 `go test ./controller ./relay -run 'Test(ResponsesWS|ResponsesWebSocket|ProxyResponsesWebSocket|DialResponsesWebSocket|ResponsesCompactWebSocket)' -count=1`。针对新增中断、取消、关闭码及现有多轮和并发租约执行 `go test -race`。用 `git diff --check` 核查变更。历史审查证据及本轮验证结果记入任务。
6. 复核控制接入、目标关联、终态后交付和关闭码。优先复用现有上游脚本和账务断言。兼容代码及验收用例随本次提交撤销即可回滚。后续主线同步时重跑这些用例。

Check-All 修复 `FBK-001`。在请求准备和换渠期间保持客户端读循环可读取断开信号，在写出生成请求后才等待控制帧交接。新增 `TestResponsesWebSocketDisconnectWhilePreparingAfterCancel`，与已有中断、关闭码和竞态用例一同验证。
