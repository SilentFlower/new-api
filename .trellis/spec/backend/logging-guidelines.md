# 日志规范

> 本项目的日志库、日志级别、格式与敏感数据处理规范。专项契约见 [受控 AI 入站消息持久化审计](./message-audit-ingestion.md)、[消息审计 AI 辅助审核](./message-audit-ai-review.md)、[消息审计控制面契约](./message-audit-control-plane.md) 与 [消费与错误日志扩展契约](./consume-log-extensions.md)。

---

## 概述

项目使用 **Go 标准库**（`fmt.Fprintf` 写入 `gin.DefaultWriter`/`gin.DefaultErrorWriter`），**不使用**第三方日志库（无 logrus、zap、slog）。

| 层级 | 包 | 用途 |
|---|---|---|
| **系统日志** | `common/sys_log.go` | 低层系统事件，无上下文/请求 ID |
| **应用日志** | `logger/logger.go` | 上下文感知日志，包含请求 ID |
| **数据库审计日志** | `model/log.go` | 关键业务事件持久化到 `logs` 表（支持独立 `LOG_DB`） |

---

## 日志初始化

- **文件日志**：通过 `--log-dir` CLI 参数控制（默认 `./logs`），命名 `oneapi-{timestamp}.log`，通过 `io.MultiWriter` 同时写入 stdout/stderr 与文件，每 1,000,000 条自动轮转新文件。
- **调试模式**：通过 `DEBUG=true` 环境变量启用，控制 `LogDebug` 是否输出。

---

## 日志级别

### 系统层（`common/sys_log.go`）

| 函数 | 标签 | 输出 | 用途 |
|---|---|---|---|
| `common.SysLog(s)` | `[SYS]` | stdout | 通用系统消息（迁移完成、OAuth 加载） |
| `common.SysError(s)` | `[SYS]` | stderr | 非致命系统错误（Redis 断开、缓存失败） |
| `common.FatalLog(v...)` | `[FATAL]` | stderr + `os.Exit(1)` | 无法恢复的启动错误，终止进程 |

### 应用层（`logger/logger.go`）

| 函数 | 标签 | 输出 | 条件与用途 |
|---|---|---|---|
| `logger.LogInfo(ctx, msg)` | `[INFO]` | stdout | 始终输出；正常业务事件（计费结算、任务状态变更） |
| `logger.LogWarn(ctx, msg)` | `[WARN]` | stderr | 始终输出；值得注意的非错误（额度不足、渠道自动禁用） |
| `logger.LogError(ctx, msg)` | `[ERR]` | stderr | 始终输出；请求级错误（上游错误、流解析失败） |
| `logger.LogDebug(ctx, msg, args...)` | `[DEBUG]` | stderr | 仅 `common.DebugEnabled == true`；高频调试详情 |
| `logger.LogJson(ctx, msg, obj)` | （通过 LogDebug） | stderr | 仅调试模式，用于测试 |

---

## 日志格式与请求 ID

采用**非结构化纯文本格式**（不使用 JSON）：

- **应用日志**：`[LEVEL] 2026/03/28 - 15:04:05 | REQUEST_ID | 消息内容`（`logger/logger.go` 中从 `ctx.Value(common.RequestIdKey)` 提取请求 ID，无上下文时默认 `"SYSTEM"`）
- **系统日志**：`[SYS] 2026/03/28 - 15:04:05 | 消息内容`
- **HTTP 请求日志**（`middleware/logger.go`）：`[GIN] 2026/03/28 - 15:04:05 | relay | req-id-xxx | 200 | 1.234s | 192.168.1.1 | POST /v1/chat/completions`（含路由标签、请求 ID、状态码、延迟、IP、方法、路径）
- **请求 ID**（`middleware/request-id.go`）：格式为 `timestamp + 8 位随机字符`，存入 `gin.Context`（Key 为 `X-Oneapi-Request-Id`）、注入 `context.Context` 并作为响应头返回。
- **Panic 恢复**：`middleware/recover.go` 捕获 panic 并记录值与完整堆栈跟踪。

---

## 数据库审计日志

关键业务事件持久化到 `logs` 表（`LOG_DB`）：

| 类型 | 常量 | 说明 |
|---|---|---|
| 充值日志 | `LogTypeTopup = 1` | 充值记录 |
| 消费日志 | `LogTypeConsume = 2` | API 调用消费（受 `LogConsumeEnabled` 控制，默认 `true`） |
| 管理日志 | `LogTypeManage = 3` | 管理操作 |
| 系统日志 | `LogTypeSystem = 4` | 系统事件 |
| 错误日志 | `LogTypeError = 5` | API 调用错误（受 `ERROR_LOG_ENABLED` / `ErrorLogEnabled` 控制，默认 `false`） |
| 退款日志 | `LogTypeRefund = 6` | 退款记录 |

消费/错误日志记录用户 ID、用户名、模型名、Token 数量、额度消耗、渠道信息、请求 ID、分组、使用时间与流式标志。

---

## 应该记录 vs 禁止记录

- **应该记录**：渠道错误（渠道 ID、状态码、错误类型、自动封禁决策）、计费结算（预扣 vs 实扣差额）、任务生命周期、OAuth 事件（带 `[OAuth-GitHub]` 等前缀）、系统启动迁移、流式解析错误。
- **禁止记录**：
  - **请求/响应体**：普通系统日志、应用日志与 `logs` 表严禁记录 AI 对话内容；唯一受控例外为显式启用的独立加密消息审计表（见 [受控 AI 入站消息持久化审计](./message-audit-ingestion.md)）。
  - **API 密钥 / Token / 密码 / 会话密钥**：严禁记录。
  - **OAuth Access Token**：仅调试模式截断前 10 字符。

---

## 敏感数据处理与常见错误

- **IP 地址可选记录**：仅在明确启用 `RecordIpLog` 时写入数据库审计日志，否则存空字符串。
- **错误消息脱敏**：入库错误经 `MaskSensitiveErrorWithStatusCode()` 调用 `common.MaskSensitiveInfo()` 自动脱敏 URL、IP 和主机名。
- **用户可见日志清洗**：非管理员查看日志时（`formatUserLogs()`）置空 `ChannelName`，并从 `Other` JSON 剥离 `admin_info` 与 `reject_reason`。
- **常见错误**：
  1. 有请求上下文时误用 `common.SysLog`（应使用 `logger.LogInfo/LogError` 以携带请求 ID）。
  2. 在非启动路径滥用 `common.FatalLog`（会调用 `os.Exit(1)`）。
  3. 日志模型操作忘记走 `LOG_DB`（破坏独立日志数据库支持）。
  4. 高频调试信息未用 `logger.LogDebug` 门控。
