#!/usr/bin/env python3
"""OpenSandbox 远程沙箱 LLM 端到端联调验证脚本（纯 Python 标准库，无第三方依赖）。

验证链路：
  Template(entrypoint 指定 harness-entrypoint.sh)
    → POST /v1/sessions（OpenSandbox 起容器，自动注入 HARNESS_HUB_SESSION_* 与 pst_ 令牌）
    → POST /v1/sessions/:id/runs（拉取桥接：沙箱内插件轮询 /internal/platform/runs/claim 领取）
    → 并发读取 SSE /v1/sessions/:id/events，确认 run.started / tool.called / message.delta / run.completed
    → DELETE /v1/sessions/:id 销毁远程沙箱

用法示例（token 需为平台 JWT 或带 templates:write/sessions:write/sessions:read/runs:write 权限的 API Key）：
  HARNESS_BASE_URL=http://127.0.0.1:17091/v1 \
  HARNESS_TOKEN=<jwt或hk_令牌> \
  HARNESS_MODEL_BASE=http://172.17.0.1:19070/v1 \
  HARNESS_MODEL_NAME=qwen3.5-4B \
  HARNESS_MODEL_API_KEY=<模型网关Key> \
  python scripts/verify_opensandbox_harness.py
"""
import argparse
import json
import os
import sys
import time
import urllib.error
import urllib.request


def http_json(method, url, token, body=None, timeout=60):
    data = json.dumps(body, ensure_ascii=False).encode("utf-8") if body is not None else None
    req = urllib.request.Request(
        url,
        data=data,
        method=method,
        headers={
            "Authorization": "Bearer " + token,
            "Content-Type": "application/json",
        },
    )
    try:
        with urllib.request.urlopen(req, timeout=timeout) as resp:
            raw = resp.read().decode("utf-8") or "{}"
            return resp.status, json.loads(raw)
    except urllib.error.HTTPError as exc:
        detail = exc.read().decode("utf-8", errors="replace")[:1000]
        raise RuntimeError(f"{method} {url} -> HTTP {exc.code}: {detail}") from exc


def main():
    parser = argparse.ArgumentParser(description="OpenSandbox Harness LLM 端到端验证")
    parser.add_argument("--base-url", default=os.environ.get("HARNESS_BASE_URL", "http://127.0.0.1:17090/v1"))
    parser.add_argument("--token", default=os.environ.get("HARNESS_TOKEN") or os.environ.get("HARNESS_API_KEY", ""))
    parser.add_argument("--image", default=os.environ.get("HARNESS_SANDBOX_IMAGE", "harness-hub/harness-sandbox:latest"))
    parser.add_argument("--model-base", default=os.environ.get("HARNESS_MODEL_BASE", "http://172.17.0.1:19070/v1"))
    parser.add_argument("--model", default=os.environ.get("HARNESS_MODEL_NAME", "qwen3.5-4B"))
    parser.add_argument("--api-key", default=os.environ.get("HARNESS_MODEL_API_KEY", ""))
    parser.add_argument("--context-window", default=os.environ.get("HARNESS_MODEL_CONTEXT_WINDOW", "32768"))
    parser.add_argument("--timeout", type=float, default=360.0, help="Run 最长等待秒数")
    parser.add_argument("--keep", action="store_true", help="验证后保留会话与沙箱（默认自动销毁）")
    args = parser.parse_args()

    if not args.token:
        parser.error("必须通过 --token 或环境变量 HARNESS_TOKEN 提供 JWT / API Key")
    base = args.base_url.rstrip("/")

    tpl_payload = {
        "name": "dsh-llm-sandbox",
        "image": args.image,
        # OpenSandbox 在 entrypoint 为空时会将容器命令设为 tail -f /dev/null，必须显式给出启动脚本。
        "entrypoint": ["/usr/local/bin/harness-entrypoint.sh"],
        "workspace_dir": "/workspace",
        "ttl_seconds": 1800,
        "resources": {"cpu": "2", "memory": "4Gi"},
        "env": {
            "HARNESS_HUB_LLM_API_BASE": args.model_base,
            "HARNESS_HUB_LLM_MODEL": args.model,
            "HARNESS_HUB_LLM_CONTEXT_WINDOW": args.context_window,
            "HARNESS_HUB_LLM_REASONING_EFFORT": os.environ.get("HARNESS_MODEL_REASONING_EFFORT", "off"),
            "HARNESS_HUB_LLM_API_KEY": args.api_key,
            "DSH_PERMISSION_MODE": "danger-full-access",
        },
    }
    st, res = http_json("POST", base + "/templates", args.token, tpl_payload)
    tpl = res["data"]
    print(f"[ok] template {tpl['name']} v{tpl['version']} ({tpl['id']}) image={tpl['image']}", flush=True)

    t0 = time.time()
    session_key = f"verify-opensandbox-{int(t0)}"
    st, res = http_json("POST", base + "/sessions", args.token, {"session_key": session_key, "template_id": tpl["id"]})
    sess = res["data"]
    sid = sess["id"]
    print(f"[ok] session {sid} status={sess.get('status')} sandbox_id={sess.get('sandbox_id')} ({time.time() - t0:.1f}s)", flush=True)
    if sess.get("status") != "ready":
        raise SystemExit(f"session 未进入 ready：{sess}")

    try:
        prompt = (
            "请在目录 /workspace 下创建一个文件 hello.txt，文件内容严格为 harness-ok（不要多余换行或引号）。"
            "可以直接使用 bash 执行命令 echo -n harness-ok > /workspace/hello.txt 。"
            "完成后用一句简短中文回复确认。"
        )
        st, res = http_json(
            "POST",
            f"{base}/sessions/{sid}/runs",
            args.token,
            {"prompt": prompt},
        )
        rid = res["data"]["id"]
        print(f"[ok] run queued: {rid}", flush=True)

        # 读取 SSE（后台线程累积事件类型，主线程轮询 Run 终态）。
        seen_types = []
        done = []

        def read_sse():
            req = urllib.request.Request(
                f"{base}/sessions/{sid}/events?run_id={rid}",
                headers={"Authorization": "Bearer " + args.token, "Accept": "text/event-stream"},
            )
            try:
                with urllib.request.urlopen(req, timeout=args.timeout + 15) as resp:
                    for raw_line in resp:
                        line = raw_line.decode("utf-8", errors="replace").strip()
                        if line.startswith("event:"):
                            ev_type = line.split(":", 1)[1].strip()
                            seen_types.append(ev_type)
                        if "run.completed" in seen_types or "run.failed" in seen_types:
                            return
            except Exception as exc:  # noqa: BLE001 - SSE 超时或会话关闭均只作诊断输出
                done.append(f"sse_end: {exc}")

        import threading

        th = threading.Thread(target=read_sse, daemon=True)
        th.start()

        last_status = ""
        run_row = {}
        while time.time() - t0 < args.timeout:
            _, rres = http_json("GET", f"{base}/runs/{rid}", args.token)
            run_row = rres.get("data", {})
            status = run_row.get("status")
            if status != last_status:
                print(f"     [{time.time() - t0:5.1f}s] run status -> {status}", flush=True)
                last_status = status
            if status in ("completed", "failed", "cancelled"):
                break
            time.sleep(3)

        th.join(timeout=5)
        result_text = run_row.get("result_json") or run_row.get("error")
        print(f"[info] events observed: {seen_types}", flush=True)
        print(f"[info] final run status={run_row.get('status')} result={result_text}", flush=True)
        if run_row.get("status") != "completed":
            raise SystemExit(1)
        if "tool.called" not in seen_types or "message.delta" not in seen_types:
            raise SystemExit("未观察到完整 tool.called / message.delta 事件流")
        print("[PASS] OpenSandbox Harness 远程 LLM 编码 Run 闭环验证通过", flush=True)
    finally:
        if not args.keep:
            st, res = http_json("DELETE", f"{base}/sessions/{sid}", args.token)
            print(f"[ok] session {sid} cleanup status={res.get('data', {}).get('status')}", flush=True)


if __name__ == "__main__":
    sys.exit(main() or 0)
