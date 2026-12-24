#!/usr/bin/env bash
# 在 Linux / WSL2 中从仓库根目录构建 Harness 远程沙箱镜像（Docker runtime，无需 K8s）。
# 用法：
#   bash deploy/opensandbox-harness/build.sh [镜像名:标签]
# 可选构建参数（环境变量覆盖）：
#   NPM_REGISTRY   默认 https://registry.npmmirror.com（可改 https://registry.npmjs.org）
#   DSH_SPEC       默认 @deepseek-ai/dsh@latest
set -euo pipefail

IMAGE="${1:-good-review/harness-sandbox:latest}"
NPM_REGISTRY="${NPM_REGISTRY:-https://registry.npmmirror.com}"
DSH_SPEC="${DSH_SPEC:-@deepseek-ai/dsh@latest}"

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
cd "$ROOT_DIR"

echo "==> building ${IMAGE} (DSH_SPEC=${DSH_SPEC}, NPM_REGISTRY=${NPM_REGISTRY})"
docker build \
  -f deploy/opensandbox-harness/Dockerfile \
  --build-arg "NPM_REGISTRY=${NPM_REGISTRY}" \
  --build-arg "DSH_SPEC=${DSH_SPEC}" \
  -t "${IMAGE}" \
  .

echo "==> built ${IMAGE}"
echo "    模板请显式设置 entrypoint: [\"/usr/local/bin/harness-entrypoint.sh\"]"
echo "    （OpenSandbox 在 entrypoint 为空时会用 tail -f /dev/null 覆盖镜像 CMD）"
