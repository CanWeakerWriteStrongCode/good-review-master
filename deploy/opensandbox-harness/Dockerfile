# syntax=docker/dockerfile:1
# 云 Harness 平台远程沙箱镜像：预装 Node 24 + DSH + superagent 插件。
# 构建上下文必须是仓库根目录：
#   docker build -f deploy/opensandbox-harness/Dockerfile -t good-review/harness-sandbox:latest .
#
# OpenSandbox Docker runtime 会用其 bootstrap.sh 覆盖容器 entrypoint、启动 execd 后再运行
# 本镜像 CMD（或 Template/Spec 传入的 entrypoint）。因此 CMD 常驻进程退出即代表沙箱结束。

ARG NODE_IMAGE=node:24-bookworm-slim
FROM ${NODE_IMAGE}

ARG NPM_REGISTRY=https://registry.npmmirror.com
ARG DSH_SPEC=@deepseek-ai/dsh@latest
ARG DSH_PROFILE=web

ENV NPM_CONFIG_REGISTRY=${NPM_REGISTRY} \
    DSH_HOME=/opt/dsh-home \
    DSH_PROFILE=${DSH_PROFILE} \
    HARNESS_WORKSPACE_DIR=/workspace \
    DSH_PERMISSION_MODE=danger-full-access \
    HARNESS_HUB_PLUGIN_PORT=19300 \
    HARNESS_HUB_SESSION_CWD=/workspace \
    HARNESS_HUB_OUTBOX_FILE=/tmp/superagent-outbox.json \
    HARNESS_HUB_AGENT_PRESET=minimal

# git：DSH 插件管理与模型 git 工具链必需；python3 / curl：常见编码任务工具。
RUN apt-get -o Acquire::ForceIPv4=true update \
 && apt-get -o Acquire::ForceIPv4=true install -y --no-install-recommends git curl ca-certificates python3 bash \
 && rm -rf /var/lib/apt/lists/*

# 预装 DSH 本体与 pnpm（DSH 插件管理器通过 pnpm add 安装插件）到全局 PATH，
# 并放行 DSH 原生依赖（spawn-helper / node-pty / koffi）的安装脚本；预热缓存后沙箱冷启动无需再联网拉包。
RUN npm install -g pnpm@10 \
 && npm install -g --allow-scripts=@deepseek-ai/dsh-subprocess-local,koffi,node-pty,protobufjs "${DSH_SPEC}" \
 && pnpm --version \
 && dsh --version

# 预装 superagent 插件到 profile（link: 指向镜像内固定路径）。
# 镜像内 PATH 包含全局 dsh，使用与 harness/plugin.go 一致的 plugin add 命令。
COPY plugins/superagent /opt/superagent
RUN dsh plugin --profile "${DSH_PROFILE}" add link:/opt/superagent \
 && (test -f "/opt/dsh-home/profiles/${DSH_PROFILE}/node_modules/dsh-good-review-superagent/package.json" \
     || (ls -la "/opt/dsh-home/profiles/${DSH_PROFILE}" "/opt/dsh-home/profiles/${DSH_PROFILE}/node_modules" && exit 1))

COPY deploy/opensandbox-harness/entrypoint.sh /usr/local/bin/harness-entrypoint.sh
RUN sed -i 's/\r$//' /usr/local/bin/harness-entrypoint.sh \
 && chmod +x /usr/local/bin/harness-entrypoint.sh \
 && git config --system user.name "Harness Agent" \
 && git config --system user.email "harness@localhost" \
 && git config --system --add safe.directory "*" \
 && mkdir -p /workspace

WORKDIR /workspace
CMD ["/usr/local/bin/harness-entrypoint.sh"]
