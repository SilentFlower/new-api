# 目录结构

> 本项目后端代码的组织方式和文件布局规范。

---

## 概述

本项目是一个 Go 语言构建的 AI API 网关/代理，采用**扁平分层架构**：

```
Router -> Controller -> Service -> Model
```

Go 模块路径：`github.com/QuantumNous/new-api`，Go 版本：1.22+

每个顶级目录即为一个独立的 Go 包，子包仅在需要进一步组织时创建。

---

## 模块组织

### 新增功能的文件放置规则

| 代码类型 | 放置位置 | 示例 |
|----------|---------|------|
| HTTP 路由 | `router/` 中对应的路由文件 | API 路由 -> `api-router.go` |
| 请求处理 | `controller/` 按领域实体命名 | `controller/pricing.go` |
| 业务逻辑 | `service/` 按功能命名 | `service/billing.go` |
| 数据模型 | `model/` 按实体命名 | `model/subscription.go` |
| AI 转发核心与适配器 | `relay/` 与 `relay/channel/{provider}/` | `relay/relay_adaptor.go` |
| 请求/响应结构 | `dto/` 按供应商或功能命名 | `dto/openai_request.go` |
| 常量定义 | `constant/` 按类别命名 | `constant/channel_type.go` |
| 核心类型 | `types/` | `types/error.go` |
| 共享工具 | `common/` | `common/redis.go` |
| 中间件 | `middleware/` | `middleware/rate-limit.go` |
| 配置管理 | `setting/` 按配置域分子包 | `setting/ratio_setting/` |
| 后端国际化 | `i18n/`（含 `locales/`） | `i18n/i18n.go` |
| OAuth / 日志 / 内部库 | `oauth/`、`logger/`、`pkg/` | `pkg/cachex/` |

### 新增供应商适配器

每个供应商在 `relay/channel/{provider}/` 下有独立的子包，典型文件分工：

- `adaptor.go`：实现 `Adaptor` 接口
- `constants.go`：模型列表和供应商常量
- `dto.go`：供应商专属请求/响应类型（如需）
- `relay-*.go`：请求/响应转换逻辑（如复杂）

任务类供应商（视频/音乐生成）放在 `relay/channel/task/{provider}/` 下。

---

## 命名规范

### Go 后端文件命名

| 规范 | 说明 | 示例 |
|------|------|------|
| **snake_case**（推荐） | 新文件应使用下划线分隔 | `channel_cache.go`, `token_counter.go`, `relay_info.go` |
| **kebab-case**（历史遗留） | 部分旧文件使用短横线分隔 | `rate-limit.go`, `go-channel.go` |
| **单词** | 简单实体名直接使用 | `channel.go`, `user.go`, `token.go` |

**规则**：新文件统一使用 **snake_case**。

### React 前端文件命名

| 类型 | 规范 | 示例 |
|------|------|------|
| 组件文件 | PascalCase | `LoginForm.jsx`, `DashboardHeader.jsx` |
| 工具文件 | camelCase | `api.js`, `token.js`, `quota.js` |
| 常量文件 | camelCase + `.constants` | `channel.constants.js` |
| 页面目录 | PascalCase | `Home/`, `Channel/`, `Setting/` |

---

## 路由组织模式

路由采用**按领域拆分**模式，在 `router/main.go` 的 `SetRouter()` 中依次调用：

| 路由函数 | 文件 | 前缀 | 用途 |
|----------|------|------|------|
| `SetApiRouter()` | `api-router.go` | `/api/*` | 管理 API（用户、Token、渠道、设置等） |
| `SetDashboardRouter()` | `dashboard.go` | `/dashboard/billing/*` | 仪表盘计费查询 |
| `SetRelayRouter()` | `relay-router.go` | `/v1/*` | AI API 转发（OpenAI/Claude/Gemini 兼容） |
| `SetVideoRouter()` | `video-router.go` | `/v1/video/*` | 视频生成 API |
| `SetWebRouter()` | `web-router.go` | `/` | React SPA 静态文件 |

### 中间件链模式

路由通过 `.Use()` 链式调用中间件，典型顺序：

```go
relayRouter.Use(
    middleware.RouteTag("relay"),          // 路由标签（用于指标）
    middleware.TokenAuth(),                // Token 认证
    middleware.SystemPerformanceCheck(),   // 系统负载检查
    middleware.ModelRequestRateLimit(),    // 模型级限流
    middleware.Distribute(),              // 渠道选择分发
)
```

---

## 示例：添加新的 API 端点

以添加 "定价管理" 功能为例，涉及文件：

1. **路由**: `router/api-router.go` - 添加 `/api/pricing/*` 路由
2. **控制器**: `controller/pricing.go` - 处理 HTTP 请求
3. **服务**: `service/pricing.go` - 业务逻辑（如有）
4. **模型**: `model/pricing.go` - GORM 模型与数据库操作
5. **DTO**: `dto/pricing.go` - 请求/响应结构体
