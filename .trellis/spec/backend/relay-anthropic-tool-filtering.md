# Anthropic 渠道客户端工具过滤契约

## 场景：按工具名删除出站工具声明

### 1. 适用范围

在原生 Anthropic 渠道上配置按名称过滤客户端工具。涉及 `POST /v1/messages` 和选到同一渠道的 `POST /v1/messages/count_tokens`。

### 2. 接口与配置

- 管理端使用「编辑渠道 → 参数覆盖」。管理 API 用 `GET /api/channel/:id` 回读，用 `PUT /api/channel/` 保存。写入字段为渠道 `id` 和 JSON 字符串 `param_override`。
- 在已有 `operations` 的渠道，把 `prune_objects` 追加到数组末尾，使它检查前序操作生成的工具清单。
- 操作的 `path` 为 `tools`。对象级条件填在 `value.conditions`，条件路径 `name` 相对于每个工具对象。设置 `value.recursive=false` 将检查限制在工具对象层。

### 3. 执行契约

- 原生生成路径在协议转换和出站插件之后，对上游 JSON 执行渠道覆盖。全局 `global.pass_through_request_enabled` 和渠道 `setting.pass_through_body_enabled` 均关闭时才进入该路径。
- 计数入口从请求构造上游 JSON，并直接执行所选渠道的参数覆盖。生成请求的透传开关与计数入口的覆盖调用各自生效。
- `regex` 使用 Go 正则。用 `^` 和 `$` 限定完整名称。示例按大小写匹配。匹配到的工具声明整项删除，附着在该项上的 `cache_control` 一同移除。
- 工具选择由 `tool_choice` 单独表达。要在客户端强制点名禁用工具时返回 HTTP 400，可在清理前加 `return_error`，用 `AND` 同时要求 `tool_choice.type` 等于 `tool`，且 `tool_choice.name` 命中同一正则。
- 全局或分组复用时，可把相同 JSON 填入内置「全局参数覆盖」请求插件的 `override`。该插件运行于 `outbound`，渠道参数覆盖随后执行。保留生成请求透传时，可通过全局或入站时已确定分组的前置 `ingress` 插件改写 `tools`。

### 4. 验证与边界

| 输入或配置 | 预期结果 |
| --- | --- |
| `Artifact`、`artifact`、`mcp__example__Artifact` 同时出现在 `tools` | 删除 `Artifact`，按原顺序输出后两项 |
| `tools` 缺失 | 跳过清理操作 |
| 所有工具声明都命中 | 输出 `"tools": []`，由调用方单独处理仍适用的 `tool_choice` |
| `/v1/messages` 开启任一透传开关 | 进入透传分支并跳过渠道覆盖 |
| `/v1/messages/count_tokens` 选到配置规则的渠道 | 上游计数请求也删除命中的工具 |

### 5. 配置示例

这份示例使用 Flower2API 的默认工具名清单。

```json
{
  "operations": [
    {
      "mode": "prune_objects",
      "path": "tools",
      "value": {
        "recursive": false,
        "conditions": [
          {
            "path": "name",
            "mode": "regex",
            "value": "^(Artifact|ArtifactComments|ArtifactData|ArtifactCheck|DesignSync)$"
          }
        ]
      }
    }
  ]
}
```

将操作路径填成 `tools.*.name` 会把目标定位到名称字段。删除整个工具对象时，操作路径应填 `tools`，匹配路径应填 `name`。

### 6. 测试与回退

- 用 [参数覆盖引擎](../../../relay/common/override.go) 执行示例，断言工具完整名称匹配、输出顺序、缺失列表和空列表行为。
- 用桩上游核对 [生成入口](../../../relay/claude_handler.go) 的普通转发和透传分支，以及 [计数入口](../../../controller/claude_count_tokens.go) 发出的 `tools`。上线核对已保存的规则、透传开关和渠道缓存刷新。
- 回退时移除新增的 `prune_objects` 操作，然后回读渠道配置并确认缓存刷新。
