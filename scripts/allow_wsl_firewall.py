#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""放行 WSL2 / Docker 容器访问 Windows 宿主机端口（云 Harness 平台控制面直连）。

用法（普通权限运行即可，脚本会自动弹 UAC 提权）：
    python scripts/allow_wsl_firewall.py
    python scripts/allow_wsl_firewall.py --remove
    python scripts/allow_wsl_firewall.py --check

做了什么：
1. 普通 Windows 防火墙：用系统自带 netsh 添加端口级入站允许规则（来源限定 172.16.0.0/12）。
2. Hyper-V 防火墙：调用 New-NetFirewallHyperVRule 放行 WSL 虚拟机（若系统无该 cmdlet 会跳过并提示）。
3. 自检：从 WSL 里 curl 宿主机网关端口，确认直连是否打通。
"""

from __future__ import annotations

import argparse
import ctypes
import os
import re
import shutil
import subprocess
import sys

RULE_NAME = "good-review-wsl-in"
RULE_DISPLAY = "good-review: allow WSL containers to host"
WSL_VM_CREATOR_ID = "{40E0AC32-46A5-438A-A0B2-2B479E8F2E90}"
DEFAULT_PORTS = "17090,19100,9070"
DEFAULT_REMOTE = "172.16.0.0/12"
DEFAULT_HOST = "172.21.48.1"


def is_admin() -> bool:
    try:
        return bool(ctypes.windll.shell32.IsUserAnAdmin())
    except Exception:
        return False


def elevate() -> None:
    """以管理员身份重新启动自身（弹 UAC）。"""
    if getattr(sys, "frozen", False):
        exe = sys.executable
        args = sys.argv[1:]
    else:
        exe = sys.executable
        args = [os.path.abspath(__file__)] + sys.argv[1:]
    # ShellExecuteW 需要单个参数字符串，按 Windows 规则加引号
    params = " ".join('"%s"' % a if (" " in a or a == "") else a for a in args)
    rc = ctypes.windll.shell32.ShellExecuteW(None, "runas", exe, params, None, 1)
    if rc <= 32:
        print("提权失败（UAC 被取消？）。请右键以管理员身份打开终端后再运行本脚本。")
        sys.exit(1)
    print("已请求管理员权限，请在弹出的窗口中查看结果。")
    sys.exit(0)


def run(cmd: list[str], timeout: int = 60) -> tuple[int, str, str]:
    """执行命令并返回 (returncode, stdout, stderr)，兼容中文 Windows 的 GBK 输出。"""
    try:
        p = subprocess.run(cmd, capture_output=True, timeout=timeout)
    except FileNotFoundError:
        return 127, "", "命令不存在: %s" % cmd[0]
    except PermissionError:
        return 126, "", "无权执行或被执行策略拦截: %s" % cmd[0]
    except OSError as exc:
        return 126, "", "无法执行 %s: %s" % (cmd[0], exc)
    except subprocess.TimeoutExpired:
        return 124, "", "命令执行超时: %s" % " ".join(cmd)

    def dec(b: bytes) -> str:
        for enc in ("utf-8", "gbk", "mbcs"):
            try:
                return b.decode(enc)
            except Exception:
                continue
        return b.decode("utf-8", errors="replace")

    return p.returncode, dec(p.stdout or b""), dec(p.stderr or b"")


def find_powershell() -> str:
    for name in ("powershell.exe", "powershell", "pwsh.exe", "pwsh"):
        path = shutil.which(name)
        if path:
            return path
    return ""


def add_standard_rule(ports: str, remote: str) -> bool:
    """用 netsh 添加普通 Windows 防火墙入站规则（不依赖 PowerShell）。"""
    print("\n[1/2] 添加普通 Windows 防火墙规则（netsh）...")
    run(["netsh", "advfirewall", "firewall", "delete", "rule", "name=%s" % RULE_NAME])
    rc, out, err = run([
        "netsh", "advfirewall", "firewall", "add", "rule",
        "name=%s" % RULE_NAME,
        "dir=in",
        "action=allow",
        "protocol=TCP",
        "localport=%s" % ports,
        "remoteip=%s" % remote,
        "profile=any",
        "enable=yes",
    ])
    if out.strip():
        print(out.strip())
    if err.strip():
        print(err.strip())
    if rc != 0:
        print("✗ netsh 添加规则失败（exit=%d）" % rc)
        return False
    print("✓ 普通防火墙规则已添加：TCP %s，仅允许来源 %s" % (ports, remote))
    return True


def add_hyperv_rule(ports: str) -> bool:
    """调用 PowerShell 添加 Hyper-V 防火墙规则（单行命令，避免多行续行符问题）。"""
    print("\n[2/2] 添加 Hyper-V 防火墙规则...")
    ps = find_powershell()
    if not ps:
        print("⚠ 未找到 PowerShell，跳过 Hyper-V 防火墙规则（普通防火墙规则可能已够用）。")
        return False

    rc, _, _ = run([ps, "-NoProfile", "-Command",
                    "if (Get-Command New-NetFirewallHyperVRule -ErrorAction SilentlyContinue) { exit 0 } else { exit 3 }"])
    if rc != 0:
        print("⚠ 当前系统没有 New-NetFirewallHyperVRule 命令，跳过（普通防火墙规则已添加）。")
        return False

    run([ps, "-NoProfile", "-Command",
         "Remove-NetFirewallHyperVRule -Name '%s' -ErrorAction SilentlyContinue" % RULE_NAME])
    cmd = (
        "New-NetFirewallHyperVRule -Name '%s' -DisplayName '%s' -VMCreatorId '%s' "
        "-Direction Inbound -Action Allow -Protocol TCP -LocalPorts %s -ErrorAction Stop"
        % (RULE_NAME, RULE_DISPLAY, WSL_VM_CREATOR_ID, ports)
    )
    rc, out, err = run([ps, "-NoProfile", "-Command", cmd])
    if out.strip():
        print(out.strip())
    if err.strip():
        print(err.strip())
    if rc != 0:
        print("⚠ Hyper-V 防火墙规则添加失败（exit=%d）。普通防火墙规则已添加，可先自检看是否已通；" % rc)
        print("  若仍不通，请把上面的报错发出来。")
        return False
    print("✓ Hyper-V 防火墙规则已添加（VMCreatorId=%s）" % WSL_VM_CREATOR_ID)
    return True


def remove_rules() -> None:
    print("移除防火墙规则 %s ..." % RULE_NAME)
    rc, out, err = run(["netsh", "advfirewall", "firewall", "delete", "rule", "name=%s" % RULE_NAME])
    if out.strip():
        print(out.strip())
    if err.strip():
        print(err.strip())
    ps = find_powershell()
    if ps:
        rc, out, err = run([ps, "-NoProfile", "-Command",
                            "Remove-NetFirewallHyperVRule -Name '%s' -ErrorAction SilentlyContinue" % RULE_NAME])
        if out.strip():
            print(out.strip())
        if err.strip():
            print(err.strip())
    print("✓ 已移除规则（若原本不存在则忽略）。")


def show_rules(ports: str) -> None:
    print("\n=== 当前规则检查 ===")
    rc, out, err = run(["netsh", "advfirewall", "firewall", "show", "rule", "name=%s" % RULE_NAME])
    if rc == 0 and out.strip():
        print(out.strip())
    else:
        print("未查到普通防火墙规则 %s" % RULE_NAME)

    ps = find_powershell()
    if ps:
        rc, out, err = run([ps, "-NoProfile", "-Command",
                            "Get-NetFirewallHyperVRule -Name '%s' -ErrorAction SilentlyContinue | Format-List Name,DisplayName,Enabled,Direction,Action,LocalPorts" % RULE_NAME])
        if out.strip():
            print("\nHyper-V 防火墙规则：")
            print(out.strip())


def detect_wsl_gateway() -> str:
    """通过 wsl.exe 读取 WSL 默认网关 IP（即 Windows 的 vEthernet (WSL) 地址）。"""
    if not shutil.which("wsl.exe") and not shutil.which("wsl"):
        return ""
    rc, out, _ = run(["wsl.exe", "-e", "sh", "-c", "ip route show default | awk '{print $3}' | head -1"], timeout=15)
    ip = out.strip().splitlines()[0].strip() if out.strip() else ""
    if re.fullmatch(r"\d{1,3}(\.\d{1,3}){3}", ip):
        return ip
    return ""


def verify(host: str, ports: list[str], with_container: bool) -> None:
    print("\n=== 连通性自检 ===")
    if not host:
        host = detect_wsl_gateway() or DEFAULT_HOST
    print("目标网关地址：%s（WSL 内默认网关）" % host)

    if not shutil.which("wsl.exe") and not shutil.which("wsl"):
        print("⚠ 找不到 wsl.exe，跳过自检。可在 WSL 里手动执行：curl http://%s:17090/v1/health" % host)
        return

    for port in ports:
        probe = "http://%s:%s/" % (host, port)
        if port == "17090":
            probe = "http://%s:17090/v1/health" % host
        rc, out, err = run(["wsl.exe", "-e", "sh", "-c",
                            "curl -s -m 4 -o /dev/null -w '%%{http_code}' '%s' || true" % probe], timeout=20)
        if rc in (126, 127):
            print("⚠ 无法调用 wsl.exe（%s），跳过自检。可在 WSL 里手动执行：curl %s" % (err.strip() or "执行失败", probe))
            return
        code = out.strip()
        ok = code not in ("", "000")
        print("%s WSL → %s  HTTP %s" % ("✓" if ok else "✗", probe, code or "超时/失败"))

    if with_container:
        probe = "http://%s:17090/v1/health" % host
        rc, out, err = run(["wsl.exe", "-e", "sh", "-c",
                            "docker run --rm alpine:3.20 wget -q -T 4 -O- '%s' || echo CONTAINER_FAIL" % probe], timeout=60)
        text = (out or err).strip()
        ok = "status" in text or "ok" in text.lower()
        print("%s 容器 → %s  %s" % ("✓" if ok else "✗", probe, text[:160] or "无输出"))


def main() -> None:
    ap = argparse.ArgumentParser(description="放行 WSL2/Docker 容器访问 Windows 宿主机端口（云 Harness 控制面直连）")
    ap.add_argument("--remove", action="store_true", help="移除规则")
    ap.add_argument("--check", action="store_true", help="只查看现有规则与连通性，不修改")
    ap.add_argument("--ports", default=DEFAULT_PORTS, help="TCP 端口列表，默认 %s" % DEFAULT_PORTS)
    ap.add_argument("--remote", default=DEFAULT_REMOTE, help="允许的来源网段，默认 %s" % DEFAULT_REMOTE)
    ap.add_argument("--host", default="", help="自检目标网关 IP（默认自动探测 WSL 网关）")
    ap.add_argument("--container", action="store_true", help="额外起一个临时容器做连通性自检")
    args = ap.parse_args()

    ports = [p.strip() for p in args.ports.split(",") if p.strip()]

    if args.remove:
        if not is_admin():
            elevate()
        remove_rules()
        return

    if args.check:
        show_rules(args.ports)
        verify(args.host, ports, args.container)
        return

    if not is_admin():
        elevate()
        return

    print("管理员权限已确认，开始配置防火墙规则...")
    ok_std = add_standard_rule(args.ports, args.remote)
    add_hyperv_rule(args.ports)
    show_rules(args.ports)
    verify(args.host, ports, args.container)

    print("\n完成。")
    if not ok_std:
        print("⚠ 普通防火墙规则添加失败，请把上面的输出发出来排查。")
        sys.exit(1)
    print("提示：若后续 Windows 重启后 WSL 网关 IP 变了，可用 `wsl -e ip route` 查看新值并更新 config.yaml 的 platform.public_base_url。")


if __name__ == "__main__":
    main()
