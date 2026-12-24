# 一级父渠道限制继承与共享计数契约

> 约束父子渠道一级关联（`B → A`）下的共享并发/周期预算、只读管理隔离、任务归属快照、渠道状态清理事务保护与多实例上线窗口。单渠道并发见 [渠道单用户并发限制契约](./channel-user-concurrency.md)，预算内核见 [渠道周期预算策略、迁移与额度降级契约](./channel-period-budget-fallback.md)。

---

## 1. 适用范围与签名

- **触发条件**：修改父子渠道关联、共享并发/预算、个人提额、只读管理、任务结算或渠道删除/状态清理。限制归属与物理上游身份分离，**严禁用替换 `ContextKeyChannelId` 共享计数**。
- **签名与 API**：
  - `model.ChannelLimitParent`：`ChannelId` 主键（不自增）、`ParentChannelId`、`Revision`、`UpdatedAt`、`UpdatedBy`；普通/快速迁移均注册。
  - `model.GetChannelLimitParent(ctx, channelID)`、`ReplaceChannelLimitParent(ctx, value)`（按旧 revision CAS）、`ListChannelLimitParentOptions`（仅选 ID、名称、状态）。
  - `service.ResolveChannelLimitParent(ctx, channel)`、`ApplyChannelLimitContext(c, channel)`（写 owner 与有效并发）；两类 guard 均用 `ChannelLimitOwnerID(c)`。
  - `constant.ContextKeyChannelLimitOwnerID`、`relaycommon.ChannelMeta.ChannelLimitOwnerID`、`model.TaskPrivateData.ChannelLimitOwnerID *int`（私有 JSON `channel_limit_owner_id,omitempty`）。
  - 管理 API：`GET/PUT /api/channel/:id/limit-parent`（Read / Operate；PUT 必填非负 `{expected_revision, parent_channel_id}`，0 表解除，缺省不得当 0；返回 `{channel_id, parent_channel_id, revision, read_only, concurrency_limit, parent?:{id,name}}`）；`GET /api/channel/:id/limit-parent/options?keyword=...&p=1&page_size=20`（Read，上限 100，返 `{items:[{id,name,status}], total, page, page_size}`）。

---

## 2. 核心契约

- **一级拓扑与事务并发**：仅支持一级 `B → A`；缺记录等于独立且 `revision=0`；解除后保留递增版本。指向自身、目标已有父、来源已有子、渠道不存在均拒绝。事务按渠道 ID 排序后以 `lockForUpdate(tx)` 锁涉及渠道并按 revision CAS 保存，防止拓扑竞争与过期覆盖。
- **缓存与权威写保护**：本地关系缓存有界 4096 项、TTL 5 秒，查询不持 map 锁，保存及迟到查询发布均比较版本。管理写保护直接读权威 DB，不依赖缓存。
- **共享计数与物理隔离**：A 是并发、预算及个人提额唯一来源；A/B 同用户请求共享一份父桶租约（跨 Token 共享、不同用户独立）。A 原有预算 ID、计数 key 与累计保留；B 仅从关联后的新尝试消费计入 A，不回填历史。物理渠道仍决定密钥、地址、模型、账单与消费日志；正向累计读取冻结 owner，不在结算时重查关系；零额/退款/负差额不增累计；解绑后 B 恢复原配置与原控制用量。
- **跨路径归属同步**：新任务提交保存 owner（历史私有 JSON 缺字段时后续正差额仍记原 `ChannelId`）；WebSocket 全连接保留开始归属；视觉辅助切换/恢复同步 owner 键与预算基础渠道；普通重试释放后重新选渠解析。选渠、历史任务/Midjourney 切渠、视觉辅助、实时任务与 Gemini/Vertex 视频结果 URL 查询均须先调用 `ApplyChannelLimitContext` 成功后才可获 guard、预扣或请求上游；关系不可用绝不回落子渠道不限配置。
- **只读管理、前端与 ai-fund**：B 的限制读取用 A 数据但响应 `channel_id` 保留路径 B；PUT/DELETE 统一拒绝关联中的 B（返回 `409 channel_limit_parent_read_only` 指明父 ID）；通过权威写保护后只写路径渠道自身，不按旧缓存反写 A。普通渠道更新仅在实际修改 B 并发时拒绝，原值回传允许。前端限制弹窗支持设父、显来源、跳父管理与解绑（继承限制与编辑抽屉并发只读、元数据失败禁写、改关系前先处理预算脏草稿、候选以名称+ID 区分且保留跨页当前父）。ai-fund 继续管理 A，不改其源码或替其汇总。
- **删除保护与状态清理**：单删/批删/按状态清理均拒绝删除仍有子关联的父渠道（`ErrChannelLimitParentInUse`，整事务回滚）。状态清理先取候选，再由 `deleteChannelsMatchingStatus` 在删除事务内按原状态重新筛选并锁定，仅删仍匹配渠道及能力，防止误删期间被重新启用者。
- **上线窗口**：全量实例升级后再启用关系；变更前暂停新请求、排空在途，保存后至少等 5 秒恢复；回滚前处理含新快照的未结任务；多实例计数仍依赖 Redis。

---

## 3. 校验矩阵与回归测试锚点

| 条件 | 结果 |
|---|---|
| 缺字段/未知键/非法类型/非法拓扑 | 400 `invalid_channel_limit_parent` 或严格 JSON 参数错 |
| 旧 revision / 从 B 写继承限制 | 409 `channel_limit_parent_conflict` / 409 `channel_limit_parent_read_only` |
| 关系存储失败或父不存在/已有父 | 请求 503 `channel_user_concurrency_unavailable`（`SkipRetry`）；管理 503 `channel_limit_parent_unavailable` |
| 同用户 A+B 达上限 / 显式降级到关联渠道 | 429 `channel_user_concurrency_exceeded` / 重解 owner 检查预算，不能绕过已耗尽父预算 |
| 删除在用父渠道 / 状态清理候选已重启用 | `ErrChannelLimitParentInUse` 事务回滚 / 保留渠道及能力，返回实际删除数 |

- **测试锚点**：`model/channel_limit_parent*_test.go`（三库迁移与拓扑竞争）、`model/channel_status_cleanup_test.go`（重启用保护）、`service/channel_limit_parent_test.go`（`-race`）、`controller/channel_limit_parent*_test.go`、`controller/responses_websocket_test.go`、`relay/channel_limit_parent_test.go`、前端渠道测试及 ai-fund 解析器合同校验。
