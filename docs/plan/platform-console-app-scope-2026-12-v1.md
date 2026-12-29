# 平台管理台按应用作用域强制隔离方案（One-Time Ticket + HttpOnly Cookie）

> 版本：v1（已实施） · 日期：2026-12-30
> 目标：将「从 good-review 应用页进入云 Harness」的隔离从 URL 参数临时过滤升级为服务端签发的应用作用域凭证，所有权限判断只信任服务端凭证。

## 1. 背景与问题

此前从主面板进入平台管理台通过 URL 传递 `?tenant_id=default&app_id=good-review`，平台页在前端把筛选输入框设为只读并隐藏其他标签。该方案存在本质缺陷：

1. 作用域来自客户端可随意修改的 URL/query/body，服务端 `/api/platform/*` 仍以全局管理员身份执行，跨租户/跨 App 只需改参数或直接调接口。
2. `/api/platform/sessions/:id`、`DELETE /sessions/:id`、`/runs/:id/cancel`、`/dsh-ticket`、`/dsh-exec` 仅按资源 ID 查询，不校验资源归属。
3. 主面板与平台管理台共用同一份管理员 JWT，前端隐藏标签不构成安全边界。

## 2. 目标与非目标

### 2.1 目标
- 应用入口（good-review）进入平台管理台时，由服务端签发**固定 `default / good-review`** 的短期一次性票据，客户端不能指定或修改租户/App。
- 票据兑换为短期 `HttpOnly`、`SameSite=Lax` Cookie（scoped token，带类型与 audience 标记），前端使用后立刻从 URL 去掉 ticket。
- `/api/platform/*` 使用独立鉴权中间件，解析两类身份：
  - 平台管理员 JWT：`scope = all`，保持原有全局能力；
  - 应用作用域 Cookie：绑定 `tenant_id`、`app_id`，仅可访问云 Harness 会话能力。
- 服务端对 scoped 身份强制做接口白名单、列表过滤和资源归属校验；跨 scope 返回 404（管理接口返回 403）。
- 平台页 scoped 模式只展示云 Harness、显示固定范围、不读取/不上送本地管理员 JWT；凭证过期提示从主面板重新进入。直接打开 `/platform-console/` 的管理员全局模式保持不变。
- 主面板「云 Harness」入口先调用票据接口，再跳转 `/platform-console/?ticket=...`，不再拼接 `tenant_id/app_id`。

### 2.2 非目标
- 不拆分当前主面板登录角色：主面板登录仍签发平台管理员 JWT，管理员本身仍可直接调用全局接口；若要求主面板用户绝不具备平台管理员能力，需要后续单独拆分登录角色与 JWT 类型。
- 不改变 `/harness-ui/<session_id>/` 的会话级聊天票据/Cookie 代理鉴权模型；只保证聊天票据只能为 scope 内会话签发。
- 不引入持久化票据存储；票据为进程内短期一次性存储，重启即失效（失败关闭）。

## 3. 接口设计

所有接口均挂载在 `/api/platform` 下（独立分组，不再复用 `/api` 的 `AuthMiddleware`）。

| 方法与路径 | 鉴权 | 说明 |
|---|---|---|
| `POST /api/platform/console-ticket` | 管理员 JWT | 签发固定 `default / good-review` 一次性票据，返回 `{ticket, url, expires_at, tenant_id, app_id}`；忽略客户端传入的任何租户/App 参数。 |
| `POST /api/platform/console-exchange` | 一次性票据（无需 JWT） | 校验并消费票据（一次性、短期、服务端存储绑定范围），签发 scoped token 并写入 `HttpOnly; SameSite=Lax; Path=/api/platform` Cookie；返回 `{mode:"scoped", tenant_id, app_id, expires_at}`。 |
| `GET /api/platform/console-session` | 管理员 JWT 或 scoped Cookie | 返回当前身份 `{mode:"admin"\|"scoped", tenant_id?, app_id?, expires_at?}`，供平台页刷新后探测 scoped Cookie。 |
| `POST /api/platform/sessions/:id/dsh-ticket` | 管理员 JWT 或 scoped Cookie | 管理员全局可用；scoped 仅限归属 `default / good-review` 的会话，否则 404。 |
| `POST /api/platform/sessions/:id/dsh-exec` | 管理员 JWT 或 scoped Cookie | 同上，执行前校验会话归属。 |
| 其余 `/api/platform/*` | 管理员 JWT | 租户/App/API Key/模板/配额/Webhook/概览/审计/用量/密钥轮换一律拒绝 scoped（403）。 |
| `GET /api/platform/sessions` | 管理员 JWT 或 scoped Cookie | scoped 时服务端强制覆盖 `tenant_id/app_id` 过滤条件，忽略 query。 |
| `GET/DELETE /api/platform/sessions/:id`、`POST /api/platform/runs/:id/cancel` | 管理员 JWT 或 scoped Cookie | scoped 时先校验资源归属（取消 Run 校验其所属会话），不匹配返回 404。 |

### 3.1 凭证格式
- **一次性票据**：32 字节 `crypto/rand` 随机值 base64url 编码；服务端内存 map 保存 `tenant_id/app_id/expires_at`，`Consume` 先删除再校验（防重放），TTL 60 秒，签发时惰性清理过期项。
- **Scoped Token**：`base64url(JSON payload) + "." + base64url(HMAC-SHA256)`，payload 含 `typ="platform-console"`、`aud="platform-console"`、`tenant_id`、`app_id`、`iat`、`exp`。签名密钥由 `JWTSecret` 做 domain separation 派生；校验类型、audience、过期时间和非空 scope。
- Cookie 名：`platform_console_session`；有效期 30 分钟；`HttpOnly`、`SameSite=Lax`、`Path=/api/platform`。
- Scoped Token 不是 JWT，不能被 `ParseJWT`、`/api/*` 主面板 `AuthMiddleware`、`/v1/*` 或 `/harness-ui` 复用；平台页 scoped 模式也不得发送本地管理员 JWT。

## 4. 鉴权与权限矩阵

### 4.1 平台独立鉴权中间件
1. 若请求带 `Authorization: Bearer <token>`：只按管理员 JWT 校验，失败直接 401（不回退 Cookie）。
2. 否则读取 `platform_console_session` Cookie 并校验 scoped token；失败/过期返回 401（过期返回 `CONSOLE_SESSION_EXPIRED` 便于前端提示）。
3. 将身份写入 gin context（`AccessScope{Scoped, TenantID, AppID, ExpiresAt}`，scoped 时设置 `username=console:<tenant>/<app>` 供审计）。

### 4.2 权限矩阵

| 能力 | 管理员 JWT | Scoped Cookie（default / good-review） |
|---|---|---|
| 概览/租户/App/API Key/模板/Webhook/配额/审计/用量/密钥轮换 | 允许 | 拒绝 403 |
| 会话列表 | 全部，可按 query 过滤 | 仅归属 `default/good-review`，query 被服务端覆盖 |
| 会话详情/停止 | 任意会话 | 仅归属会话，否则 404 |
| 取消 Run | 任意 Run | 仅归属会话的 Run，否则 404 |
| 聊天票据 `dsh-ticket` / `dsh-exec` | 任意会话 | 仅归属会话，否则 404 |
| `/harness-ui/<sid>/` | 管理员 JWT / 聊天票据 / 会话 Cookie | 不直接接受 scoped Cookie；需先为 scope 内会话申请聊天票据或已有会话 Cookie |
| 签发 console-ticket | 允许 | 拒绝 403 |

## 5. 数据流

```
主面板(已登录) ──POST /api/platform/console-ticket (Bearer 管理员JWT)──▶ 返回 {
  ticket(一次性, 60s, 服务端绑定 default/good-review),
  url: "/platform-console/?ticket=<ticket>"
}
        │ window.location.href = url
        ▼
/platform-console/?ticket=...
  1. POST /api/platform/console-exchange {ticket}（不带 Authorization）
  2. 服务端消费票据 → 下发 HttpOnly scoped Cookie
  3. history.replaceState 去掉 URL 中 ticket
  4. 进入 scoped 模式：仅显示云 Harness，固定显示 default / good-review
  5. 后续 /api/platform/* fetch 自动携带 Cookie，不附带本地管理员 JWT
  6. Cookie 过期/无效 → 401 CONSOLE_SESSION_EXPIRED → 页面提示从主面板重新进入
```

直接打开 `/platform-console/`（无 ticket、无 scoped 会话标记）走原管理员全局模式：仍通过 localStorage 管理员 JWT 鉴权、显示 9 个标签与登录/Token 输入；该模式行为保持不变。

## 6. 前端改动

### 6.1 主面板 `AppHeader.vue`
- 点击「云 Harness」调用 `POST /api/platform/console-ticket`（携带现有 Bearer JWT）。
- 成功后跳转服务端返回的 `url`，不再拼接 `tenant_id/app_id/tab` 参数；失败时 toast 提示。

### 6.2 平台管理台 `web/server/static/platform/index.html`
- 移除基于 URL `tenant_id/app_id` 的 `scopedMode` 判断与过滤逻辑。
- 票据流程：检测 URL `ticket` → 兑换 → `history.replaceState` 删除 ticket → 进入 scoped 模式；在 `sessionStorage` 记录 scoped 会话标记，刷新时用 `/api/platform/console-session` + Cookie 恢复。
- scoped 模式：
  - 只显示「云 Harness」标签，隐藏管理员 Token/登录控件与全局标签；
  - 固定显示 `default / good-review` 范围，筛选框只读；
  - API 请求只带 Cookie，不带 `Authorization`；
  - 任意请求返回 401 时停止轮询并显示过期提示与「返回主面板」入口。
- 管理员全局模式（直接打开 `/platform-console/`）保持现有 9 标签、JWT 输入/登录流程不变。
- 不将管理员 JWT 存入平台页自身存储；兼容旧 `harness_admin_token` 读取逻辑保留在管理员模式。

## 7. 服务端改动清单

- 新增 `web/server/platform_console_auth.go`：一次性票据存储、scoped token 签发/校验、Cookie 读写、平台鉴权中间件、console 接口 handler。
- 新增 `platform/adminapi/scope.go`：context 身份存取、`RequireAdmin` 中间件、资源归属判断 helper。
- `web/server/platform_admin.go`：新增 `registerPlatformAPIRoutes`（先挂公开 exchange，再挂中间件与 ticket/session），`registerPlatformAdminRoutes` 改为接收 `/api/platform` 分组。
- `web/server/server.go`：从 `/api` 分组移除 `registerPlatformAdminRoutes`，改在 engine 上挂 `registerPlatformAPIRoutes`。
- `platform/adminapi/adminapi.go`：管理接口统一挂 `RequireAdmin` 子组；会话列表强制 scope 过滤；会话详情/停止/Run 取消做归属校验；路由前缀改为直接使用传入分组。
- `web/server/platform_dsh_ui.go`：`registerAdminRoutes` 直接使用传入分组；`dsh-ticket`/`dsh-exec` 校验会话归属。
- 更新现有测试挂载方式（P5、DSH、E2E）以使用新平台分组鉴权。

## 8. 测试计划

新增/更新 Go 测试覆盖：
1. console-ticket 仅管理员 JWT 可签发；即使请求 body/query 传 `team-x/app-x`，票据与兑换后的 scope 仍固定 `default/good-review`。
2. 票据一次性：第一次兑换成功下发 HttpOnly + SameSite Cookie，第二次兑换 401；篡改票据 401；过期票据 401。
3. scoped Cookie 调列表传入 `tenant_id=team-x&app_id=app-x` 仍只返回 `default/good-review` 会话；管理员 JWT 仍可看全部与按条件过滤。
4. 跨 scope 访问详情/停止/取消 Run/聊天票据/Shell 全部 404；scope 内正常 200/成功；已停止会话申请 ticket 仍 409。
5. scoped Cookie 调管理接口（overview/tenants/apps/api-keys/templates/quotas/webhooks/audit/usage/secrets/console-ticket）全部 403。
6. scoped Cookie 不能当作管理员 JWT 访问 `/api/status`（主面板）和 `/v1/info`；管理员 JWT 仍全局可用。
7. 平台页静态资源检查：不含 URL `tenant_id/app_id` 作用域逻辑；主面板 AppHeader 改为调用 `console-ticket` 且跳转链接不带 scope 参数。
8. 现有 P5、DSH UI、租户边界测试全部回归通过。

## 9. 已知边界

- 主面板登录用户拿到的仍是管理员 JWT；本方案只保证从主面板「云 Harness」入口进入后，平台页以 scoped Cookie 隔离并拒绝在 scoped 模式使用管理员 JWT。掌握管理员 JWT 的用户仍可直接调全局接口，这是当前登录模型决定的边界。
- 平台管理台静态页面仍无鉴权可读（不含敏感数据），所有数据接口强制鉴权。
- 票据与 scoped 会话为进程内状态，多实例部署时票据需黏性路由或后续改为共享存储；当前单实例部署满足需求。
