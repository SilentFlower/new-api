# Claude Messages 转 Gemini 缓存前缀契约

> 约束入站格式为 Claude Messages、目标格式为 Gemini 时，系统指令与动态 Hook / Read 截断提示的位置归属，避免破坏前缀稳定性与提示词缓存命中。

---

## 1. 适用范围

- 适用于 Claude Messages 经 Chat 中转或直转 Gemini GenerateContent 的系统消息与工具结果组装逻辑。

---

## 2. 核心契约

- **普通系统文本合并**：原始格式为 Claude Messages、目标格式为 Gemini 时，Chat 中转按顺序合并同一条 `system` 或 `developer` 消息的文本块；非空普通指令逐条汇入全局 `systemInstruction`，空文本省略。
- **UserPromptSubmit Hook 归位**：当当前最后一条 Gemini 内容为用户消息时，以 `UserPromptSubmit hook additional context: ` 开头的历史 `system` 文本不写入全局 `systemInstruction`，而是随该轮用户内容发出；分批工具结果先归位，钩子文本在下一条模型消息前或请求末尾追加。
- **Read 截断提示归位**：Claude 直转 Gemini 时，若同一用户轮存在通过 `tool_use_id` 配对的 `Read` 结果，且当前历史 `system` 为单行 `[Truncated: …]`、包含数字行范围 `lines 起始–结束 of 总数 total`（接受 `–` 与 `-`）及分页指令 `Read with offset=数字 limit=数字`，原文同样追加到本轮所有工具结果之后；其余系统文本仍按原规则汇入 `systemInstruction`。

---

## 3. 回归测试锚点

- `TestClaudeGeminiKeepsSystemTextBlocks`：核对系统文本块合并与空值省略。
- `TestClaudeGeminiPromptHookPreservesCachePrefixAfterToolResults`：核对三种钩子表示、分批工具回填与续轮缓存前缀。
- `TestGeminiPromptHookConversionScope`：核对 Claude 顶层指令与普通 Chat 来源边界。
- `TestClaudeGeminiReadTruncationNoticeKeepsCachePrefix`：核对截断提示从文本块数组转为历史字符串、回填数据与缓存前缀稳定（结果自带 `Read` 名称时仍按原调用 ID 核验）。
