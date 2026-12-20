@echo off
rem Manually restart DeepSeek harness and update the superagent plugin in the profile.
rem Stops the running DSH first, then installs the current plugin source and starts DSH again.
powershell -NoProfile -ExecutionPolicy Bypass -File "%~dp0scripts\start_harness.ps1" -Restart %*
