# [已归档] 渠道单用户每日额度 v1 旧版接口与回滚参考

> 本文件归档已于预算 v2 中下线的 `user-daily-quota` 旧版字段、签名与管理 API，仅供历史数据排查与版本回滚对照查阅，**严禁在新代码中重新接入**。现行契约见 `../backend/channel-period-budget-fallback.md`、`../backend/channel-period-budget-usage.md` 与 `../backend/channel-user-daily-quota.md`。

---

## 1. 已下线的旧版模型与上下文签名

- `Channel.UserDailyQuotaLimit *int`（现已 `json:"-"`，仅保留供迁移读取）
- 已删除的上下文键与快照字段：`ContextKeyChannelUserDailyQuotaLimit`、`ContextKeyChannelUserDailyQuotaUsed`、`ChannelMeta.ChannelUserDailyQuotaLimit`
- 已由预算 v2 替代的服务入口：`CheckChannelUserDailyQuota`、`RecordChannelUserDailyQuota`、`RecordRelayChannelUserDailyQuota`、`ListChannelUserDailyQuota`、`SetChannelUserDailyQuota`

## 2. 已下线的旧版管理 API（现返回 404）

- `GET /api/channel/:id/user-daily-quota`（原 `ChannelRead`，返回 `channel_id/limit/storage_mode/reset_at/page/page_size/total/items`）
- `PUT /api/channel/:id/user-daily-quota/:user_id`（原 `ChannelOperate`，body `{"used_quota": 500000}`，原审计 action `channel.user_daily_quota_set`）
- 现行替代接口：`GET/PUT /api/channel/:id/budgets/:budget_id/usage`、`GET /api/channel/:id/budgets/usage-summary`

## 3. 历史管理员错误日志结构参考

```json
{
  "other": {
    "admin_info": {
      "channel_user_daily_quota": {
        "channel_id": 80,
        "user_id": 123,
        "limit": 1000000,
        "used": 1000000,
        "error_code": "channel_user_daily_quota_exceeded"
      }
    }
  }
}
```
