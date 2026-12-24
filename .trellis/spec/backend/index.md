# 后端开发规范

> 本项目基于 Go（Gin + GORM）构建 AI API 网关，架构分层 `Router -> Controller -> Service -> Model`。开发前可用 `ftl spec find "<关键词>"` 按需精准检索以下活规范与 SOP。

## 规范索引

| 规范 | 用途与关键主题 |
|---|---|
| [目录结构](./directory-structure.md) | 分层模块放置、供应商适配器分工、命名与路由中间件链 |
| [数据库规范](./database-guidelines.md) | GORM 用法、多数据库（SQLite/MySQL/PostgreSQL）兼容与迁移 |
| [错误处理](./error-handling.md) | `NewAPIError`、传播流程与管理/转发响应格式差异 |
| [代码质量标准](./quality-guidelines.md) | JSON 包装、指针 DTO、`StreamOptions`、测试与构建流程 |
| [日志规范](./logging-guidelines.md) | 系统/应用/数据库日志层级、格式与敏感数据脱敏 |
| [消费与错误日志扩展契约](./consume-log-extensions.md) | 原始 User-Agent 管理员审计、Anthropic 与高级渠道思考强度日志 |
| [管理 API 契约规范](./api-contracts.md) | 多值查询参数、渠道启停隔离、视觉辅助渠道模型选项 API |
| [公共令牌日志统计与数据看板导出契约](./token-log-and-export-contracts.md) | 公共 `/log` 统计联动、复合索引、Excel 单次流式遍历与 ClickHouse 兼容 |
| [管理员用户账务批量摘要契约](./admin-user-billing-summary.md) | 钱包、订阅剩余额度、远端角色、统一排序与周期投影 |
| [受控 AI 入站消息持久化审计契约](./message-audit-ingestion.md) | 加密去重、推断会话、Claude 语义指纹、纳秒水位与孤立块回收 |
| [消息审计 AI 辅助审核契约](./message-audit-ai-review.md) | 手动会话重审、来源冻结、虚拟文件/合并模式与 AAD 加密 |
| [消息审计控制面契约](./message-audit-control-plane.md) | 跨库快速清空、原生/文本 Tool 降级与视觉辅助关联审计 |
| [Relay 视觉辅助契约](./relay-vision-assist.md) | 主链路薄层接入、Gemini Native 构造、Responses 工具输出与独立审计 |
| [Relay 视觉辅助分批、缓存与 WorkBuddy 过滤契约](./relay-vision-assist-batching-cache.md) | 用户意图绑定、8 MiB 有界多图分批、HybridCache 与 WorkBuddy 迁移 |
| [Relay Alpha Search 上游透传契约](./relay-alpha-search.md) | standalone `/v1/alpha/search` 透传、query 优先级与单次工具计费快照 |
| [Relay Responses Compact 透传与计费契约](./relay-alpha-search-compact.md) | Compact 检测、基础模型选渠、能力门禁、同渠道降级、严格 usage 与渠道测试 |
| [Relay Responses WebSocket 生命周期与首帧配置契约](./relay-responses-websocket.md) | WS 选渠隔离、多轮复用、控制事件/关闭码、`frt` 计时与首帧超时配置 |
| [Relay WebSearch 模拟契约](./relay-websearch-emulation.md) | Claude/Chat 纯 WebSearch 渠道模拟、Tavily/AnySearch、密钥脱敏与单次计费 |
| [Claude Messages 转 Gemini 缓存前缀契约](./relay-claude-gemini-cache-prefix.md) | Claude 转 Gemini 的系统文本合并、Hook 与 Read 截断提示归位 |
| [Anthropic 渠道客户端工具过滤契约](./relay-anthropic-tool-filtering.md) | 参数覆盖、按工具名清理、生成与计数入口、透传和缓存断点边界 |
| [Relay 计费模型快照与阶梯预扣契约](./relay-billing-model.md) | 映射后上游计费模型冻结、重试清理、阶梯预扣倍率与 WS 退款 |
| [Relay 零额结算契约](./relay-zero-billing-settlement.md) | 流式 `client_gone` 本地估算与 Flower2API 本地进度标签零额结算 |
| [百炼决策插件同步输入用量结算契约](./task-plugin-bailian-decision.md) | `bailian-decision` 原生协议、同步交付与输入 Token 结算 |
| [Relay 非流式 JSON 响应保活契约](./relay-nonstream-keepalive.md) | JSON 空白心跳、响应提交、重试与并发 writer 生命周期 |
| [Relay 流式 SSE 响应保活契约](./relay-stream-keepalive.md) | 响应头等待、正文扫描、SSE comment 保活与 idle timeout |
| [Responses 历史推理计数响应头契约](./relay-responses-reasoning-header.md) | 渠道级推理计数响应头补充、上游优先与保活边界 |
| [Relay 上游 HTTP 传输层契约](./relay-upstream-http-transport.md) | HTTP/2 PING 健康探测、静默失效连接与生产启用 |
| [渠道单用户并发限制契约](./channel-user-concurrency.md) | Redis/内存租约、渠道 Set 索引、各协议生命周期、错误日志与取消传播 |
| [一级父渠道限制继承与共享计数契约](./channel-limit-parent.md) | 父子渠道关联、共享父桶、只读管理、任务归属快照与状态清理锁保护 |
| [渠道周期预算策略、迁移与额度降级契约](./channel-period-budget-fallback.md) | 预算 v2 策略、时段规则、v1 迁移回滚与 HTTP/Compact 一次额度降级 |
| [渠道周期预算计数、持续模型累计与用量管理契约](./channel-period-budget-usage.md) | 计数 Lua、`continuous_model` 事实与调整、策略缓存、用量与个人提额 |
| [渠道单用户每日额度底层不变量](./channel-user-daily-quota.md) | 自然日 key/TTL、正向结算、跨日任务、Midjourney 切渠与金额精度 |
| [渠道额度 Redis 持久化迁移与丢失计数恢复 SOP](./channel-quota-redis-recovery-sop.md) | Redis 挂载迁移对账与丢失额度计数的幂等在线增量恢复 |
| [渠道单用户每周额度与个人覆盖契约](./channel-user-weekly-quota-and-overrides.md) | 自然周刷新、并发覆盖缓存与 ai-fund BFF 边界 |
| [GitHub 用户 Key 公开泄露扫描契约](./token-leak-scan.md) | 公开代码搜索、HMAC 锚点、确认与处置流程 |
| [远程令牌运维 SOP](./remote-token-operations-sop.md) | 远程批量令牌创建、IP 记录修正与 Cloudflare D1 同步 |
| [工作流独立账号与令牌契约](./workflow-account-tokens.md) | 工作流账号开通、缓存归属核验与单令牌轮换 |

## 核心规则速查

| # | 规则 | 详见 |
|---|---|---|
| 1 | JSON 操作必须用 `common.Marshal/Unmarshal` | [代码质量标准](./quality-guidelines.md) |
| 2 | 数据库代码必须兼容 SQLite + MySQL + PostgreSQL | [数据库规范](./database-guidelines.md) |
| 3 | 前端包管理器使用 Bun；新渠道检查 `StreamOptions`；转发可选字段用指针 | [代码质量标准](./quality-guidelines.md) |
| 4 | 受保护项目信息禁止修改 | [代码质量标准](./quality-guidelines.md) |

**语言**: 所有文档使用**中文**编写。
