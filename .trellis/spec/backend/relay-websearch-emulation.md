# Relay WebSearch 模拟契约

> 约束 Claude Messages (`/v1/messages`) 与 OpenAI Chat Completions (`/v1/chat/completions`) 纯 WebSearch 请求在渠道级 `setting.web_search` 配置、密钥脱敏、Tavily/AnySearch provider 调用、Relay 短路、响应构造与单次计费间的契约。Anthropic effort 日志见 [消费与错误日志扩展契约](./consume-log-extensions.md)，Claude 转 Gemini 缓存前缀见 [Claude 转 Gemini 缓存前缀契约](./relay-claude-gemini-cache-prefix.md)。

---

## 1. 适用范围、所有权与签名

- **定位与风险**：面向不支持原生联网搜索的渠道按渠道调用 Tavily/AnySearch 并返回兼容响应。未启用 `web_search.enabled` 时必须走原上游转发（不得本地报 400）；启用时只能在协议转换/透传前本地短路并构造响应，**严禁将搜索结果、时间戳或随机 ID 写回待转发上游请求体**（防破坏 Claude prompt caching 前缀与污染下游链路）。
- **薄层文件所有权**（同 package 保持零多余导出）：
  - `dto/channel_websearch_settings.go`（`dto/channel_settings.go` 只留 `WebSearch` 字段）
  - `controller/channel_websearch_setting.go`（`controller/channel.go` 仅留 `sanitizeChannel(s)ForResponse`、`normalizeChannelWebSearchForCreate`、`mergeChannelWebSearchAPIKey` 窄调用）
  - `relay/websearch_emulation.go`（共用校验、代理 Client、30s 超时、provider 创建与错误映射）
  - `relay/claude_websearch_emulation.go` / `relay/chat_websearch_emulation.go`（`claude_handler.go` 与 `compatible_handler.go` 仅留窄条件分派）
- **核心签名**：
```go
type ChannelWebSearchSettings struct {
	Enabled          bool     `json:"enabled,omitempty"`
	Provider         string   `json:"provider,omitempty"`
	APIKey           string   `json:"api_key,omitempty"`
	APIKeyConfigured bool     `json:"api_key_configured,omitempty"`
	ClearAPIKey      bool     `json:"clear_api_key,omitempty"`
	MaxResults       int      `json:"max_results,omitempty"`
	SearchDepth      string   `json:"search_depth,omitempty"`
	Freshness        string   `json:"freshness,omitempty"`
	ContentTypes     []string `json:"content_types,omitempty"`
}
func (s *ChannelWebSearchSettings) Normalize()
func (s ChannelWebSearchSettings) HasAPIKey() bool
func (s ChannelWebSearchSettings) ValidateForRelay() error

type Provider interface {
	Name() string
	Search(ctx context.Context, req SearchRequest) (*SearchResponse, error)
}
func NewProvider(settings dto.ChannelWebSearchSettings, httpClient *http.Client) (Provider, error)

// Claude / Chat 识别、提取与构造
func IsPureClaudeWebSearchRequest(request *dto.ClaudeRequest) bool
func ExtractClaudeWebSearchQuery(request *dto.ClaudeRequest) string
func BuildClaudeWebSearchResponse(messageID, toolUseID, modelName, query string, results []SearchResult, inputTokens, outputTokens int) *dto.ClaudeResponse
func BuildClaudeWebSearchStreamEvents(messageID, toolUseID, modelName, query string, results []SearchResult, inputTokens, outputTokens int) []*dto.ClaudeResponse
func IsPureChatWebSearchRequest(request *dto.GeneralOpenAIRequest) bool
func ExtractChatWebSearchQuery(request *dto.GeneralOpenAIRequest) string
func BuildChatWebSearchResponse(responseID string, created int64, modelName, query string, results []SearchResult, inputTokens, outputTokens int) *dto.OpenAITextResponse
func BuildChatUsage(inputTokens, outputTokens int) *dto.Usage
```

---

## 2. 核心契约

### 配置存储与密钥安全
- 存于 `model.Channel.Setting.web_search`（无需 DB 迁移）。`provider` 仅 `tavily`/`anysearch`（启用未指定默认 `tavily`）；`max_results` 裁剪 `1..20` 默认 `5`；`search_depth` 仅 `basic`/`advanced`（非法归一 `basic`）；AnySearch `freshness` 仅空/`day`/`week`/`month`/`year`，`content_types` trim/lowercase/去空/去重/白名单过滤。
- DB 存真实 `api_key`，管理 API 响应副本移除 `api_key` 只返 `api_key_configured`（严禁污染模型/DB 导致复制或后续编辑丢 key）。Tavily 启用必填 key；AnySearch key 可选。更新时 `api_key` 为空且 `clear_api_key != true` 沿用旧 key；显式清空须传 `clear_api_key=true`。复制渠道保留原始配置与真实 key。

### Provider 调用与解析
- **Tavily**：POST `https://api.tavily.com/search`，仅通过 `Authorization: Bearer <api_key>` 鉴权，请求体严禁含 key。
- **AnySearch**：POST `https://api.anysearch.com/mcp`，JSON-RPC `method=tools/call`、`search`，有 key 才发 Bearer 头。针对 `result.content[{type:"text"}]`，`collectAnySearchResultsFromText` 必先尝 JSON，再经 `parseAnySearchMarkdownResults` 拆分 Markdown 条目（`## Search Results ...` / `### N. 标题` / `- **URL**: <url>` / `- 摘要 ... date: <日期>`）为逐条 `SearchResult{URL,Title,Snippet,PageAge}`，均失败才退化单条 `fallbackAnySearchTextResult`。
- JSON 编解码必用 `common.*`；响应体读取设大小上限；错误消息严禁含完整 key、请求/响应体或对话内容。

### Relay 短路时机、响应与计费
- **触发条件**：
  - Claude：`tools` 恰好含 1 个搜索工具（`type` 或 `name` 为 `web_search`、`web_search_` 前缀或 `google_search`）；混合/多/非搜索工具走原链路。
  - Chat：`RelayModeChatCompletions`、`web_search_options != nil`、`tools` 为空且旧 `functions` 缺失/`null`/空数组；其余（含畸形 `functions`）走原链路。
- **短路时机**：`web_search.enabled=true` 时，Claude 必须在 `ConvertClaudeRequest`/`RemoveDisabledFields`/`ApplyParamOverride`/`NewOutboundJSONBody`/`DoRequest` 之前短路；Chat 必须在 `adaptor.Init` 后、Chat-to-Responses/请求透传（本地模拟优先于透传）/`ConvertOpenAIRequest`/参数覆盖前短路。均不修改原始请求对象。
- **响应格式**：Claude 非流返回 `server_tool_use` + `web_search_tool_result` + 文本摘要，流式按 `message_start`/`content_block_start|stop`/`message_delta`/`message_stop` 发送。Chat 非流返回 `object=chat.completion` + assistant 文本摘要 + `finish_reason=stop` + 标准 usage（首版不返 citation/annotations、不曝 Claude 块、不二次调用上游），流式依序发 assistant 起始/摘要/stop/可选 usage（遵守 `ShouldIncludeUsage`）/`[DONE]`；Chat 模型名优先 `UpstreamModelName` 回退请求模型，输入 Token 优先预估回退字符数，输出按摘要估算。
- **单次计费**：Claude 与 Chat 成功短路均设 `c.Set("claude_web_search_requests", 1)` 并调 `service.PostTextConsumeQuota`；Chat 额外设 `ContextKeyChatWebSearchLocalEmulation=true`，禁止 `*-search-preview` 模型再叠加一次 `web_search_preview` 费。

---

## 3. 校验矩阵与回归测试锚点

| 条件 | 行为 |
|---|---|
| `web_search.enabled=false` 或混合/非纯搜索请求 | 跳过本地模拟，走原有上游转发链路 |
| 启用但 provider 非法 / Tavily 缺 key / 末条非 user 或无文本 / 代理非法 | Relay `400` + `ErrOptionWithSkipRetry()`（管理 API 保存缺 key 返 `{success:false}`） |
| provider HTTP 非 2xx / JSON 解析失败 / 空响应 | Relay `502` + `ErrOptionWithSkipRetry()`（错误不含 key） |
| Chat 本地模拟遇 `*-search-preview` 模型 | 仅计 1 次 `web_search`，不重复计 `web_search_preview` |

- **测试锚点**：`dto/channel_websearch_settings_test.go`、Controller 脱敏/继承/清空/复制隔离、Provider Bearer 鉴权与 `TestNormalizeAnySearchResponseFromMCPMarkdownText`、Claude/Chat 识别/不改原请求/流式 usage 开关/`502` 不泄密与单次计费测试。
- **命令**：`go test ./dto ./controller ./relay/websearch ./relay ./service -count=1`。
