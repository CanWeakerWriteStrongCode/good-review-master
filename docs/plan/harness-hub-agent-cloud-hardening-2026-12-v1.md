# Harness Hub Agent Cloud 标准能力对齐方案（凭据代理 / 工作区解耦 / 生命周期联动）

> 版本：v1（已实施完成） · 日期：2026-12-29
> 目标：对标 Agent Cloud 主流标准架构，为 Harness Hub 落地三项能力：
> 1. **凭据不进沙箱**：采用标准 **出站凭据代理（Egress Credential Proxy / Credential Vault）+ 占位符/头注入 + 出站白名单**，替代明文 API Key 环境变量注入，且凭据机制对模型、git、第三方 API 通用；
> 2. **计算与状态解耦**：沙箱容器作为可随时回收的计算壳，工作区文件与 DSH 会话历史跨容器持久保留；
> 3. **生命周期滑动续期**：沙箱 TTL 与访问令牌 `pst_` 联动，按活跃续期（renew-on-activity）替代写死的存活时长与 24h 令牌。

本方案遵循原则：
- **做标准机制，不做临时省事补丁**；复用底座已内建的标准组件（OpenSandbox Credential Vault），不重复造代理轮子。
- **开发阶段硬切新标准，不保留灰度开关、旧代码兼容分支或回滚兜底逻辑**：旧路径代码直接删除替换，旧台账/测试数据迁移时直接清理；配置只保留正常业务配置，不设“新旧模式切换”开关。

---

## 0. 调研核实的底座事实（已核对源码，作为方案前提）

1. **OpenSandbox SDK（v1.3.1）已原生支持 Credential Vault**
   - 创建沙箱参数 `opensandbox.SandboxCreateOptions.CredentialProxy`（类型 `*opensandbox.CredentialProxyConfig{Enabled: true}`），JSON 字段 `credentialProxy`。
   - 沙箱级方法：`sbx.CreateCredentialVault(ctx, req)`、`sbx.PatchCredentialVault(ctx, req)`、`sbx.GetCredentialVault(ctx)`、`sbx.DeleteCredentialVault(ctx)`（`sdk/sandbox/go` 的 `sandbox_egress.go`）。
   - 凭据读取接口只返回脱敏元数据（`CredentialMetadata`/`CredentialBindingMetadata`），明文永不回显。
   - 凭据定义 `Credential{Name, Source}`：`Source.Type = "inline"`（`Value` 为真实密钥）或 `"exchange"`（指向外部 resolver 端点动态获取，可做 OAuth/STS 换票，本方案预留不强制第一期启用）。
2. **凭据注入与匹配模型**
   - `CredentialBinding{Name, Match: CredentialMatch, Auth: CredentialAuth}`。
   - `CredentialMatch`：`Schemes`（`http`/`https`）、`Hosts`（精确/泛域名）、`Methods`、`Paths`。
     - **源码注意**：`Ports` 字段在 OpenSandbox 中已废弃并被忽略（`types.go` 注释：port 由 `Schemes` 派生，`https`→443，`http`→80）。非标准端口需特殊处理（见 1.6 端口适配）。
   - 两种注入方式：
     - **Auth 绑定直接注入认证头（首选，模型 Key 场景）**：`CredentialAuth{Type: "bearer", Credential: "<凭据名>"}` 或 `CredentialAuth{Type: "apiKey", Name: "Authorization"（或自定义 header）, Credential: "<凭据名>"}`。请求命中 `Match` 时由 sidecar 直接写入/覆盖认证 Header，沙箱里客户端带什么 dummy token 都会被替换。
     - **字面量占位符替换（备选，适用于 URL query / body / 自定义非标准位置）**：`CredentialAuth.Substitutions = [{Credential: "<凭据名>", Placeholder: "<占位串>", In: ["header", "query", "body", "path"]}]`。
3. **Credential Proxy 的服务端硬性前置条件**（`services/validators.py: ensure_credential_proxy_configured`）
   - OpenSandbox server 配置 `[egress].mode` **必须改为 `"dns+nft"`**（我们当前 `~/.sandbox.toml` 是 `"dns"`）。`dns` / `forward` 模式会被服务端 400 拒绝。
   - 创建沙箱请求必须带 `networkPolicy`（非空），且 `networkPolicy.defaultAction` 必须为 **`"deny"`**（`allow` 会被标记可绕过凭据目标限制）。
   - `egress.mode` 不可为 `"forward"`（forward 模式明确拒绝 `networkPolicy` 和 `credentialProxy`）。
4. **MITM CA 证书信任已由 OpenSandbox 自动完成（不需要自研证书体系）**
   - sidecar 把根证书导出到 sidecar 与沙箱共享的卷 `/opt/opensandbox/mitmproxy-ca-cert.pem`。
   - `opensandbox/execd` 的 `bootstrap.sh`（沙箱容器入口包装脚本）自动：
     - 拷贝进 `/usr/local/share/ca-certificates/opensandbox-mitmproxy-ca.crt` 并执行 `update-ca-certificates`（系统级信任）；
     - 生成含完整根证书 + MITM CA 的合并 PEM `/opt/opensandbox/merged-ca-certificates.pem`；
     - 通过 `EXECD_ENVS` 给沙箱内启动的所有进程导出 **`NODE_EXTRA_CA_CERTS`、`REQUESTS_CA_BUNDLE`、`SSL_CERT_FILE`**；
     - 内置 CA 轮换 watcher（CA 换证书时按指纹重新安装）。
   - 我们的镜像基于 `node:24-bookworm-slim` 且 Dockerfile 已装 `ca-certificates`，具备 `update-ca-certificates` 条件。需在 Spike 中实测 DSH（Node 24 undici/fetch）是否自动吃到 `NODE_EXTRA_CA_CERTS`；若个别库不读，在 `harness-entrypoint.sh` 显式补齐导出。
5. **沙箱续期官方接口已存在**
   - SDK `LifecycleClient.RenewExpiration(ctx, sandboxID, expiresAt time.Time)`（封装 `POST /v1/sandboxes/{id}/renew-expiration`，绝对过期时间）与 `SandboxManager.RenewSandbox(ctx, id, duration)`。
   - 服务端续期不受创建时的 `max_sandbox_timeout_seconds` 上限约束。
6. **我们代码里现存的两个待修正逻辑**
   - 桥接层 `channelSandboxAlive`（`app/channel_platform_bridge.go:249`）用 `now - inst.StartedAt >= ttlSeconds` 判断过期——按**沙箱启动至今的总年龄**杀沙箱，而不是按**空闲时间**。如果不改这里，第 2、3 项的外部续期都会被我们自己的桥提前截杀。
   - `pst_` 令牌固定 24h（`platform/backend/sandbox.go` `IssueToken(sessionID, 24*time.Hour)` 与 `app/channel_platform_bridge.go` `mcpToken`），长期续期沙箱后令牌先到期会导致写事件 401、离线队列丢弃。

### 阶段 0 实测结论（2026-12-29 已在 WSL2 Docker 真实环境验证通过）
1. **`dns+nft` + `credentialProxy.enabled=true` + `networkPolicy.defaultAction=deny` 实测可用**：沙箱与 sidecar 正常拉起，非白名单域名在沙箱内 DNS 解析即被拦截（`Could not resolve host`），白名单域名经 sidecar DNS 正常解析并动态加入 nftables 放行集合。
2. **证书与 Node 信任 100% 通过**：`bootstrap.sh` 自动给沙箱进程导出 `NODE_EXTRA_CA_CERTS`、`SSL_CERT_FILE`、`REQUESTS_CA_BUNDLE`。在沙箱内用 `curl` 和 **Node `fetch`（undici，与 DSH 同一网络栈）** 请求 `https://httpbin.org/headers` 均返回 200，且成功收到 Credential Vault 注入的自定义 Header `X-Injected-Secret`。
3. **绑定 Host 必须是 FQDN，不接受 IP**：传 `172.21.48.1` 服务端报错 `credential binding host ... must be an FQDN, not an IP address`。
4. **凭据注入仅限标准端口（源码 `_binding_matches` 硬编码 `canonical_port`）**：`http` 必须端口 `80`、`https` 必须端口 `443`；非标准端口（如 19099）即使通过 `OPENSANDBOX_EGRESS_MITMPROXY_EXTRA_PORTS` 送进了 mitmproxy 也不注入凭据。故正式方案不使用 `EXTRA_PORTS`。
5. **明文 HTTP 注入需显式开关**：默认 `OPENSANDBOX_EGRESS_CREDENTIAL_VAULT_REQUIRE_TLS=true` 时不向 HTTP 注入凭据；显式传 `env["OPENSANDBOX_EGRESS_CREDENTIAL_VAULT_REQUIRE_TLS"]="false"` 后 HTTP 80 注入实测成功（带占位 Authorization 头或不带 Authorization 头均正确注入真值）。服务端 `split_egress_env` 会把这个变量从请求 env 剥离传给 sidecar，不会泄进沙箱容器环境。
6. **`NetworkRule` 规则**：域名目标不能带 `Ports`（服务端报 `NetworkRule ports are not supported for domain targets yet`）；IP 目标支持 `Ports`。
7. **DSH 会话落盘目录已确认**：`/opt/dsh-home/sessions`（配置项 `dshHomePath('sessions')`，sqlite 库在 `<root>/.segments/sessions.sqlite`），与 `/opt/dsh-home/profiles` 平级独立，可精准单独挂载。
8. **模型网关接入规则（按协议与端口区分，硬切标准路径）**：
   - **HTTPS FQDN（如 `https://open.bigmodel.cn/...`，端口 443）**：标准 Credential Vault 绑定注入（`bearer` 或自定义 `apiKey` header，由 `platform.llm_auth_header` 决定），沙箱 env 只放占位 Key。
   - **本地 HTTP 模型网关（如 `http://127.0.0.1:9070/v1`，无真实外部密钥需求）**：沙箱 env 同样只放占位 Key（真 Key 一律不进沙箱）；通过 `NetworkPolicy` IP/域名规则放行该本地网关端口，不做 Vault 绑定。
   - **HTTP 网关需绑定真 Key 的场景**：提供 `platform.sandbox_llm_base_url` 配置沙箱侧标准 FQDN（HTTP 端口 80）入口地址；平台检测到模型 Vault 绑定 scheme 为 `http` 时自动写入 sidecar 参数 `OPENSANDBOX_EGRESS_CREDENTIAL_VAULT_REQUIRE_TLS=false`（仅允许标准 80 端口）。

---

## 1. 方案一（对应 2.1）：标准出站凭据代理（Credential Vault）

### 1.1 标准架构与数据流

```
┌──────────────────────── 沙箱（Container） ────────────────────────┐
│ 环境变量：HARNESS_HUB_LLM_API_KEY = "placeholder-not-a-secret"   │
│           HARNESS_HUB_LLM_API_BASE = "https://<模型网关>/v1"      │
│ DSH / curl / git 正常发请求（不感知真 Key）                        │
└──────────────────────────────┬──────────────────────────────────┘
                               │ 出容器流量
                ┌──────────────▼──────────────────┐
                │ Egress Sidecar（同网络命名空间）  │
                │ 1. nftables + DNS 白名单拦截     │
                │    defaultAction = deny         │
                │ 2. 透明 MITM（仅对 HTTPS 解析）   │
                │ 3. Credential Vault 按 Binding  │
                │    匹配 (scheme,host,path,method)│
                │    注入真实 Authorization 头     │
                └──────────────┬──────────────────┘
                               │ 携带真 Key 的请求（只发往绑定目标）
                        ┌──────▼───────┐
                        │ 模型网关/API │
                        └──────────────┘
```

核心安全属性：
- **沙箱内零真实凭据**：提示词注入诱导 `env`、`cat` 配置文件、子进程读环境，拿到的都只是占位符。
- **凭据绑定精确目标**：真 Key 只会被注入到 `Match` 指定的模型网关 `Hosts`/`Paths`；即使沙箱代码把请求发给白名单内其它地址，没有匹配的 Binding 就不会带真 Key。
- **默认拒绝出站**：`defaultAction: deny` 杜绝把沙箱内其它信息随意 POST 到公网任意服务器（同时收敛 SSRF/数据外泄面）。
- **密钥轮换不重启沙箱**：调 `PatchCredentialVault` 原子替换 inline credential 即可生效。

### 1.2 平台层通用抽象（不做成“只给 LLM 用”）

在平台层 `platform` 下新增通用凭据模型（不依赖具体业务）：

- `platform/sandbox/provider.go` 扩展 `SandboxSpec` 或启动后注入接口：
  - OpenSandbox 远程沙箱固定开启 Credential Vault（不设关闭回退开关）。
  - 新增凭据绑定描述结构（映射 OpenSandbox `Credential` + `CredentialBinding`），支持两种来源：`inline`（值来自平台配置或加密存储）与 `exchange`（外部换票地址，预留）。
- `OpenSandboxProvider` 增强：
  1. `buildCreateOptions`：固定设置 `opts.CredentialProxy = &opensandbox.CredentialProxyConfig{Enabled: true}`，并强制补齐 `NetworkPolicy`（`DefaultAction: "deny"`，若调用方 `EgressAllow` 为空则只允许必要平台回连域名，不开放全网）。
  2. `Start` 之后（沙箱句柄就绪、容器 `Start` 返回前）由 `OpenSandboxProvider` 调用 `sbx.CreateCredentialVault(...)` 写入初始凭据与绑定。**必须在首个 Run 可被领取前完成**：当前渠道任务 `Run` 在 `CreateSession` 成功返回后才 `CreateRun` 入队，插件此时才 claim 并触发模型调用，时序天然安全；Vault 写入失败则直接判定沙箱启动失败并回收（fail-closed，不降级成无凭据裸跑）。
  3. 提供控制面接口供后续轮换：`RotateCredential(ctx, sandboxID, credentialName, newValue)` → 内部走 `PatchCredentialVault`（带 `ExpectedRevision` 乐观锁重试）。
- 环境变量改造（`platform/backend/sandbox.go` `EnvForSession` 与 `app/channel_platform_bridge.go` `channelSessionEnv`）：
  - 删除旧的真实模型 Key 注入代码（`LLMConfig.APIKey` 不再写入沙箱 env）：
  - `HARNESS_HUB_LLM_API_KEY` 统一写固定占位值 `placeholder-not-a-secret`（因为走 Auth 绑定覆盖 `Authorization` 头，客户端带什么都行，保留非空值兼容要求非空 key 的 OpenAI SDK 校验）。
  - `HARNESS_HUB_LLM_API_BASE` 保持指向模型网关地址（由 Credential Vault 绑定该地址的 host/path 注入 `Authorization: Bearer <真实Key>`）。

### 1.3 首批接入的凭据类型（验证通用性）
1. **模型网关 API Key（必做）**：
   - Credential：`model-llm-key`，`Source: {Type: "inline", Value: cfg.LLMConfig.APIKey}`（若来源是密钥引用，后续可平滑迁移到平台加密凭据表）。
   - Binding：`Match` 锁定模型网关的 scheme、hostname 与 API 路径前缀（如 `/v1/`）；`Auth` 用 `bearer`（OpenAI 标准 `Authorization: Bearer`）——若上游是自定义头鉴权，改用 `apiKey` + `Name` 指定 Header 名（可配 `platform.llm_auth_header` 或自动识别）。
2. **Git 仓库代理短期令牌（第二项接入，验证框架通用）**：
   - 现有 git 代理已用短期令牌 URL，可进一步把长期 git 凭据只留在平台侧（现状已满足），将 git 代理的鉴权令牌绑定到 `/gitproxy/` 路径前缀做 Vault 注入，避免长期令牌出现在沙箱 `.git/config` 的 remote URL 里。作为可选项，放在阶段 1 尾期评估，不阻塞模型 Key 落地。

### 1.4 OpenSandbox server 环境配置变更（一次性基础设施配置）
WSL2 `~/.sandbox.toml`（修改前先备份）：
- `[egress]` `mode = "dns+nft"`（原 `"dns"`）；
- 确认 `image = "opensandbox/egress:release-1.3.0"`（本地已有镜像）；
- 重启 `opensandbox-server.service` 并确认 `systemctl is-active` 与 API 正常。
> 注意：`dns+nft` 模式会在 egress sidecar 内启用 nftables 规则强制拦截出站。沙箱与 sidecar 共享 network namespace，必须实测**沙箱回连平台控制面**（`HARNESS_HUB_URL` 指向的 WSL/Windows 宿主地址与端口）和**内嵌 MCP**（`HARNESS_HUB_MCP_URL`）也在放行规则内。现有 `platform/sandbox/opensandbox.go` 的 `buildEgressAllowRules` 已自动放行 `HARNESS_HUB_URL` 主机，需额外确认 **MCP 端口（同 host 不同 port）在 `dns+nft` 模式下不会被误拦**（源码里 `NetworkRule` 需检查端口维度支持）。

### 1.5 出站白名单默认集（`defaultAction: deny` 下必须能正常工作）
- `HARNESS_HUB_URL` 主机（平台 API 回连：claim、events、内部接口）；
- 模型网关主机（`LLMConfig.APIBase` 的 host）；
- `HARNESS_HUB_MCP_URL` 主机（内嵌 MCP 回连）；
- 必要工具域：git 代理路径走平台主机（同上）、包管理（如确需 `apt`/`pip`/`npm` 联网，按配置白名单放行 `registry.npmmirror.com` 等，默认不放行公网全通）。

### 1.6 非标准端口的适配（Spike 必测项）
因为 OpenSandbox `CredentialMatch.Ports` 已废弃（端口由 scheme 推导出 443/80），如果我们模型网关是 `http://172.17.0.1:19070/v1`（非 80 端口 HTTP）或 `https://host:8443`（非 443 HTTPS）：
- **验证 1**：透明代理默认监听端口与 `OPENSANDBOX_EGRESS_MITMPROXY_EXTRA_PORTS`（源码中已有此环境变量常量）能否覆盖自定义端口，且 Binding 是否按实际请求 host（含非默认端口时匹配规则）命中。
- **验证 2（兜底标准做法）**：若 OpenSandbox 对非标准端口支持有缺陷，则在平台侧为模型入口配置标准协议端口映射（例如让模型网关对外暴露 80/443，或配置 `platform.sandbox_llm_base_url` 指向标准端口入口），**而不是退回到自写无标准反代**。

### 1.7 与本地 `local_dsh` 模式的关系
- 本地模式 DSH 跑在宿主 Windows 进程里，不走 OpenSandbox sidecar。本地模式维持现有模型 Key 环境变量（本机进程边界与沙箱隔离边界不同，不在本期混淆改造）。

---

## 2. 方案二：沙箱算力壳与工作区/会话状态解耦

### 2.1 三层分离模型（对标 Vercel Sandbox Identity vs Session 分离）
- **逻辑身份层**：渠道群窗口 `window_key = <channel>:<workspace_id>:<group_id>` 是一个长期存在的**持久工作区身份**；平台 `Session` 是逻辑会话记录，`Run` 是一次任务运行。
- **持久存储层**：工作区文件（代码仓库 `code/`、下载资料 `knowledge/`、agent 产出）和 DSH 会话转录数据落在外部持久目录，跟随**工作区身份**而非单次容器或单次 `session_id`。
- **计算实例层**：OpenSandbox 容器只是当前工作区的临时挂载执行体，可停止、可回收、可重建。

### 2.2 外部工作目录改按稳定 `workspace_key` 分配（替代每次 `session_id` 新目录）
- 现状：`platform/session/service.go` 用 `path.Join(sandboxHostDataRoot, sessionID)` 建宿主目录。平台会话轮换（沙箱 TTL 到期 `StopSession` 后新建）时 `sessionID` 变化 → 挂到新的空目录。
- 改造：
  1. `CreateSessionOptions` 新增可选字段 `WorkspaceKey string`（持久工作区键）；`platform/sandbox/provider.go` `SandboxSpec` 对应传 `WorkspaceHostPath`。
  2. 宿主目录规则：
     - 传了 `WorkspaceKey`：`<sandbox_host_data_root>/<workspaceKey>`；
     - 未传 `WorkspaceKey`（纯 API 创建的普通平台会话）：保持 `path.Join(sandbox_host_data_root, sessionID)`（隔离不变）。
  3. 目录名安全生成（平台层提供 helper `SandboxWorkspaceDirName(key string) string`）：
     - 不能直接拿含冒号/斜杠的 `qq:bot:123` 拼路径；统一做白名单清洗或哈希，如：保留可读前缀 + 哈希后缀 `qq_<sha256(windowKey) 前16位hex>`，或规范化字符集 `^[A-Za-z0-9_-]+$`。保证确定性（同一 `window_key` 永远映射同一目录名）且无路径穿越。
  4. `app/channel_platform_bridge.go` 在 `CreateSessionOptions` 中传 `WorkspaceKey: adapter.WindowKey(in.WorkspaceID, in.GroupID)`。
  5. **并发安全保护（最关键）**：共享同一外部目录的新沙箱启动前，**必须确认旧沙箱容器已经销毁/非 running**，防止两个挂载同一宿主目录的容器同时写 `.git` 或互相覆盖文件：
     - 桥接层切新前已调用 `svc.StopSession(ctx, tenant, existing.ID)`，需强化确认：`StopSession` 后检查 `Provider.Status(oldSandboxID)`（OpenSandbox `DeleteSandbox` 会删容器）并轮询至非 running（超时兜底报错，不硬挂共享目录）；
     - 平台层 `CreateSession` 对同一 `WorkspaceKey` 加进程内互斥锁（复用或新增 `workspaceLocks` keyed by workspaceDirName）并在启动前检查 DB 中同 `workspace_key` 是否还有 `status='running'` 的 `platform_sandbox_instances`（台账 `sandbox_id` 仍活着则先清理或拒绝并发挂载）。

### 2.3 DSH 会话历史（transcript）持久化（跨容器 resume）
- **前置实测（实施第一步）**：在现有测试沙箱容器里启动一次 DSH 并产生对话，执行 `find /opt/dsh-home -maxdepth 4` 确认 DSH session 数据的真实落盘子目录（例如 `/opt/dsh-home/sessions` 或按 project 路径编码的子目录），以及会话文件与 `profiles/` 目录的隔离边界。
- **持久化方式**（确认目录后二选一，优先独立卷挂载）：
  - 若 DSH session 集中在一个独立子目录（如 `/opt/dsh-home/sessions`）：通过第二个 `opensandbox.Volume` 把宿主 `<workspaceKey>/.dsh-sessions`（或 `<sandbox_host_data_root>/.dsh/<workspaceKey>`）bind mount 到该子目录。
    - 避免挂在 `<hostWorkspace>` 内部导致模型 `ls` 工作目录看到一堆会话 jsonl（更整洁的做法是放在 `<sandbox_host_data_root>/.dsh-sessions/<workspaceKey>` 独立路径，与工作区文件分离）。
    - **绝不把整个 `/opt/dsh-home` 空目录盖掉**（会遮蔽镜像里装好的 `web` profile 与 `link:/opt/superagent` 软链接）。
  - 若 DSH session 文件与 profile/其它配置混杂难以单独挂：在镜像入口脚本做受控软链接（把目标 sessions 子目录指到外部挂载点），或设置 DSH 支持的 session 存储路径参数（届时根据实测结果确定）。
- 效果：同一群窗口沙箱重建后，插件 `ensureRootSession` 拿到平台 `harness_session_id` 调 `ctx.agents.resume`，能真正找回此前的对话记录，而不只是新起空白会话。

### 2.4 离线 outbox 边界说明
- 离线 `outbox` 文件仍留在容器本地 `/tmp`（不跨容器持久化）。
- 原因：outbox 里积压的请求体携带创建时的 `session_id` 与 `run_id`，跨会话重放到新沙箱时旧 `pst_` 令牌与新 session 绑定不匹配，会被 401 拒绝并造成队列头阻塞。容器销毁前尽力 flush 即可。

---

## 3. 方案三：沙箱 TTL 与访问令牌 `pst_` 生命周期滑动续期

### 3.1 语义定义：从“固定年龄”改为“空闲超时（Idle TTL）”
- `sandbox_ttl_seconds` 的含义明确为**无活动空闲存活上限**（对齐 Daytona / OpenSandbox 的 idle timeout 语义），而不是容器启动后的硬寿命。
- 有任务在执行（新 Run 入队、claim 领到 Run、收到执行事件）即视为活跃，应续期；完全闲置超过 `sandbox_ttl_seconds` 才回收。

### 3.2 数据库结构升级（schema v32，旧数据直接清）
- `platform_sandbox_instances` 新增列：`expires_at BIGINT NOT NULL DEFAULT 0`（下次应回收的绝对 Unix 秒时间戳；新创建沙箱一律写入明确时间戳）。
- 给 `platform_sessions` 增加 `workspace_key TEXT NOT NULL DEFAULT ''` 及普通索引（非唯一），记录会话所属持久工作区键（渠道会话为规范化窗口目录键，普通会话为 session_id）。
- 开发阶段迁移时**直接清空 `platform_sandbox_instances` 旧台账数据**（`DELETE FROM platform_sandbox_instances`），代码里只按 `expires_at` 判断过期，**不留 `expires_at == 0` 回退 `StartedAt` 的兼容分支**。
- `state/schema.go` 升级到 `schemaVersion = 32`，补充 v32 迁移单测，并在本机正式库 `good_review` 直接执行迁移。

### 3.3 沙箱 TTL 续期（控制面 → OpenSandbox）
1. 在 `platform/sandbox/provider.go` 定义可选接口：
   `type TTLRenewer interface { Renew(ctx context.Context, id string, ttl time.Duration) error }`
2. `OpenSandboxProvider` 实现 `Renew`：调用内部 `p.lifecycle.RenewExpiration(ctx, id, time.Now().Add(ttl))`（封装好的 SDK 接口）。
3. 续期触发与节流（**防止插件每 1.5s 轮询一次 claim 打爆 server**）：
   - 触发时机：新 `Run` 创建入队、claim 成功领取到 Run、收到桥接执行事件。
   - **节流规则**：控制面记录 `last_renew_at`（内存或落 `expires_at` 反推），仅当 `距上次续期 >= min(ttl/2, 10分钟)` 时才调用 `RenewExpiration` 并更新台账 `expires_at = now + ttl`；高频心跳/普通轮询空跑不触发续期（注意：若容器空闲期间无人 claim 任务但仍算活着——区分“空轮询保活”与“真实活动”：建议**只有真实 Run 活动（领到 Run / 产生执行事件）才续期**；如果希望长任务跑几十分钟不被容器超时杀掉，长任务执行中插件本身在跑 turn，此时 claim 空轮询在首轮结束后才恢复——因此 Run 执行期间或刚收到非终态事件时续期，逻辑即可覆盖长任务）。
   - 兜底：台账更新 `expires_at` 与 OpenSandbox 实际过期时间保持一致；续期 OpenSandbox 失败时记 warn 但不阻断当前 Run，下次重试。

### 3.4 桥接层过期判断改为看 `expires_at`（删除旧 `StartedAt` 判断代码）
- `app/channel_platform_bridge.go` `channelSandboxAlive` 删除 `now - inst.StartedAt >= ttlSeconds` 判断代码：
  - 直接判断 `inst.ExpiresAt > 0 && now < inst.ExpiresAt` 且 `Provider.Status` 为 `running` → 存活；
  - 建沙箱、续期时同步写 `expires_at`。
- 同时保持“复用前确认沙箱台账 active 且容器在跑”的其它检查不变。

### 3.5 `pst_` 令牌生命周期联动与自动刷新下发
- 初始签发：`EnvForSession` 与 `channelSessionEnv` 中 `pst_` 有效期不再拍脑袋固定 24h，而是与沙箱策略对齐，例如 `max(24h, 2*sandbox_ttl_seconds)`（至少覆盖长任务第一轮）。
- **自动续签与下发通道（复用现有 `runs/claim` 轮询，无需额外长连接）**：
  1. `POST /internal/platform/runs/claim` 响应新增可选字段：
     - `session_token`（新签发的 `pst_` 字符串，仅当需要轮换时返回，平时省略）；
     - `token_expires_at`（Unix 秒）。
  2. 控制面 `handleInternalPlatformClaimRun`：校验请求 Bearer token 对应的令牌剩余有效期（解析 `pst_` 内的 exp 声明，`VerifyInternalToken` 已有验证逻辑），若剩余有效期 **< 阈值（如 `min(12h, 2*ttl)` 或剩余不足 1/4）** 且该 session 仍为活跃非 stopped 状态，则签发新 `pst_` 放进响应返回（每次 claim 同一阈值内只发一次新 token，避免并发返回多个）。
  3. 插件侧（`plugins/superagent/index.js`）：
     - `rawGoRequest` 默认 token 来源改为函数 `currentSessionToken()`：优先取**内存最新 token**，其次取环境变量 `HARNESS_HUB_SESSION_TOKEN`。
     - 轮询收到 `data.session_token` 非空时更新内存 token 变量。
     - **进程重启兜底**：收到新 token 时同时原子写入容器内文件 `/tmp/.harness_session_token`（权限 0600），插件启动 `currentSessionToken()` 优先读该缓存文件（文件存在且格式为 `pst_` 时优先于环境变量，因为比容器启动时的 env 更新）。文件只落在沙箱容器本地，不跨容器持久化。

---

## 4. 配置项汇总（`platform` 段，均补详细注释；不设模式回滚开关）

| 配置键 | 类型 / 默认 | 说明 |
|---|---|---|
| `platform.sandbox_host_data_root` | string，本地已配 `/home/xcxia/harness-sandboxes` | 已有：外部工作区根目录；本方案扩展支持渠道会话按 `workspace_key` 复用子目录 |
| `platform.llm_auth_header` | string，默认 `Authorization` | 模型网关注入凭据的 Header 名（`Authorization` 用 `bearer` 注入；其它自定义头名用 `apiKey` 注入） |
| `platform.sandbox_llm_base_url` | string，默认 `""`（派生自 `llm.api_base`） | 可选覆盖沙箱访问模型网关的基地址：当 `llm.api_base` 是回环/IP 地址而用户需要通过 FQDN + 标准端口（80/443）走凭据保险柜时显式指定（如 `https://llm.example.com/v1` 或 `http://llm.172.21.48.1.nip.io/v1`） |

Credential Vault 凭据注入、空闲 TTL 续期对 OpenSandbox 沙箱**固定启用**，不提供关闭回退开关。不新增跨段耦合配置；OpenSandbox server 的 `~/.sandbox.toml` 属于外部底座配置，实施时同步修改并记录到部署文档。

---

## 5. 分阶段实施计划与验收标准

### 阶段 0：底座 Spike 验证（先做，不改业务代码，约半天）
1. 备份并修改 `~/.sandbox.toml`：`[egress] mode = "dns+nft"`，重启 `opensandbox-server`。
2. 用 OpenSandbox SDK 手写最小测试脚本创建开启 `credentialProxy.enabled=true` + `networkPolicy.defaultAction=deny` 的沙箱：
   - 验证沙箱容器正常启动、`bootstrap.sh` 无证书安装报错；
   - 验证沙箱内能连通 `HARNESS_HUB_URL` 和内嵌 MCP（如 DNS/nft 拦截了非标准回连端口，补齐 `NetworkRule` 放行规则）；
   - 用真实 `LLMConfig.APIBase`（含当前端口）配置一个模型 Key Binding，在沙箱内用 `curl` 和 Node `fetch` 请求模型 `/v1/models` 或最小 chat 接口，验证：
     - 沙箱里 env 只有占位符，请求自动带上真 Key 成功返回 200；
     - 非绑定域名请求不会携带该 Key 且被 deny 拦截；
     - 非标准端口（如 `:19070`）Binding 是否命中、CA 是否被 Node 24 信任（若不命中，按 1.6 适配并记录结论）。
3. 实测 DSH session 存储子目录在 `/opt/dsh-home` 下的确切位置（为方案二 2.3 定挂载点）。

**阶段 0 通过标准**：上面 3 项在真实 WSL2 Docker 环境实测通过并留下明确结论；若 `dns+nft` 或端口匹配在当前 OpenSandbox release-1.3.0 有 bug，先在计划中修正选型细节（如固定 egress sidecar 版本）再进入编码。

### 阶段 1：方案一（Credential Vault 通用凭据注入）
- 代码改动：`SandboxSpec`/Provider `buildCreateOptions`（固定 `CredentialProxy` + 强制 `networkPolicy.deny`）、`OpenSandboxProvider` 启动后 `CreateCredentialVault`（失败 fail-closed 回收）、轮换接口 `PatchCredentialVault` 封装、`EnvForSession` 与 `channelSessionEnv` 删除真 Key 注入改固定写占位 Key、新增 `platform.llm_auth_header` 配置与注释。
- 测试：单测覆盖 `buildCreateOptions` 凭据开关与默认 deny 策略；真实沙箱 E2E 验证“env 无真 Key、模型调用成功、密钥轮换 Patch 后不重启沙箱生效”。

### 阶段 2：方案二（工作区与 DSH 会话跨容器持久化）
- 代码改动：`CreateSessionOptions.WorkspaceKey` → 稳定安全目录名映射（`window_key` 哈希/规范化）→ 宿主 `<root>/<workspaceKey>`；渠道桥接传 `WorkspaceKey`；同 `WorkspaceKey` 并发锁与启动前旧沙箱非 running 确认；DSH session 子目录独立 Volume 挂载（按阶段 0 实测路径）+ `harness-entrypoint.sh` 必要软链接；会话台账/元数据记录工作区键。
- 测试：单测目录名确定性与防穿越、并发锁；真实 E2E：同一群先跑任务建目录和 clone/写标记文件 → 手动 `StopSession` 销毁沙箱 → 同群再发新任务触发新建平台 Session 与容器 → 验证挂载的是同一宿主目录、标记文件还在、DSH `resume` 成功续上旧对话。

### 阶段 3：方案三（空闲 TTL 与 `pst_` 令牌滑动续期）
- DB：schema 升级 **v32**（`platform_sandbox_instances.expires_at` + `platform_sessions.workspace_key` 索引），正式库直接执行迁移（无数据丢失）。
- 代码改动：Provider `Renew`（`LifecycleClient.RenewExpiration`）+ 节流续期（Run 创建/领取/执行事件触发）+ 更新 `expires_at`；`channelSandboxAlive` 改看 `expires_at`；`claim` 响应 `session_token`/`token_expires_at` 与阈值判断；插件 `currentSessionToken()` 内存 + `/tmp/.harness_session_token`（0600）读取最新令牌。
- 测试：单测节流窗口、令牌剩余阈值触发签发、桥接 `expires_at` 优先级；E2E 验证连续活跃超过单个 TTL 窗口的沙箱不被回收、长期无活动沙箱按时回收、令牌临期自动换新且后续 `reply`/`claim`/MCP 请求不 401。

---

## 6. 关键风险与开发期硬切约束
1. **`dns+nft` 影响沙箱回连平台/MCP**：阶段 0 提前在真实环境暴露并解决白名单规则；确认通过后直接替换旧网络模式，不保留双网络模式分支。
2. **凭据轮换并发覆盖**：`PatchCredentialVault` 使用 `ExpectedRevision` 乐观并发保护，冲突自动重读 revision 重试。
3. **外部共享目录并发写冲突**：严格控制“先确认旧容器非 running，再挂同目录启动新容器”，平台层加 `WorkspaceKey` 粒度锁。
4. **不留旧兼容包袱**：旧 env 真 Key 注入代码、旧 `StartedAt` 过期判断代码、旧 `pst_` 写死 24h 固定值全部直接删除替换；迁移产生的旧沙箱台账数据直接清空。

## 7. 交付物清单（全部实施完成后）
- 代码 + 单测/E2E 测试 + `schemaVersion=32` 迁移与测试；
- WSL2 OpenSandbox `~/.sandbox.toml`（`dns+nft` + 必要白名单）配置更新与验证；
- `config/config_example.yaml` 和本地 `config.yaml` 新配置项与详细注释；
- `docs/architecture/deployment.md` 凭据代理、工作区持久化、空闲 TTL 续期章节更新；
- 重建沙箱镜像（如需改 `entrypoint.sh` / 插件 `index.js`）并在真实群窗口跑通完整链路。
