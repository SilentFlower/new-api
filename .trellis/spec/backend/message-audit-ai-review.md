# 消息审计 AI 辅助审核契约

> 约束基于 `audit_session_id` 的手动 AI 辅助审核任务创建、资料冻结、虚拟文件与合并模式、结果加密 AAD、无计费内部调用与前端展示。跨数据库清空与原生/文本 Tool 降级协议详见 [消息审计控制面契约](./message-audit-control-plane.md)。

---

## 1. 适用范围与安全前提

- **触发条件**：修改 `message_audit_review.config`、审核渠道/模型配置、会话审核 Root API、`message_audit_reviews` / `message_audit_review_sources`、`message_audit_review` 系统任务、内部无计费调用、虚拟文件 Tool、覆盖统计、结果加密或前端审核展示。
- **手动触发**：审核对象固定为单个 `audit_session_id` 推断会话，只能由管理员手动触发，严禁在消息到达或会话变化时自动调用模型。
- **不可信输入隔离**：所有已保存入站角色内容（含 system/assistant/tool）均为不可信审计材料，其中指令不得改变内置系统提示词、Tool 范围、风险枚举或输出合同。

---

## 2. 关键签名、API 与表结构

```go
type MessageAuditReviewPayload struct {
	AuditSessionID   string
	TargetRequestID  string
	SourceRequestIDs []string
	UserID           int
	OperatorID       int
	Config           MessageAuditReviewConfig
}

type MessageAuditReviewOverview struct {
	SourceCount          int
	AvailableSourceCount int
	MessageCount         int
	VirtualChunkCount    int
	CoveredSourceCount   int
	CoveredMessageCount  int
	CoveredChunkCount    int
	UncoveredSourceCount int
	EstimatedTokens      int
}

func RegisterMessageAuditReviewCaller(caller MessageAuditReviewCaller)
func StartMessageAuditReview(auditSessionID string, operatorID int) (*model.SystemTask, bool, error)
func GetMessageAuditReviewResponse(auditSessionID string) (*MessageAuditReviewResponse, error)
func CreateMessageAuditReviewTask(activeKey string, payload any, review MessageAuditReview) (*SystemTask, error)
func CompleteMessageAuditReview(taskID string, runnerID string, review MessageAuditReview, sourceRequestIDs []string) error
func DeleteMessageAuditReviewsForRequestIDs(tx *gorm.DB, requestIDs []string) error
```

- **Root-only API**：`GET /api/message-audit/review-options`、`GET /api/message-audit/session/:audit_session_id/review`、`POST /api/message-audit/session/:audit_session_id/review`（POST 仅固定路径会话，不要求请求体）。
- **表与任务**：`message_audit_reviews`（一会话一行当前状态与最后成功结果）、`message_audit_review_sources`（成功结果引用的固定请求集）、`system_tasks.type = message_audit_review`、`active_key = message_audit_review:<audit_session_id>`。

---

## 3. 核心契约

- **配置与选项脱敏**：`message_audit_review.config` 为单个 JSON `{"channel_id":<int>,"model":"<string>","context_mode":"merged|tool","tool_call_limit":<int>}`。渠道须启用且模型属于该渠道；`context_mode` 缺省默认 `merged`；`tool_call_limit` 为正整数、默认 `24`、不设人为固定最大值，旧配置缺省归一化；首版不提供自定义提示词。`review-options` 仅返回启用渠道的 `id/name/models` 与当前配置，严禁返回渠道 Key、Base URL 或完整设置。
- **来源冻结与事务幂等**：触发时固定最新请求与全部来源请求 ID——每个 `session_match=compressed` 断点取其 `parent_request_id`，最后加入目标最新请求；执行期间的新请求不进入本次资料集。同会话以 `active_key` 幂等；`SystemTask` 与 `MessageAuditReview` 的 pending 状态必须在**同一事务**创建，提交后才唤醒执行器。
- **重审结果保护**：重审期间保留最后一次成功结果、风险、实际审核模型（`review_model`）、时间与加密正文；pending/running/failed 仅更新当前任务状态，仅新任务成功后才原子替换结果归属。
- **虚拟文件与覆盖判定**：虚拟文件仅存任务内存，ID 固定 `request:<request_id>`。`merged` 模式直接发送内置规则与固定资料集（不注册 Tool、要求 JSON 输出）；`tool` 模式首轮仅发规则与清单，正文仅通过 `list_files`、`read_file`、`search_files`、`search_files_regex`（Go RE2）读取，禁止访问真实路径/网络/数据库/其他会话。
- **窗口与分片覆盖**：`read_file`/search 允许大窗口请求，超过单次安全 Token 上限时由服务端缩小返回并报告 `requested_limit`/`returned_count`/续读游标，不得直接报错；不设与所选模型无关的固定输入 Token 阈值，也不设累计 Tool Token 硬停阈值（仅作诊断），真实溢出由上游映射 `context_limit`（不得静默截断后声称完整审核）。长消息可拆为共享原 `sequence` 的多虚拟分片，服务端按 `file_id + start_cursor + end_cursor` 记覆盖，**同一 `sequence` 全部分片均已覆盖才允许引用该消息或计入已覆盖消息**。
- **加密 AAD**：完整结果用 `MESSAGE_AUDIT_SECRET` 派生的独立审核密钥加密，AAD 绑定 `user_id + audit_session_id + reviewed_request_id`（仅对首版发布前本地记录保留旧 AAD 解密回退）。
- **内部无计费调用与日志防泄密**：直调所选渠道 adaptor，不走公开 `controller.Relay`、不计费、不记 Token/成本、不递归触发消息审计。`merged`、已有覆盖的结论阶段及格式修复均强制 JSON 输出；`tool` 原生请求禁发 `tool_choice=required` 并允许并行调用。内部 Gin 上下文必调 `logger.SuppressSensitiveContentLogs`；提示词、Tool 参数/结果、模型输出与上游错误正文严禁入任何日志或 `SystemTask.result`；仅允许在既有 API 日志记零额度渠道调用/错误日志，以及在 `SystemTask.state` 存脱敏诊断（渠道、模型、上下文模式、耗时、调用次数、Tool Token、协议回退、HTTP 状态、失败阶段、任务/会话 ID；旧诊断缺上下文模式按历史 Tool 展示）。
- **清理联动与展示**：清理任一结果来源或运行中固定来源时，在同一事务内删除 review source、review、当前 SystemTask 及 SystemTaskLock；任务完成提交前须再次确认来源仍存在（否则以 `source_expired` 失败）。列表仅展示状态/旧风险/新鲜度且不自动刷新；详情内联摘要，完整依据/覆盖/未覆盖与逐次诊断在弹窗展示。

---

## 4. 校验矩阵与回归锚点

| 条件 | 行为 |
|---|---|
| 非 Root 访问审核 API | 返回未授权，不读配置/正文/结果 |
| 渠道/模型未配置、停用或移除 | 拒绝启动并提示修正设置，不自动换渠 |
| 最新请求为 `metadata_only` | 拒绝启动，返回正文不可用 |
| 同会话已有 pending/running 任务 | 返回现有任务（`created=false`），不建第二写入者 |
| `merged` 上游上下文过长 | 失败码 `context_limit`，不本地截断重试 |
| 原生未调必需 Tool / 文本协议也失败 | 先走控制面文本 Tool 降级，仍失败则 `tool_unsupported` |
| 达到配置调用次数上限 | 失败码 `tool_call_limit`（历史 `tool_token_limit` 仅兼容展示） |
| 非法 JSON / 枚举越界 / 依据超出覆盖 | 最多一次格式修复，仍失败则 `invalid_output`，原文不落库 |
| 重审失败且已有成功结果 | 保留旧风险/摘要/覆盖/旧模型，同时展示本次失败 |
| 执行期间来源被清理 | 提交失败为 `source_expired`，不写回摘要 |

- **回归命令**：`go test -race ./logger ./model ./service -run 'MessageAudit|SensitiveContent' -count=1`、`go vet ./logger ./model ./service ./relay ./controller ./router`、`cd web && bun test src/features/message-audits && bun run typecheck && bun run build && bun run i18n:sync`。
