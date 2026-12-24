# 渠道单用户并发限制契约

> 约束渠道配置、Redis/内存租约、渠道级可枚举索引、各协议 Relay 生命周期、请求级错误日志去重与取消传播。父子渠道一级继承与共享计数见 [一级父渠道限制继承与共享计数契约](./channel-limit-parent.md)。

---

## 1. 适用范围与签名

- **触发条件**：修改 `user_concurrency_limit`、渠道缓存上下文、并发租约存储、当前并发管理查询、Relay 重试、HTTP/Realtime/Responses WS、异步任务实时查询、Midjourney、Claude `count_tokens`、视觉辅助上游调用或错误日志。
- **统计与薄层边界**：维度为「限制归属渠道 ID + 用户 ID」（同用户多 Token 共享，父子渠道共享父桶）；仅覆盖实际上游调用（不含管理端渠道测试、纯 DB 查询与异步任务上游后台运行期）。存储/续租/释放归 `service/channel_user_concurrency.go`，协议错误与 Gin 生命周期归独立 Controller/Relay 文件，热点只保留获取/持有/取消/释放调用。
- **签名**：
```go
type Channel struct {
	UserConcurrencyLimit *int `json:"user_concurrency_limit"`
}
func (channel *Channel) GetUserConcurrencyLimit() int
const ContextKeyChannelUserConcurrencyLimit ContextKey = "channel_user_concurrency_limit"

var ErrChannelUserConcurrencyExceeded, ErrChannelUserConcurrencyUnavailable error
func AcquireChannelUserConcurrency(ctx context.Context, channelID, userID, limit int, onLost func(error)) (*ChannelUserConcurrencyLease, error)
func (lease *ChannelUserConcurrencyLease) IsLost() bool
func (lease *ChannelUserConcurrencyLease) LostSignal() <-chan struct{}
func (lease *ChannelUserConcurrencyLease) Release(ctx context.Context) error
func ListChannelUserConcurrency(ctx context.Context, channelID int) ([]ChannelUserConcurrencyUsage, string, error)

// 任务实时查询可选上下文能力
type TaskContextFetcher interface {
	FetchTaskWithContext(ctx context.Context, baseUrl, key string, body map[string]any, proxy string) (*http.Response, error)
}
func FetchTaskWithContext(ctx context.Context, adaptor TaskAdaptor, baseUrl, key string, body map[string]any, proxy string) (*http.Response, error)

// 稳定错误码（relaykit / types）
const (
	ErrorCodeChannelUserConcurrencyExceeded    = "channel_user_concurrency_exceeded"
	ErrorCodeChannelUserConcurrencyUnavailable = "channel_user_concurrency_unavailable"
)
```

- **管理查询**：`GET /api/channel/:id/user-concurrency`（`ChannelRead`），`data` 含 `channel_id/limit/storage_mode/page/page_size/total` 与仅含 `user_id/username/display_name/current_concurrency/limit` 的 `items`。

---

## 2. 核心契约

### 配置与租约存储
- **配置边界**：`user_concurrency_limit` 仅接受整数 `0..1000`（`nil`/历史 `NULL`/0/异常负值均按 0 不限）；更新显式传 `null` 归一为 0，创建/更新 payload 须保留显式 `0`；普通可空整数列依赖 `AutoMigrate`（禁方言 SQL 或布尔默认）。`SetupContextForSelectedChannel` 每次初选/重试选渠须刷新 `ContextKeyChannelUserConcurrencyLimit`。前端默认 `0`，Zod 整数 `0..1000`，`min=0 max=1000 step=1` 且走 i18n。
- **租约存储与 TTL**：`limit <= 0` 返回 no-op 租约且不访 Redis；受限要求 `channelID > 0 && userID > 0`。未配 Redis 用进程内互斥锁（单实例有效）；已配 Redis 但不可用时**失败关闭，严禁降级内存**。Redis key 为 Sorted Set `channel_user_concurrency:{channel_id}:{user_id}`（member 为 UUID，score 为过期毫秒），获取/续租/释放均走原子 Lua（获取先清过期 member 再判数，空集合释删 key）。TTL `120s`、心跳 `30s`、单次 Redis 超时 `2s`。`Release` 必须幂等且用 `context.WithoutCancel`，释放失败仅告警依 TTL 回收，不改写已成功响应；续租失败或 member 丢失仅触发一次 `onLost`、关闭 `LostSignal()` 并标 lost。
- **可枚举索引与管理查询**：新增同渠道 hash tag Set 索引 `channel_user_concurrency_users:{channel_id}`，在现有获取/续租 Lua 中 `SADD` 并刷 TTL、在最后租约释放 Lua 中 `SREM`，**不增加 Relay 热路径 Redis RTT**。管理查询先读索引再经 pipeline 对各用户清过期并 `ZCARD`，清除空/非法/崩溃残留（严禁 `KEYS`/`SCAN`），按 `user_id` 排序，仅经 Model 批量查 `id/username/display_name`，严禁泄露 lease ID/Redis key/渠道 Key；前端仅在 Dialog 打开且并发 Tab 激活时每 5 秒轮询，分页收缩回退末页。

### Relay 生命周期、错误日志与取消传播
- **获取与释放时机**：在渠道已选且请求准备完成后、预扣与上游调用前获取。HTTP 流/非流持有至响应结束（重试前先释旧租约再获新租约）；Realtime 按上游连接持有；Responses WS 按每个活动 `response.create` 轮次持有（终态/异常幂等释放，空闲连接占 0 名额；复用连接通过 `model.CacheGetChannel` + `ApplyChannelLimitContext` 轮间刷新父桶/个人覆盖，本轮内冻结）；异步任务提交与实时查询仅在 HTTP 期间持有；Midjourney 切回原渠道须先同步通道 ID 与限制；视觉辅助按辅助渠道独立获取，主渠道须在视觉辅助完成后再获取（防同渠道自占双名额）。
- **错误隔离与日志去重**：两类错误均设 `skipRetry`、无 `channel:` 前缀、不进 `processChannelError`（不自动禁用）；Task/Midjourney 先保留稳定错误码再由 Controller 还原并标记 `LocalError`（重试分支须优先判 `LocalError` 于通用 `429/5xx` 之前）。立即返回的 `429/503` 与运行中丢失 `503` 均经统一 `recordRelayErrorLog` 入库（服从 `ERROR_LOG_ENABLED`，关闭时保留运行时 `LogWarn`），按请求级去重只记一条，审计字段固定写 `other.admin_info.channel_user_concurrency{channel_id,user_id,limit,error_code}`（不暴露给普通用户、不含 Key/Redis 地址/正文）。
- **取消传播**：获取 guard 后将尝试级可取消 context 写回 `c.Request`（租约丢失时取消）。构造上游 `http.Request` 必用当前 `c.Request.Context()`（或在获取 guard 后 `req = req.WithContext(c.Request.Context())`），通用发送入口亦须绑定；WebSocket 必用 `DialContext`；任务适配器优先实现 `TaskContextFetcher`；Vertex OAuth、Gemini/Vertex 任务查询、Midjourney HTTP 等前置网络调用均须复用同一可取消 context。

---

## 3. 校验矩阵与回归测试锚点

| 条件 | HTTP/错误码 | 行为 |
|---|---|---|
| `nil` / `NULL` / `0` / 非法边界 `<0`、小数、`>1000` | 无错误 / 管理参数错误 | 不限且不访存储 / 拒绝保存 |
| 同渠道同用户达上限 | `429 channel_user_concurrency_exceeded` | 不排队/不预扣/不上游/不重试/不禁用 |
| Redis 已启用但不可用 / 运行中续租丢失 | `503 channel_user_concurrency_unavailable` | 失败关闭不回退内存；运行中取消上游或关 WS |
| `ERROR_LOG_ENABLED=true` vs `false` | 保持 `429/503` | 请求级去重写入 1 条带 `admin_info` 错误日志 / 不入库仅 `LogWarn` |
| Task/Midjourney 本地并发错 / 查询 Redis 失败 | 协议 `429/503` / 本地化通用错误 | `LocalError` 阻止重试 / 脱敏不暴露底层存储细节 |

- **测试锚点**：Model/Controller/Middleware 边界、内存与 Redis Lua 原子/索引/故障测试、错误日志请求级去重与 `ERROR_LOG_ENABLED` 开关、HTTP/Realtime/Claude `count_tokens`/Midjourney/Vertex OAuth/任务查询取消传播、`controller/responses_websocket_concurrency_test.go`、视觉辅助顺序与前端表单/5 秒轮询测试。
- **命令**：定向 `-race` 测试、`go test ./...`、`go vet`、`cd web && bun run typecheck && bun run build && bun run i18n:sync`。
