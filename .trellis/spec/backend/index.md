# 后端开发规范

> 本项目后端开发的最佳实践和编码规范。

---

## 概述

本项目是一个 Go 语言构建的 AI API 网关/代理，采用 Gin + GORM 技术栈，支持 40+ AI 供应商。
架构分层：Router -> Controller -> Service -> Model。

---

## 规范索引

| 规范 | 描述 | 状态 |
|------|------|------|
| [目录结构](./directory-structure.md) | 模块组织、文件布局和命名规范 | 已完成 |
| [数据库规范](./database-guidelines.md) | GORM 用法、查询模式、迁移、多数据库兼容性 | 已完成 |
| [API 契约规范](./api-contracts.md) | 管理 API 查询参数、跨层契约和边界行为 | 已完成 |
| [管理员用户账务批量摘要契约](./admin-user-billing-summary.md) | 用户钱包、订阅剩余额度、远端状态角色、统一排序与周期投影边界 | 已完成 |
| [Relay 视觉辅助契约](./relay-vision-assist.md) | 视觉辅助请求构造、端点模式、Gemini Native 边界行为 | 已完成 |
| [Relay Alpha Search 与 Responses Compact 契约](./relay-alpha-search-compact.md) | standalone Search 透明转发，以及 Compact 基础模型选渠、原始透传、Responses WebSocket、管理端渠道测试、计费与日志隔离 | 已完成 |
| [Relay WebSearch 模拟契约](./relay-websearch-emulation.md) | Claude Messages 与 Chat Completions 纯 WebSearch 渠道级模拟、provider、密钥脱敏、请求体稳定性和单次计费 | 已完成 |
| [Anthropic 渠道客户端工具过滤契约](./relay-anthropic-tool-filtering.md) | 参数覆盖、按工具名清理、生成与计数入口、透传和缓存断点边界 | 已完成 |
| [Relay 计费模型快照契约](./relay-billing-model.md) | 模型映射后的计费模型选择、冻结、重试清理、任务历史兼容和日志一致性 | 已完成 |
| [Relay 非流式 JSON 响应保活契约](./relay-nonstream-keepalive.md) | JSON 空白心跳、响应提交、重试、错误体、响应头和并发 writer 生命周期 | 已完成 |
| [Relay 流式 SSE 响应保活契约](./relay-stream-keepalive.md) | 流式响应头等待、正文扫描、SSE comment 保活、idle timeout 和请求体读取边界 | 已完成 |
| [Responses 历史推理计数响应头契约](./relay-responses-reasoning-header.md) | 渠道级标识补充、上游值优先、HTTP/SSE 生效范围及保活与客户端限制 | 已完成 |
| [Relay 上游 HTTP 传输层契约](./relay-upstream-http-transport.md) | HTTP/2 PING 健康探测环境变量、静默失效连接、分片与 HTTP/1.1 边界、生产显式启用 | 已完成 |
| [渠道单用户并发限制契约](./channel-user-concurrency.md) | 渠道配置、Redis/内存租约、父子共享限制与只读继承、任务快照、状态清理保护、429/503 错误与取消传播 | 已完成 |
| [渠道单用户每日额度契约](./channel-user-daily-quota.md) | 渠道每日软上限、自然日 Redis/内存状态、正向记账、管理 API、个人目标值调整、可视化、Redis 持久化与恢复 | 已完成 |
| [渠道周期预算与降级契约](./channel-period-budget-fallback.md) | 预算 v2 配置、按行用量/提额、聚合用量摘要、迁移撤销与回滚、统计起点、五页签预算表与行上抽屉、时段状态推算、一次 HTTP 降级与两仓合同 | 已完成 |
| [渠道单用户每周额度与个人覆盖契约](./channel-user-weekly-quota-and-overrides.md) | 自然周软上限、日周统一记账、并发/日限/周限个人提额、统一管理 API、缓存与 ai-fund BFF 边界 | 已完成 |
| [消息审计控制面契约](./message-audit-control-plane.md) | 消息审计跨数据库快速清空、保留水位、AI 重审 Tool 降级与上游上下文边界 | 已完成 |
| [GitHub 用户 Key 公开泄露扫描契约](./token-leak-scan.md) | 用户 Key 的公开代码搜索、精确确认、任务互斥、通知幂等、敏感信息边界和处置流程 | 已完成 |
| [错误处理](./error-handling.md) | 错误类型、传播流程、API 响应格式 | 已完成 |
| [代码质量标准](./quality-guidelines.md) | 禁止模式、必需模式、测试、构建流程 | 已完成 |
| [日志规范](./logging-guidelines.md) | 日志层级、格式、敏感数据处理及 Anthropic/高级渠道最终思考强度记录 | 已完成 |
| [远程令牌运维 SOP](./remote-token-operations-sop.md) | 远程批量令牌创建、IP 记录修正、Cloudflare D1 同步流程 | 已完成 |
| [工作流独立账号与令牌契约](./workflow-account-tokens.md) | 显式迁移目标、有效归属核验、单工作流轮换与开通门禁 | 已完成 |

---

## 开发前必读清单

根据任务类型，在编码前**必须**阅读以下文件：

### 所有后端任务

- [代码质量标准](./quality-guidelines.md) — 禁止模式和必需模式
- [目录结构](./directory-structure.md) — 文件放置规则

### 涉及数据库操作

- [数据库规范](./database-guidelines.md) — 多数据库兼容性是核心约束

### 涉及 API 端点

- [API 契约规范](./api-contracts.md) — 查询参数、跨层传递和兼容行为
- [管理员用户账务批量摘要契约](./admin-user-billing-summary.md) — 批量边界、统一排序、远端事实字段和共享订阅周期投影
- [错误处理](./error-handling.md) — 管理 API vs 转发 API 的响应格式差异
- [日志规范](./logging-guidelines.md) — 日志级别选择和敏感数据保护

### 涉及远程令牌运维或外部 Key 同步

- [远程令牌运维 SOP](./remote-token-operations-sop.md) — 批量创建 token、quota 换算、迁移后 IP 记录、D1 同步
- [工作流独立账号与令牌契约](./workflow-account-tokens.md) — 工作流账号开通、缓存归属核验与单令牌轮换

### 涉及 Relay 视觉辅助

- [Relay 视觉辅助契约](./relay-vision-assist.md) — 辅助请求构造、端点模式、Gemini Native 转换边界

### 涉及 Alpha Search、Responses Compact 或 Responses WebSocket

- [Relay Alpha Search 与 Responses Compact 契约](./relay-alpha-search-compact.md) — standalone Search 上游路径，以及 Compact 检测、基础模型与路径、能力门禁、Responses WebSocket、管理端渠道测试、计费和日志隔离

### 涉及 Claude Messages 或 Chat Completions WebSearch 模拟

- [Relay WebSearch 模拟契约](./relay-websearch-emulation.md) — 两种协议的纯 WebSearch 识别、渠道配置、provider 调用、密钥脱敏、请求体稳定性和单次计费

### 涉及模型映射计费、预扣、结算、任务或消费日志

- [Relay 计费模型快照契约](./relay-billing-model.md) — 计费模型选择、价格阶段冻结、跨重试清理、历史任务回退和统一消费方接口

### 涉及 Relay 非流式响应保活

- [Relay 非流式 JSON 响应保活契约](./relay-nonstream-keepalive.md) — JSON 允许列表、Flush、状态码提交、渠道重试、响应头和 writer 并发清理

### 涉及 Relay 流式响应保活、SSE Ping 或流正文 idle timeout

- [Relay 流式 SSE 响应保活契约](./relay-stream-keepalive.md) — 上游响应头等待、流正文扫描、SSE comment、有效数据 timeout 和请求体读取边界

### 涉及渠道单用户并发、Redis 租约或 Relay 取消传播

- [渠道单用户并发限制契约](./channel-user-concurrency.md) — 配置边界、租约存储、各协议生命周期、本地错误隔离和实际网络请求 context 传播

### 涉及渠道单用户每日额度、正向渠道用量或用户限制状态管理

- [渠道单用户每日额度契约](./channel-user-daily-quota.md) — 软上限、自然日状态、最终渠道快照、正向累计、个人目标值调整和渠道 Dialog 契约

### 涉及渠道单用户每周额度、个人覆盖或外部限制管理

- [渠道单用户每周额度与个人覆盖契约](./channel-user-weekly-quota-and-overrides.md) — 自然周刷新、日周统一记账、临时/永久提额、有效限制缓存、统一管理 API 和 ai-fund BFF 权威边界

### 涉及消息审计清空、AI 重审或审计 Tool

- [消息审计控制面契约](./message-audit-control-plane.md) — 跨数据库清空原子性、保留水位、固定读取范围、Tool 降级和上游上下文错误归类

### 涉及用户 Key 公开泄露扫描、GitHub Code Search 或泄露告警

- [GitHub 用户 Key 公开泄露扫描契约](./token-leak-scan.md) — 扫描范围、HMAC 锚点、公开仓库过滤、持久化状态、通知代次、Root API 和敏感信息边界

### 涉及新渠道适配器

- [目录结构](./directory-structure.md) — `relay/channel/` 适配器组织方式
- [错误处理](./error-handling.md) — `Adaptor.DoResponse()` 错误返回规范
- [代码质量标准](./quality-guidelines.md) — StreamOptions 支持检查（规则 4）

---

## 核心规则速查

| # | 规则 | 详见 |
|---|------|------|
| 1 | JSON 操作必须用 `common.Marshal/Unmarshal` | [质量标准](./quality-guidelines.md) |
| 2 | 数据库代码必须兼容 SQLite + MySQL + PostgreSQL | [数据库规范](./database-guidelines.md) |
| 3 | 前端包管理器使用 Bun | [质量标准](./quality-guidelines.md) |
| 4 | 新渠道检查 StreamOptions 支持 | [质量标准](./quality-guidelines.md) |
| 5 | 受保护项目信息禁止修改 | [质量标准](./quality-guidelines.md) |
| 6 | 转发 DTO 可选字段用指针类型 | [质量标准](./quality-guidelines.md) |

---

**语言**: 所有文档使用**中文**编写。
