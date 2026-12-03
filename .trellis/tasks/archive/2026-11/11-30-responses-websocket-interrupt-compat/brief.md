# Brief — 兼容 Codex Responses WebSocket 中断

## Goal

- 恢复 new-api 的 Responses WebSocket 中断、迟到取消与报文过大信号，让客户端正确处理终态后的消息并续轮。

## Scope

- 中断事件、上游确认、终态后的转发、迟到取消和显式 `1009`。

## Non-Goals

- 普通 `response.create` 的事件 ID 和重试选渠归入合并回归审查报告。

## Technical Overview

- 原样转发 `response.interrupt`、迟到的 `response.cancel` 和上游回复。帧交接保留确认、终态和后续元数据的顺序。客户端收到上游明确发送的 `1009`。

## Context & Decisions

- **【关键决定】生成中以及响应刚结束时到达的中断，均按目标响应关联到同一连接。**
- **【重要限制】中断能否成功由上游决定。上游拒绝时会把其回复交给客户端。**
- **【关键决定】上游确认只处理对应中断，既有终态继续负责结算、退款和并发释放。**

## Acceptance

- 覆盖确认先到、终态先到、终态后元数据、迟到中断与取消、上游拒绝和 `1009`。核对原连接续轮及单次账务处理。
- 在途 `response.cancel`、普通多轮和 Compact 原始帧相关回归通过。

## Next Step

- 在 Responses WebSocket 读写路径接入控制事件和关闭码兼容。
