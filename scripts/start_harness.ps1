param(
  [string]$Profile = "web",
  [switch]$Restart
)

$ErrorActionPreference = "Stop"
$Repo = Split-Path -Parent $PSScriptRoot
Set-Location $Repo

function Read-YamlScalar([string]$Path, [string]$Key) {
  if (-not (Test-Path $Path)) { return "" }
  foreach ($line in Get-Content -Path $Path -Encoding UTF8) {
    if ($line -match "^\s*$([regex]::Escape($Key))\s*:\s*(.*)$") {
      $v = $Matches[1].Trim()
      if ($v.Length -ge 2 -and (($v.StartsWith('"') -and $v.EndsWith('"')) -or ($v.StartsWith("'") -and $v.EndsWith("'")))) {
        $v = $v.Substring(1, $v.Length - 2)
      }
      return $v
    }
  }
  return ""
}

function Read-YamlSandboxMode([string]$Path) {
  if (-not (Test-Path $Path)) { return "" }
  $targetKey = "linux"
  if ($env:OS -eq "Windows_NT") { $targetKey = "windows" }
  $inSection = $false
  $sectionIndent = 0
  foreach ($line in Get-Content -Path $Path -Encoding UTF8) {
    if ($line -match '^\s*(#.*)?$') { continue }
    if (-not $inSection) {
      if ($line -match '^\s*sandbox_mode\s*:\s*(.*)$') {
        $v = $Matches[1].Trim()
        if ($v -ne "") {
          if ($v.Length -ge 2 -and (($v.StartsWith('"') -and $v.EndsWith('"')) -or ($v.StartsWith("'") -and $v.EndsWith("'")))) {
            $v = $v.Substring(1, $v.Length - 2)
          }
          return $v
        }
        $inSection = $true
        $sectionIndent = ($line -replace '\S.*$', '').Length
      }
      continue
    }
    $indent = ($line -replace '\S.*$', '').Length
    if ($indent -le $sectionIndent) { break }
    if ($line -match "^\s*$([regex]::Escape($targetKey))\s*:\s*(.*)$") {
      $v = $Matches[1].Trim()
      if ($v.Length -ge 2 -and (($v.StartsWith('"') -and $v.EndsWith('"')) -or ($v.StartsWith("'") -and $v.EndsWith("'")))) {
        $v = $v.Substring(1, $v.Length - 2)
      }
      return $v
    }
  }
  return ""
}

$SecretPath = Join-Path $Repo "secret.yaml"
$ConfigPath = Join-Path $Repo "config.yaml"

$ApiKey    = Read-YamlScalar $SecretPath "llm_api_key"
$Harness   = Read-YamlScalar $SecretPath "harness_token"
$McpToken  = Read-YamlScalar $SecretPath "mcp_builtin_token"
$WebPort   = Read-YamlScalar $ConfigPath "web_port"
$McpAddr   = Read-YamlScalar $ConfigPath "mcp_listen_addr"
$PluginURL = Read-YamlScalar $ConfigPath "plugin_url"
if ([string]::IsNullOrWhiteSpace($WebPort)) { $WebPort = "17090" }
if ([string]::IsNullOrWhiteSpace($McpAddr)) { $McpAddr = "127.0.0.1:19100" }
if ([string]::IsNullOrWhiteSpace($PluginURL)) { $PluginURL = "http://127.0.0.1:19300" }
$PluginURL = $PluginURL.TrimEnd("/")
$PluginPort = 19300
try {
  $PluginUri = [Uri]$PluginURL
  if ($PluginUri.Port -gt 0) { $PluginPort = $PluginUri.Port }
} catch {}
$HealthURL = "$PluginURL/channel/health"
$ShutdownURL = "$PluginURL/channel/shutdown"

if ([string]::IsNullOrWhiteSpace($Harness)) {
  $Harness = [guid]::NewGuid().ToString("N")
  Add-Content -Path $SecretPath -Value "harness_token: `"$Harness`"" -Encoding UTF8
  Write-Host "[start_harness] 已在 secret.yaml 生成 harness_token" -ForegroundColor Yellow
}

$PluginDir = Join-Path $Repo "plugins\superagent"

# 插件内容指纹：与 Go 侧 plugins.FingerprintDir 算法一致（文件按相对路径排序，路径+0+内容+0 做 SHA-256，取前 16 位 hex）。
function Get-PluginFingerprint([string]$Dir) {
  $base = $Dir.TrimEnd('\', '/')
  $files = Get-ChildItem -Path $base -File -Recurse | Sort-Object { $_.FullName.Substring($base.Length + 1).Replace('\', '/') }
  $sha = [System.Security.Cryptography.SHA256]::Create()
  $ms = New-Object System.IO.MemoryStream
  try {
    foreach ($f in $files) {
      $rel = $f.FullName.Substring($base.Length + 1).Replace('\', '/')
      $relBytes = [System.Text.Encoding]::UTF8.GetBytes($rel)
      $content = [System.IO.File]::ReadAllBytes($f.FullName)
      $ms.Write($relBytes, 0, $relBytes.Length)
      $ms.WriteByte(0)
      $ms.Write($content, 0, $content.Length)
      $ms.WriteByte(0)
    }
    $hash = $sha.ComputeHash($ms.ToArray())
  } finally {
    $ms.Dispose()
    $sha.Dispose()
  }
  $hex = -join ($hash | ForEach-Object { $_.ToString("x2") })
  return $hex.Substring(0, 16)
}

$PluginBuild = ""
if (Test-Path $PluginDir) { $PluginBuild = Get-PluginFingerprint $PluginDir }

# 1. 同步本地 LLM API key：当前 web profile 的模型路由用 XCX1_API_KEY，
#    与项目 config.yaml 的 llm.api_base/model_name 指向同一个网关。
$env:XCX1_API_KEY = $ApiKey
$env:DEEPSEEK_API_KEY = $ApiKey

# 2. 插件与平台控制面（统一 HARNESS_HUB_ 前缀）
$env:HARNESS_HUB_URL = "http://127.0.0.1:$WebPort"
$env:HARNESS_HUB_INTERNAL_TOKEN = $Harness
$env:HARNESS_HUB_PLUGIN_PORT = "$PluginPort"
$SessionDir = Read-YamlScalar $ConfigPath "workspace_root"
if ([string]::IsNullOrWhiteSpace($SessionDir)) { $SessionDir = "data\superagent-sessions" }
if (-not [System.IO.Path]::IsPathRooted($SessionDir)) { $SessionDir = Join-Path $Repo $SessionDir }
$SessionDir = [System.IO.Path]::GetFullPath($SessionDir)
New-Item -ItemType Directory -Force -Path $SessionDir | Out-Null
$env:HARNESS_HUB_SESSION_CWD = $SessionDir
$env:HARNESS_HUB_MCP_URL = "http://$McpAddr/mcp"
$env:HARNESS_HUB_MCP_TOKEN = $McpToken
$OutboxFile = Join-Path $Repo "data\harness\superagent-outbox.json"
New-Item -ItemType Directory -Force -Path (Split-Path -Parent $OutboxFile) | Out-Null
$env:HARNESS_HUB_OUTBOX_FILE = $OutboxFile
$env:HARNESS_HUB_PLUGIN_BUILD = $PluginBuild
if ([string]::IsNullOrWhiteSpace($env:HARNESS_HUB_AGENT_PRESET)) {
  $env:HARNESS_HUB_AGENT_PRESET = "minimal"
}
# DSH 会话沙箱模式：按平台配置（sandbox_mode.windows / sandbox_mode.linux，兼容旧单值）；
# Linux 等非 Windows 默认 workspace-write，Windows 默认 danger-full-access（避免 ACL 权限前提）。
if ([string]::IsNullOrWhiteSpace($env:DSH_PERMISSION_MODE)) {
  $SandboxMode = Read-YamlSandboxMode $ConfigPath
  if ([string]::IsNullOrWhiteSpace($SandboxMode)) {
    if ($env:OS -eq "Windows_NT") { $SandboxMode = "danger-full-access" } else { $SandboxMode = "workspace-write" }
  }
  $env:DSH_PERMISSION_MODE = $SandboxMode
}

function Test-HarnessOnline {
  try {
    $probe = Invoke-WebRequest -UseBasicParsing -Uri $HealthURL -TimeoutSec 1
    return ($probe.StatusCode -eq 200)
  } catch {
    return $false
  }
}

function Wait-HarnessOffline([int]$TimeoutSec = 10) {
  $deadline = (Get-Date).AddSeconds($TimeoutSec)
  while ((Get-Date) -lt $deadline) {
    if (-not (Test-HarnessOnline)) { return $true }
    Start-Sleep -Milliseconds 200
  }
  return (-not (Test-HarnessOnline))
}

# 手动重启：先停掉在线 DSH（优先 /channel/shutdown，超时则按监听端口结束进程树），
# 然后继续走更新 profile 插件 + 拉起的流程。
function Stop-RunningHarness {
  if (-not (Test-HarnessOnline)) {
    Write-Host "[start_harness] 当前没有在线的 DeepSeek harness，直接启动。" -ForegroundColor Yellow
    return
  }
  Write-Host "[start_harness] 请求当前 DeepSeek harness 退出 ..." -ForegroundColor Cyan
  try {
    $headers = @{}
    if (-not [string]::IsNullOrWhiteSpace($Harness)) { $headers["Authorization"] = "Bearer $Harness" }
    Invoke-WebRequest -UseBasicParsing -Uri $ShutdownURL -Method Post -Headers $headers -TimeoutSec 3 | Out-Null
  } catch {
    Write-Host "[start_harness] /channel/shutdown 调用失败：$($_.Exception.Message)" -ForegroundColor Yellow
  }
  if (Wait-HarnessOffline 10) { return }

  Write-Host "[start_harness] 插件未在 10 秒内退出，按端口 $PluginPort 结束进程树 ..." -ForegroundColor Yellow
  $killed = $false
  if ($env:OS -eq "Windows_NT") {
    $pids = @()
    $lines = & netstat -ano -p tcp 2>$null
    foreach ($line in $lines) {
      $fields = ($line.Trim() -split '\s+')
      if ($fields.Length -ge 5 -and $fields[0] -eq "TCP" -and $fields[3] -eq "LISTENING" -and $fields[1].EndsWith(":$PluginPort")) {
        if ($fields[4] -ne "0" -and ($pids -notcontains $fields[4])) { $pids += $fields[4] }
      }
    }
    foreach ($procId in $pids) {
      & taskkill /PID $procId /T /F | Out-Null
      $killed = $true
    }
  } else {
    $pids = & lsof -t -iTCP:$PluginPort -sTCP:LISTEN 2>$null
    foreach ($procId in $pids) {
      if (-not [string]::IsNullOrWhiteSpace($procId)) {
        & kill -9 $procId 2>$null | Out-Null
        $killed = $true
      }
    }
  }
  if (-not $killed) { throw "未找到监听端口 $PluginPort 的旧 DSH 进程，无法完成重启" }
  if (-not (Wait-HarnessOffline 10)) { throw "旧 DSH 进程仍未退出，无法完成重启" }
}

if ($Restart) {
  Stop-RunningHarness
}

# 主程序启动时默认会自动拉起 harness：若已在线则直接复用，不会比较插件指纹或自动重启。
# 需要更新插件时手动运行 restart_harness.bat（等价于本脚本 -Restart）。
try {
  $probe = Invoke-WebRequest -UseBasicParsing -Uri $HealthURL -TimeoutSec 1
  if ($probe.StatusCode -eq 200) {
    $online = $probe.Content | ConvertFrom-Json
    if ($online.plugin -eq "superagent" -and $PluginBuild -ne "" -and $online.build -eq $PluginBuild) {
      Write-Host "[start_harness] DeepSeek harness 已在线且插件为当前版本，无需重复启动。" -ForegroundColor Yellow
      exit 0
    }
    Write-Host "[start_harness] DeepSeek harness 已在线（插件 build=$($online.build)，当前源码 build=$PluginBuild）；不会自动重启，需要更新插件请运行 restart_harness.bat。" -ForegroundColor Yellow
    exit 0
  }
} catch {}

$ProfileDir = Join-Path $env:USERPROFILE ".dsh\profiles\$Profile"
$ProfilePkg = Join-Path $ProfileDir "package.json"

# 3. 启动 harness 前，如果插件还没装进 profile 或安装内容不是当前源码，先安装/更新（link checkout）。
$Installed = $false
if ((Test-Path $ProfilePkg) -and (Test-Path (Join-Path $ProfileDir "node_modules\dsh-good-review-superagent"))) {
  $installedBuild = Get-PluginFingerprint (Join-Path $ProfileDir "node_modules\dsh-good-review-superagent")
  if ($PluginBuild -ne "" -and $installedBuild -eq $PluginBuild) { $Installed = $true }
}
if (-not $Installed) {
  if (Test-Path $ProfilePkg) {
    $pkgText = Get-Content -Path $ProfilePkg -Raw -Encoding UTF8
    foreach ($oldName in @("dsh-good-review-superagent", "dsh-superagent", "dsh-qq-superagent")) {
      if ($pkgText -match ('"' + [regex]::Escape($oldName) + '"')) {
        Write-Host "[start_harness] profile 中的插件 $oldName 不是最新版本，先卸载旧版本 ..." -ForegroundColor Cyan
        & npx --yes "@deepseek-ai/dsh@latest" plugin --profile $Profile remove $oldName | Out-Null
      }
    }
  }
  Write-Host "[start_harness] 安装插件 $PluginDir 到 profile $Profile ..." -ForegroundColor Cyan
  & npx --yes "@deepseek-ai/dsh@latest" plugin --profile $Profile add $PluginDir
  if ($LASTEXITCODE -ne 0) { throw "dsh plugin add 失败，退出码 $LASTEXITCODE" }
}

Write-Host "[start_harness] 启动 harness ($Profile)：Hub=$($env:HARNESS_HUB_URL) MCP=$($env:HARNESS_HUB_MCP_URL)" -ForegroundColor Cyan
& npx --yes "@deepseek-ai/dsh@latest" --profile $Profile @args
