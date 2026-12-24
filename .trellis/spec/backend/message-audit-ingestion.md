# 受控 AI 入站消息持久化审计契约

> 约束 AI 入站消息采集、AES-256-GCM 加密与去重、推断会话归并（含 Claude 语义指纹）、纳秒水位清理与前端详情交互。本契约是“普通日志不得记录 AI 对话内容”的唯一受控例外。AI 辅助审核见 [消息审计 AI 辅助审核](./message-audit-ai-review.md)，跨库清空与控制面见 [消息审计控制面契约](./message-audit-control-plane.md)。

---

## 1. 适用范围与边界

- **触发条件**：修改入站消息采集、`MESSAGE_AUDIT_SECRET`、`MessageAuditEnabled`、`MessageAuditRetentionDays`、审计表、推断会话、Claude 指纹规范化、审计管理 API、清理任务或消息审计前端页面。
- **隔离边界**：正文只能进入主关系数据库中的独立加密审计表，严禁写入控制台/文件日志、`logs.content`、`logs.other`、ClickHouse 日志或管理操作审计。
- **采集范围**：仅审计验证并过滤后的客户端入站内容（system/developer/user/assistant/tool、工具定义/调用/结果，以及图片生成/编辑提示词与白名单安全参数）；不保存当前请求新产生的响应正文、流式增量、隐藏 reasoning/thinking/signature、认证头、渠道密钥或媒体二进制。

---

## 2. 关键签名、接口与配置

```go
// 采集与管理入口（service）
func CaptureMessageAudit(input MessageAuditCaptureInput) bool
func FinalizeMessageAudit(input MessageAuditFinalizeInput)
func ConsumeLogModelName(relayInfo *relaycommon.RelayInfo) string
func ValidateMessageAuditConfiguration() error
func ListMessageAudits(filter model.MessageAuditListFilter) ([]model.MessageAuditRequest, int64, error)
func GetMessageAuditDetail(requestID string) (*MessageAuditDetail, error)
func GetMessageAuditStatus() MessageAuditStatus
func StartMessageAuditCleanupTask(targetTimestamp int64) (*model.SystemTask, bool, error)

// Claude 语义指纹内部边界
func messageAuditSessionFingerprintEntries(request dto.Request, entries []messageAuditPlaintext) []messageAuditPlaintext
func (manager *messageAuditManager) buildClaudeMessageAuditSessionFingerprints(
	userID int, protocol string, fingerprintEntries, storedEntries []messageAuditPlaintext,
) ([]string, []string, string)

// 持久化与清理（model）
func CreateMessageAuditCapture(record *MessageAuditCaptureRecord) (bool, error)
func AdvanceMessageAuditPurgeBefore(cutoff int64) (int64, error)
func DeleteMessageAuditsBeforeBatch(ctx context.Context, cutoff int64, batchSize int) (int64, error)
func DeleteOrphanMessageAuditBlobsBatch(ctx context.Context, batchSize int) (int64, error)
```

- **Root-only API**：`GET /api/message-audit/`、`GET /api/message-audit/status`、`GET /api/message-audit/:request_id`、`POST /api/system-task/message-audit-cleanup`、`GET /api/system-task/current?type=message_audit_cleanup`、`GET /api/system-task/:task_id`。
- **主库六表**：`message_audit_requests`、`message_audit_blobs`、`message_audit_items`、`message_audit_states`、`message_audit_reviews`、`message_audit_review_sources`。
- **配置**：`MESSAGE_AUDIT_SECRET`（启用必填，≥32 字节，多节点一致，入库仅存不可逆指纹）；`MessageAuditEnabled`（默认 `false`）；`MessageAuditRetentionDays`（默认 `7`，范围 `1..30`）。

---

## 3. 核心契约

### 采集、加密与批量落库
- **薄层边界**：controller/relay 只传递已验证 DTO 与最小上下文并调用非阻塞 `CaptureMessageAudit` / `FinalizeMessageAudit`；协议规范化、过滤、HMAC、加密、去重、会话推断与入库归 service/model。
- **队列与降级（fail-open）**：队列容量 `1024` 条、字节上限 `64 MiB`；完整快照 ≤`1 MiB` 存全部过滤内容，超限先剥离工具定义/系统指令/媒体信息并标 `content_reduced`，仍超硬上限才降级 `metadata_only`（但仍保留无明文滚动 HMAC 与前缀指纹）。任何降级、队列满或落库失败（最多重试 3 次）不得影响 Relay 响应、重试、并发或计费。
- **模型名对齐**：capture 可先存 `OriginModelName`，请求结束计费收口后 finalize 调 `ConsumeLogModelName()` 异步覆盖；最终模型名为空时不得覆盖采集值，历史记录不回填。
- **协议白名单**：支持 OpenAI Chat、OpenAI Responses、Claude Messages、Gemini GenerateContent 与 OpenAI Image 生成/编辑；排除 Responses Compact、Realtime、Alpha Search、Embedding、Rerank、音频与异步任务正文；图片请求仅存提示词与白名单安全参数，排除图片/蒙版/Base64/媒体 URL/透传字段与结果。
- **内容过滤与统计**：媒体只记类型、MIME、大小、来源类别与 HMAC 摘要；隐藏 reasoning/thinking/signature、Authorization/API Key/Cookie/密码/OAuth 密钥必滤；工具调用数只计实际调用（OpenAI `tool_calls` 数组元素，Responses/Claude/Gemini 调用节点），不计工具定义或结果。
- **加密与批量去重**：正文以 `MESSAGE_AUDIT_SECRET` 派生 AES-256-GCM 子密钥加密；去重用独立 HMAC-SHA256 子密钥（含 `user_id + schema_version`），禁跨用户复用。持久化先按 `(user_id, schema_version, content_hmac)` 去重，分批查已有 blob、批量 `OnConflict DoNothing` 插缺失 blob、再批量回查最终 ID（缺任一 ID 回滚），最后按原 sequence 以受 SQLite 参数上限约束批次写 item；禁逐条查写或依赖特定库自增回填。

### 推断会话与 Claude 语义指纹
- **推断规则**：同用户、同协议内归并：全等标 `exact`，唯一最长完整前缀标 `prefix`，前缀失败仅允许非公共内容 HMAC 的高覆盖严格有序子序列标 `compressed`；无匹配、低覆盖或多候选歧义一律标 `new`。图片协议不生成指纹或锚点，每次独立分 `audit_session_id`（同用户 blob 可去重但不归并会话）。
- **Claude 语义指纹副本**：`exact/prefix` 用独立语义副本计算——递归忽略 `cache_control`、删 `x-anthropic-billing-header:` 首行分号分隔的瞬态 `cch=`、归一字符串与纯 `{type:"text",text:...}` 单文本块；Tool `input` 与稳定文本变化仍须变指纹。**严禁原地改写保存条目**：密文、详情、计数、去重与 `SessionAnchorHMACs` 均基于真实过滤内容，不回填历史。
- **Compressed 索引查询**：先按 `(user_id, schema_version, anchor_hmac)` 解析 blob ID，再由 `message_audit_items.blob_id` 索引反查候选请求并复核 LCS/尾部覆盖/歧义；禁全量 item 联表扫描。

### 查询、状态缓存、纳秒水位清理与前端
- **列表与详情**：默认列表先筛再按 `audit_session_id` 聚合最新请求及 `session_request_count`/`compressed_request_count`；空会话与 `metadata_only` 单独展示；列表/状态禁返密文、nonce 或正文。详情按单 `request_id` 解密，每次查看成功或失败均写无正文 `LogTypeManage`。
- **状态缓存**：`payload_bytes` 为被引用密文+nonce 逻辑字节，`storage_bytes` 优先四张审计表及索引实际空间（不可用时退回 `payload_bytes` 标 `storage_estimated=true`）。行数/payload/物理空间走 60s 进程缓存（刷新失败不覆旧值），配置与队列指标实时组装；前端不自动轮询主表，仅清理/审核任务 `pending/running` 时轮询自身。
- **纳秒水位与孤立块回收**：清理任务创建时固定 Unix 纳秒 `target_timestamp`（`PurgeBeforeNano`），写入事务跳过 `CapturedAtNano <= PurgeBeforeNano` 迟到旧 capture（保留同秒新请求），秒级字段仅历史回退。孤立 blob 回收须在事务内 `lockForUpdate(tx)`（SQLite 靠写事务）锁定候选，并在 `DELETE` 中再次 `NOT EXISTS` 校验；禁事务外无条件删。
- **前端交互**：启动经 `/api/system-task/current?type=message_audit_cleanup` 恢复活动任务；`success=false` 进错误态。翻页仅同 `audit_session_id` 复用 `placeholderData`（`keepMessageAuditSessionPlaceholder`），切 session 清空；详情切请求不关 Sheet/Drawer，分页不含当前请求时补入受控 Select。

---

## 4. 校验矩阵与关键反模式

| 条件 | 行为 |
|---|---|
| 密钥缺失或 <32 字节 | 拒绝启用 `MessageAuditEnabled`，不影响普通 Relay |
| 密钥指纹不匹配 / 密文篡改 | 详情返回明确错误并写无正文管理审计，不输出密文 |
| 快照 >1 MiB | 先降级 `content_reduced`，仍超限降级 `metadata_only`（保留指纹） |
| 批量回查仍缺任一 blob ID | 回滚本次 capture，禁止写入悬空/错序 item |
| Claude 仅变 `cch`/`cache_control`/等价单文本块 | 语义指纹稳定归并 `prefix`/`exact`，存储正文不变 |
| 前缀或 compressed 多候选歧义 / schema 不同 | 不强行归并，创建新会话 `new` |
| 清空后同秒新请求 vs 队列迟到旧 capture | 纳秒水位保留新请求、跳过截止前旧 capture |
| 候选孤立 blob 在删除前被新请求复用 | `DELETE ... WHERE NOT EXISTS` 复查保留该块 |

- **关键反模式**：同步阻塞主链路写库；将正文写入普通日志或 `logs`；跨用户共享 blob 或用普通 SHA 去重；逐消息查写 blob；用语义 HMAC 替代真实 HMAC 做 compressed 锚点；用秒级水位清空误删同秒新请求；事务外无条件删孤立 blob。

---

## 5. 回归测试锚点

- **后端**：密钥与跨用户隔离、五类协议与 Compact 排除、`content_reduced`/`metadata_only` 降级、跨批次 blob 去重与顺序、Claude 连续请求语义指纹（不改存储正文）、compressed blob ID 索引与歧义拒绝、纳秒水位与孤立块并发复查、60 秒状态缓存、finalize 模型名覆盖、RootAuth 与管理审计。
- **三库验证**：SQLite 默认必跑；MySQL/PostgreSQL 通过隔离 `MESSAGE_AUDIT_MYSQL_DSN` / `MESSAGE_AUDIT_POSTGRES_DSN` 验证（未提供 DSN 须明确记为未执行）。
- **命令**：`go test -race ./model ./service -run 'MessageAudit' -count=1`、`go test ./model ./service ./controller ./router -count=1`、`go vet ./model ./service ./controller ./router`、`cd web && bun test src/features/message-audits && bun run typecheck && bun run build`。
