# 公共令牌日志统计与数据看板导出契约

> 约束公共 API Key 日志页 `/log` 的筛选联动与复合索引，以及数据看板 Excel 分组导出的单次流式遍历与 ClickHouse 兼容契约。其他管理 API 契约见 [管理 API 契约规范](./api-contracts.md)。

---

## 一、公共 API Key 日志统计筛选联动

### 1. 适用范围与签名
- **路径**：`GET /api/usage/token/`、`GET /api/log/token/stat`、`GET /api/log/token/data`、`GET /api/log/token` 及 `web/src/features/token-logs/*`。
- **Model 筛选结构与复合索引**：
```go
type TokenLogFilterParams struct {
	TokenID        int
	LogType        int
	StartTimestamp int64
	EndTimestamp   int64
	ModelName      string
	RequestID      string
}
```
  - `logs` 表必留复合索引：`idx_logs_token_created_at(token_id, created_at)`、`idx_logs_token_type_created_at(token_id, type, created_at)`。

### 2. 核心契约
- **轻量鉴权验证**：`/log` 输入 Key 后前端只调用 `/api/usage/token/` 验 Key 与取基础信息，**严禁**在验证阶段调用无时间范围的 `/api/log/token/stat` 扫描全历史日志。后端 `/api/usage/token/` 优先用 `TokenAuthReadOnly` 写入的 `token_id`/`id` 上下文（仅将 `Authorization` 头作兼容 fallback，确保 `sk-xxx-suffix` 稳定定位）。
- **全链路筛选一致**：`type/model_name/request_id/start_timestamp/end_timestamp` 贯通前端 React Query key、统计卡片、模型分布、趋势图与表格；`model_name` 走安全 LIKE helper（转义 `%`），`request_id` 精确匹配；旧调用只传时间或不传新参仍兼容。点击模型分布项回填模型输入框并自动查询。
- **统计口径**：`count/rpm` 跟随当前 `type`（`type=0` 为全部类型）；`quota/prompt_tokens/completion_tokens/total_tokens/tpm` **仅统计消费日志（`LogTypeConsume`）**，Anthropic 总 Token 含 `cache_read_input_tokens + cache_creation_input_tokens`；筛选错误/退款/管理等非消费类型时，用量类为 0 且趋势图返回空态（不扫描消费趋势）。
- **多库索引迁移**：SQLite/MySQL/PostgreSQL 主库与独立 `LOG_SQL_DSN` 均走 `AutoMigrate(&Log{})` / `migrateLOGDB()` 建复合索引；ClickHouse 保持 MergeTree 结构，不走 GORM 索引 tag 迁移。

---

## 二、数据看板 Excel 分组导出与大数据量生成

### 1. 签名
```http
GET /api/data/export?start_timestamp=<秒>&end_timestamp=<秒>&username=<用户>&token_name=<API Key>&group=<分组>
Content-Type: application/vnd.openxmlformats-officedocument.spreadsheetml.sheet
```
```go
func ProcessLogsForExport(
	ctx context.Context,
	startTimestamp, endTimestamp int64,
	username string,
	tokenNames, groups []string,
	handleDetail func(log *Log, cacheReadTokens, cacheCreationTokens int) error,
) ([]LogSummaryByKey, []LogDetailByKeyModel, error)
```

### 2. 核心契约
- **单次流式遍历与 ClickHouse 兼容**：日志库可能为无可靠自增 `id` 的独立 ClickHouse，**严禁使用依赖 `id` 游标的 `FindInBatches`** 或为三张表扫描三次。必须用带 `ctx` 的 `Rows()`、最小列选择与 `ORDER BY created_at asc` **遍历一次**，同步完成全量聚合与流式回调写入；三个工作表均用 `excelize.StreamWriter` 且全部 `Flush()` 后返回；context 取消或回调/扫描出错须立即终止并返回服务端错误。
- **参数与空值**：`start_timestamp`/`end_timestamp` 必填合法整数；`group`/`token_name` 支持重复参数多值筛选；历史空分组保留空串，不得映射为默认分组；筛选为空仍返回含三表及表头的有效工作簿。
- **三张工作表口径**：每表顶部含标题与元信息（表头不一定在第 1 行），Anthropic 输入 Token 须含 cache read/creation 且同行 `other` 只解析一次：
  1. **汇总统计**：列为 `分组`、`API Key 名称`、`请求次数`、`请求 Token 数`、`请求额度 (USD)`，按 `(分组, API Key, 用户名)` 全量聚合，有数据时底部合计用 `SUBTOTAL` 公式（位于筛选范围外）。
  2. **模型明细**：分段表（分组+API Key 标题 + 段内表头 + 模型数据 + 静态小计，按 `(分组, API Key, 用户名, 模型)` 全量聚合，小计不跨分组合并，不做整表下拉筛选）。
  3. **请求日志**：列为 `时间`、`分组`、`API Key`、`模型`、`输入 Tokens`、`输出 Tokens`、`额度消耗 (USD)`、`耗时(s)`、`是否流式`、`渠道 ID`、`请求 ID`。仅写入按 `created_at` 升序的前 **500,000** 条（静默截断，汇总与模型明细仍覆盖全量）。输入 Token 单元格按内容选样式：含缓存说明写文本左对齐，无缓存说明写数值并套 `#,##0` 右对齐。

---

## 三、回归测试锚点

- 公共令牌日志：Controller `TokenAuthReadOnly` 带后缀定位与参数解析；Model `type=0`/非消费类型/Anthropic cache 口径与复合索引 `AutoMigrate`；前端仅以 `/api/usage/token/` 验 Key 与完整筛选 Query key。
- Excel 导出：Model 同 Key 多分组聚合、回调错与取消传播；Controller 重开生成工作簿校验三表、元信息、分组列、缓存文本与无缓存 `#,##0` 数值样式、`SUBTOTAL` 公式及旧公开聚合方法兼容。
