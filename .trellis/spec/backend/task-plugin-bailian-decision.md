# 百炼决策插件同步输入用量结算契约

> 约束 `scripts/task-plugins/bailian-decision.js`（任务插件 API v1，key 为 `bailian-decision`）的原生协议、同步完成交付与输入 Token 结算边界。升级后须核对宿主 `json-order@1`、`retainResult` 与同步完成用量契约。

---

## 1. 适用范围与签名

- **触发条件**：修改 `scripts/task-plugins/bailian-decision.js` 的原生协议、同步完成或用量钩子，或调整插件专用计费表达式。源码经原生管理接口安装。
- **入口与钩子**：
```text
POST /v1/systemone
POST /bailian-decision/v1/systemone
buildSubmitRequest(ctx) -> {url, method, headers, body}
parseSubmitResponse(ctx, response) -> {taskId, taskData, immediate}
extractUsage(ctx) -> {input_tokens: 268288} | null
extractUsageOnComplete(ctx, result, body) -> {input_tokens: number}
```

---

## 2. 核心契约

- **协议与边界**：模型为 `decision-model`；请求含 `model`、`state`、`questions` 及可选 `image`/`images`。`state` 支持文本/对象/数组并经 `json-order@1` 保留成员顺序；`questions` 支持 `choice`（1–255 项）、`noul`、`score`（2–255 级）上限 16 个，图像总数最多 16 张。
- **宿主分发与交付**：模型 Key、用户分组、模型白名单与额度限制由宿主原生分发链执行；插件使用渠道地址/凭据将映射后模型与原生参数发往 `/v1/systemone`。成功响应校验模型与逐问题答案类型，返回 `immediate.status=SUCCESS`、`taskId=ctx.publicTaskId`，原生 presenter 返回完整百炼响应；`retainResult=false`，宿主保留记账任务行并在提交时交付结果。
- **计费表达式与预扣/完成结算**：
  - `usageSchema.input_tokens` 描述为“输入 Token 单价”，单位 `token`；表达式 `tier("base", u("input_tokens") * P / 1000000)`（`P` 为每百万输入 Token 美元价），绑定 `bailian-decision::decision-model`，价格快照与组倍率由宿主冻结。
  - 按最大输入 `268288` Token 预留；完成钩子仅接受 `[0, 268288]` 整数 `usage.input_tokens`，在单次 `BillingSession` 结算前调整预扣；旧倍率查询 `usagePurpose=billing_ratios` 返回 `null`。
  - **关键边界**：不得在 `parseSubmitResponse` 因缺失 usage 拒绝已完成答案（会误走失败退款）；应先确认答案交付，再由 `extractUsageOnComplete` 抛错，由宿主保留预扣并记录 `completion usage failed; retaining reserved quota` 警告。

---

## 3. 校验矩阵与回归测试锚点

| 条件 | 结果 |
|---|---|
| 合法同步响应 + 实际输入用量（含 0） | 原生返回答案，按冻结价格/组倍率结算一次（0 则零额归还预扣） |
| 已返回有效答案，但用量缺失/负数/非整数/超上限 | 完成钩子抛错，宿主保留预扣并写 WARN 日志 |
| 请求参数非法 / 响应模型或答案类型不匹配 | 发往上游前拒绝 / 拒绝解析为成功任务 |
| 上游返回 HTTP 错误 | 走宿主失败退款链，保留原生错误语义 |

- **对账与测试**：`BATCH_UPDATE_ENABLED` 环境按 `BATCH_UPDATE_INTERVAL` 等待回写并复用原请求 ID 逐笔核对钱包/Key/任务/消费日志。
- **命令**：`node --test scripts/task-plugins/bailian-decision.test.mjs`；隔离宿主镜像验收两个入口、模型 Key、分组倍率、预扣/实扣/退款、异常用量保留预扣与 WARN 日志；生产验收后清理临时账号/Key/会话。
