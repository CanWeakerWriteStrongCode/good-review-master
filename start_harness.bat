@echo off
rem 手动启动 DeepSeek harness（主程序启动时默认已自动拉起；本脚本用于独立调试）。
rem 会同步本地 LLM API key、确保 superagent 插件已安装，再启动 web profile。
powershell -NoProfile -ExecutionPolicy Bypass -File "%~dp0scripts\start_harness.ps1" %*
