# Relay 视觉辅助分批、缓存与 WorkBuddy 过滤契约

> 约束视觉辅助的用户意图绑定、渠道级有界多图分批（8 MiB 请求体上限）、HybridCache 缓存键、WorkBuddy 系统上下文过滤及旧缓存迁移。主链路接入与端点请求构造见 [Relay 视觉辅助契约](./relay-vision-assist.md)。

---

## 一、用户意图驱动与渠道级有界多图识别

### 1. 签名与前端字段
```go
type ChannelVisionAssistSettings struct {
	MultiImageMode    string `json:"multi_image_mode,omitempty"`
	CombinedMaxImages int    `json:"combined_max_images,omitempty"`
}

type visionAssistUnitPlan struct {
	Units              []visionAssistUnit
	SplitByImageCount  bool
	SplitByPayloadSize bool
}

type VisionAssistResult struct {
	Image      VisionAssistImage
	ImageCount int
	Combined   bool
	Text       string
	CacheHit   bool
	Reused     bool
}

func extractVisionAssistUserMessage(request dto.Request) string
func extractVisionAssistUserTexts(request dto.Request) []visionAssistUserText
func resolveVisionAssistUserMessages(request dto.Request, images []VisionAssistImage) map[int]string
func normalizedVisionAssistMultiImageMode(setting dto.ChannelVisionAssistSettings) string
func normalizedVisionAssistCombinedMaxImages(setting dto.ChannelVisionAssistSettings) int
func buildVisionAssistUnitPlan(setting dto.ChannelVisionAssistSettings, prompt string, userMessages map[int]string, images []VisionAssistImage, multiImageMode string, combinedMaxImages int) visionAssistUnitPlan
func estimateVisionAssistImageURLPayloadBytes(image VisionAssistImage) (int, bool)
func estimateVisionAssistRequestEnvelopeBytes(setting dto.ChannelVisionAssistSettings, prompt, userMessage string, images []VisionAssistImage) (int, bool)
func buildVisionAssistCacheKey(setting dto.ChannelVisionAssistSettings, prompt, userMessage, multiImageMode string, images []VisionAssistImage) string
```

- 前端：`vision_assist_multi_image_mode: 'separate' | 'combined'`、`vision_assist_combined_max_images: number`。

### 2. 核心契约
- **用户意图按消息绑定**：`extractVisionAssistUserMessage` 保持兼容语义；`ApplyVisionAssist` 必须经 `resolveVisionAssistUserMessages` 将每批图片仅绑定到**同一 `MessageIndex` 的非空用户文本**，不得继承更早或更晚消息的问题。
  - 最新用户消息纯文本无新图时，不得覆写历史图片问题或改变历史缓存键（目标模型基于首次识图回答追问，辅助模型不重调/不审计/不计费）。
  - 最新用户消息带新图时，新问题仅绑新图，历史图片继续命中原缓存。
  - OpenAI Chat 经 `Message.ParseContent()`，Claude 兼容字符串与 `type=text` 块，Responses 兼容字符串 `input` 与普通 `role=user` 消息；`function_call_output`、`custom_tool_call_output`、system/assistant/tool 不得成为用户问题；无用户文本时退化为「识图规则 + 图片」。
  - 辅助请求维持单条 `role=user` 多模态消息（识图规则 → 可选用户问题 → 可选多图说明 → 有序编号与图片）；用户问题只定识图重点、不覆盖渠道规则，默认提示词须将图片文字视作待分析数据而非指令并保留不确定性。
- **多图模式与有界分批**：
  - `multi_image_mode` 后端只认精确值 `combined`，空值/大小写变体/空格/未知值一律归一为 `separate`；`combined_max_images` 合法整数 `1..64`，缺失/≤0/>64 统一默认 `5`。
  - 前端新建默认 `combined` + `5`；编辑历史渠道时缺失/非法模式显 `separate`，缺失/非整数/越界上限回退 `5`，表单使用整数 schema、`min=1 max=64 step=1` 且仅在 `combined` 显示。
  - `separate` 始终一图一批；`combined` 先按 `MessageIndex` 隔离（严禁跨消息合并），再按原图顺序贪心分批，每批 ≤ `combined_max_images` 张且完整序列化辅助请求 ≤ 固定 **`8 MiB`**。
  - 大小计算必须覆盖模型、规则、用户问题、多图说明、图片编号、detail、MIME、JSON 结构与转义后 URL（允许空 URL 骨架加各 URL JSON 编码长度以避免重复拷贝 Base64，但结果必须与 `common.Marshal(buildVisionAssistRequest(...))` 一致）。估算失败保守切割；单图自身超 `8 MiB` 独立成批不在规划层拒绝。
  - 分批不改全局 `Index`、`MessageIndex` 与写回顺序；每成功批次写回一次，统计按实际图片数累计；合并失败遵循既有重试与失败策略，不隐式降级为逐张识别；`strip_image=false` 须保留原图与文本顺序。
- **缓存键与执行日志**：
  - 缓存键按最终批次生成，包含辅助渠道、辅助模型、规则哈希、该批次有效用户文本哈希、规范化模式与有序图片源哈希/detail/MIME；**严禁包含**请求 ID、会话 ID、消息索引、批次序号、并发数、worker 顺序或 `combined_max_images`（配置变动导致批次成员不变时必须复用原缓存）。缓存值只存文本。
  - 普通执行日志记录 `vision_assist_combined_max_images`、`vision_assist_batch_count`、`vision_assist_batch_image_counts`、`vision_assist_split_applied` 与 `vision_assist_split_reason`（仅 `image_count` / `payload_size` / `image_count_and_payload_size`），不记用户原文/正文/图片。

---

## 二、WorkBuddy 系统上下文过滤与旧缓存迁移

### 1. 签名
```go
func filterWorkBuddyVisionAssistUserMessage(raw string) (effective string, changed bool)

type visionAssistUnit struct {
	Images            []VisionAssistImage
	UserMessage       string // 过滤后 effective 文本（规划、估算、请求、primary key）
	LegacyUserMessage string // 原始 raw 文本（仅 legacy key 兼容查询）
}
```

### 2. 核心契约
- **精确黑名单过滤**：首项仅移除完整的顶层 `<system-reminder ... data-role=user-context ...>...</system-reminder>`（标签名、属性名与值 ASCII 大小写不敏感，`_` 与 `-` 等价；开始标签允许属性重排、附加属性、单双引号或无引号简单值）。未闭合、畸形、嵌套、自闭合、非 `user-context` 或未知标签必须原样保留，严禁猜测删除。
- **保留与连接**：保留 `user_query`、`image_local_path` / `image-local-path`、本地路径、图片引用与未知正文原顺序，仅裁删除边界空白并以稳定换行连接；无匹配块返回 `raw, false`。主请求始终保留 raw 文本。
- **缓存查询与回填顺序**：固定 `primary -> legacy -> caller`。仅当 primary **正常未命中**且两键不同时查 legacy（primary 读取报错跳过 legacy 直接进入 caller）。legacy 命中按缓存命中返回并用当前渠道 TTL 回填 primary（回填失败仅告警不转 caller）；新上游非空结果**只写 primary**，严禁长期双写 legacy。
- **请求内去重联动**：请求内去重以 primary key 为准；若较早单元已登记 primary miss、较晚等价单元通过不同 legacy key 命中，必须同时解析较早 pending 单元，不再调用 caller。

---

## 三、校验矩阵与回归测试锚点

| 条件 | 行为 |
|---|---|
| `combined` 同消息 39 图、上限 5 | 稳定拆成 `5×7 + 4`，跨消息独立分批 |
| 候选批完整请求体 > 8 MiB / 单图 > 8 MiB | 加入下图前切割并记 `payload_size` / 单图独立成批不报错 |
| 仅本地路径变化 vs 仅 `system-reminder` 变化 | 本地路径变必 miss；仅 `data-role=user-context` 变复用 primary |
| 部署前已有 raw 缓存 | primary miss → legacy hit → 复用并回填 primary，caller=0 |
| 未闭合/畸形/嵌套/其他 role 标签 | 原文保留，绝不越界删除用户问题 |

- **后端测试**：`TestExtractVisionAssistUserMessage`、`TestResolveVisionAssistUserMessages*`、`TestApplyVisionAssistCombinesImagesFromSameMessage`、`TestBuildVisionAssistUnitPlan*`、`TestEstimateVisionAssistRequestEnvelopeMatchesSerializedPayload`、`TestNormalizedVisionAssistCombinedMaxImages`、`TestApplyVisionAssistReuses*`、`TestFilterWorkBuddyVisionAssistUserMessage`、`TestApplyVisionAssistUsesSystemReminderFilteredCacheKey`、`TestApplyVisionAssistReusesLegacyWorkBuddyCacheAndBackfillsPrimary`、`TestApplyVisionAssistLegacyHitResolvesEarlierDuplicatePrimaryMiss`。
- **命令**：`go test -race ./service -run 'VisionAssist' -count=1`、`cd relaykit && GOWORK=off go build ./...`、`cd web && bun test src/features/channels/lib/channel-form.test.ts src/features/channels/components/drawers/sections/__tests__/vision-assist-multi-image-mode.test.tsx && bun run typecheck && bun run build`。
