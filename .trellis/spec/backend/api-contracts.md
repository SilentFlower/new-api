# 管理 API 契约规范

> 约束管理 API 的通用跨层契约：多值查询参数归一化、渠道启停与编辑保存状态隔离，以及视觉辅助渠道模型选项精简 API。公共 API Key 日志统计联动与数据看板 Excel 导出见 [公共令牌日志统计与数据看板导出契约](./token-log-and-export-contracts.md)。

---

## 一、管理 API 多值查询参数

- **适用范围**：`/api/*` 管理 GET 查询参数（尤其是多选筛选条件），Controller 保持独立 Gin 函数 `func SomeAdminEndpoint(c *gin.Context)`。
- **读取与兼容**：
  - 前端优先发重复 key：`field_names=a&field_names=b`；后端用 `c.GetQueryArray("field_names")` 读取。
  - 兼容历史调用时可补充单值旧参数 `field_name=a` 及 axios 数组括号 `c.GetQueryArray("field_names[]")`。
  - 归一化须 trim、去空、去重；多值参数与旧单值并存时以新多值参数为准；仅含空项时忽略，归一化后为空不追加 `IN` 过滤条件。
  - Model 层切片查询须兼容 SQLite、MySQL、PostgreSQL（`if len(vals) > 0 { tx = tx.Where("col IN ?", vals) }`，禁止用 `c.Query` 吞掉多值或生成空 `IN`）。

---

## 二、渠道启停与编辑保存状态隔离

- **适用范围**：`/api/channel` 管理接口、`web/src/features/channels/` 表单与列表启停操作。
- **签名**：
  - 创建：`POST /api/channel`（`transformFormDataToCreatePayload()` 允许携带初始 `channel.status`）。
  - 编辑保存：`PUT /api/channel/`（`transformFormDataToUpdatePayload()` **严禁**包含 `status`；后端 `UpdateChannel` 读原始 JSON body，顶层出现 `status` 即返 `MsgInvalidParams`）。
  - 单个启停：`POST /api/channel/:id/status`（`UpdateChannelStatus`，body `{"status": 1 | 2}`）。
  - 批量启停：`POST /api/channel/status/batch`（`BatchUpdateChannelStatus`，body `{"ids": [1, 2], "status": 1 | 2}`）。
- **核心契约**：
  - 启停仅允许 `ChannelStatusEnabled (1)` 或 `ChannelStatusManuallyDisabled (2)`；非法 `id`、缺字段、空 `ids` 或非法 `status` 均返回 `MsgInvalidParams`。
  - 状态变更成功后须刷新渠道缓存并重置代理客户端缓存。
  - 编辑禁用渠道并保存非状态字段后，渠道必须保持禁用，不得因表单默认值回退为启用；列表启停动作调用 `updateChannelStatus()` / `batchUpdateChannelStatus()`，不得调用 `updateChannel()`。

---

## 三、视觉辅助渠道模型选项 API

- **适用范围**：`GET /api/channel/model-options`、`model/channel_model_option.go`、渠道编辑 Drawer 视觉辅助选择器。
- **签名**：
```go
type ChannelModelOption struct {
	ID     int      `json:"id"`
	Name   string   `json:"name"`
	Models []string `json:"models" gorm:"-:all"`
}
func ListEnabledChannelModelOptions() ([]ChannelModelOption, error)
func GetChannelModelOptions(c *gin.Context)
```
```ts
export async function getChannelModelOptions(): Promise<Array<{ id: number; name: string; models: string[] }>>
```
- **核心契约**：
  - 路由位于渠道 `AdminAuth` 组并使用 `ChannelRead`，静态路径 `/model-options` **必须注册在 `/:id` 之前**。
  - Model 仅 `Select("id, name, models")`，只返 `status = ChannelStatusEnabled` 并按 `id asc` 排序，`models` 经 `Channel.GetModels()` 解析；**严禁复用完整渠道列表或返回 `key`/Base URL/代理/头覆盖/渠道设置**。
  - 前端可见标签固定 `<渠道名> (#<ID>)`，搜索同时匹配名称与 ID；渠道 ID 不可自定义输入，模型允许输入未登记自定义名；未选渠道时禁用模型控件。
  - 历史已保存渠道或模型不在当前选项中时，前端须合成当前值选项并标“不可用”（如“不可用渠道 (#ID)”），严禁静默清空；用户显式切换渠道时只清空 `vision_assist_model` 并标表单 dirty；加载中禁切、失败保留现值并允许重试。

---

## 四、回归测试锚点

- 多值参数：重复 key、括号 key、旧单值兼容、空白去重与空切片行为。
- 渠道状态隔离：`UpdateChannel` 拒含 `status`、`UpdateChannelStatus`/`BatchUpdateChannelStatus` 校验边界、`transformFormDataToUpdatePayload` 省略 `status`。
- 渠道模型选项：`TestListEnabledChannelModelOptionsExcludesDisabledChannelsAndSecrets`、`TestChannelModelOptionsRouteUsesReadPermission`、`web/src/features/channels` 交互测试。
- 命令：`go test ./model ./controller ./router -count=1`、`cd web && bun test src/features/channels && bun run typecheck`。
