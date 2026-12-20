param(
  [string]$Profile = "web"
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

$SecretPath = Join-Path $Repo "secret.yaml"
$ConfigPath = Join-Path $Repo "config.yaml"

$ApiKey    = Read-YamlScalar $SecretPath "llm_api_key"
$Harness   = Read-YamlScalar $SecretPath "harness_token"
$McpToken  = Read-YamlScalar $SecretPath "mcp_builtin_token"
$WebPort   = Read-YamlScalar $ConfigPath "web_port"
$McpAddr   = Read-YamlScalar $ConfigPath "mcp_listen_addr"
if ([string]::IsNullOrWhiteSpace($WebPort)) { $WebPort = "17090" }
if ([string]::IsNullOrWhiteSpace($McpAddr)) { $McpAddr = "127.0.0.1:19100" }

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

# 2. 插件与 Go 内部接口
$env:GOOD_REVIEW_URL = "http://127.0.0.1:$WebPort"
$env:GOOD_REVIEW_HARNESS_TOKEN = $Harness
$env:GOOD_REVIEW_PLUGIN_PORT = "19300"
$SessionDir = Join-Path $Repo "data\superagent-sessions"
New-Item -ItemType Directory -Force -Path $SessionDir | Out-Null
$env:GOOD_REVIEW_SESSION_CWD = $SessionDir
$env:GOOD_REVIEW_MCP_URL = "http://$McpAddr/mcp"
$env:GOOD_REVIEW_MCP_TOKEN = $McpToken
$OutboxFile = Join-Path $Repo "data\harness\superagent-outbox.json"
New-Item -ItemType Directory -Force -Path (Split-Path -Parent $OutboxFile) | Out-Null
$env:GOOD_REVIEW_OUTBOX_FILE = $OutboxFile
$env:GOOD_REVIEW_PLUGIN_BUILD = $PluginBuild
if ([string]::IsNullOrWhiteSpace($env:GOOD_REVIEW_AGENT_PRESET)) {
  $env:GOOD_REVIEW_AGENT_PRESET = "minimal"
}
# DSH 会话沙箱模式：workspace-write 的 Windows ACL 沙箱需要 SeSecurityPrivilege，
# 未提权进程拉起 DSH 时 pwsh 等执行工具会全部报 SANDBOX_PREPARATION_FAILED，默认关沙箱。
if ([string]::IsNullOrWhiteSpace($env:DSH_PERMISSION_MODE)) {
  $SandboxMode = Read-YamlScalar $ConfigPath "sandbox_mode"
  if ([string]::IsNullOrWhiteSpace($SandboxMode)) { $SandboxMode = "danger-full-access" }
  $env:DSH_PERMISSION_MODE = $SandboxMode
}

# 主程序启动时默认会自动拉起 harness：若插件已在线且指纹就是当前源码则直接复用，
# 避免 19300 端口冲突；在线的是旧版则提示（主程序启动时会自动更新并重启）。
try {
  $probe = Invoke-WebRequest -UseBasicParsing -Uri "http://127.0.0.1:19300/qq/health" -TimeoutSec 1
  if ($probe.StatusCode -eq 200) {
    $online = $probe.Content | ConvertFrom-Json
    if ($online.plugin -eq "superagent" -and $PluginBuild -ne "" -and $online.build -eq $PluginBuild) {
      Write-Host "[start_harness] DeepSeek harness 插件已在线且为最新版本，无需重复启动。" -ForegroundColor Yellow
      exit 0
    }
    Write-Host "[start_harness] 在线插件不是最新版本（在线 build=$($online.build)，当前 build=$PluginBuild）；请重启 DSH，或直接启动主程序由它自动更新。" -ForegroundColor Red
    exit 1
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

Write-Host "[start_harness] 启动 harness ($Profile)：Go=$($env:GOOD_REVIEW_URL) MCP=$($env:GOOD_REVIEW_MCP_URL)" -ForegroundColor Cyan
& npx --yes "@deepseek-ai/dsh@latest" --profile $Profile @args
