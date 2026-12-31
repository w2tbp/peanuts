<#
.SYNOPSIS
peanuts 常用任务入口（Windows / PowerShell）。

.DESCRIPTION
子任务：
  build   构建管理台前端（可跳过）+ Go 单二进制到 build/peanuts.exe
  check   校验配置并探测 LLM / QQ 通道连通性
  serve   前台启动服务（可选先跑 check）
  test    go vet + go test + 前端构建（可选 go test -race）
  deploy  deploy/ 下的 docker compose 操作：up | down | logs | ps

.EXAMPLE
  ./scripts/peanuts.ps1 build
  ./scripts/peanuts.ps1 build -SkipWeb -Version 0.1.0
  ./scripts/peanuts.ps1 serve -Check
  ./scripts/peanuts.ps1 deploy logs
#>
[CmdletBinding()]
param(
    [Parameter(Position = 0)]
    [ValidateSet('build', 'check', 'serve', 'test', 'deploy')]
    [string]$Task = 'build',

    [Parameter(Position = 1)]
    [string]$Action = 'up',

    [switch]$SkipWeb,
    [switch]$Check,
    [switch]$Race,
    [string]$Version = 'dev',
    [string]$DataDir = 'data'
)

$ErrorActionPreference = 'Stop'
$Root = Split-Path -Parent $PSScriptRoot
$Bin = Join-Path $Root 'build/peanuts.exe'
if ([System.IO.Path]::IsPathRooted($DataDir)) { $Data = $DataDir } else { $Data = Join-Path $Root $DataDir }
$Config = Join-Path $Data 'config.yaml'
$Example = Join-Path $Root 'configs/config.example.yaml'

function Write-Step([string]$Message) {
    Write-Host "`n==> $Message" -ForegroundColor Cyan
}

function Invoke-Step([string]$Message, [scriptblock]$Body) {
    Write-Step $Message
    & $Body
    if ($LASTEXITCODE -and $LASTEXITCODE -ne 0) {
        throw "$Message 失败（退出码 $LASTEXITCODE）"
    }
}

function Assert-Command([string]$Name) {
    if (-not (Get-Command $Name -ErrorAction SilentlyContinue)) {
        throw "找不到命令 $Name，请先安装并加入 PATH"
    }
}

function Ensure-Config {
    if (-not (Test-Path $Data)) {
        New-Item -ItemType Directory -Path $Data -Force | Out-Null
    }
    if (-not (Test-Path $Config)) {
        Copy-Item $Example $Config
        Write-Host "已从示例生成 $Config（首次启动请按需修改）" -ForegroundColor Yellow
    }
}

function Ensure-Binary {
    if (-not (Test-Path $Bin)) {
        Write-Host "未找到 $Bin，先执行 build" -ForegroundColor Yellow
        Invoke-Build
    }
}

function Use-UserEnvKey {
    if (-not $env:DEEPSEEK_API_KEY) {
        $userValue = [Environment]::GetEnvironmentVariable('DEEPSEEK_API_KEY', 'User')
        if ($userValue) { $env:DEEPSEEK_API_KEY = $userValue }
    }
    if (-not $env:DEEPSEEK_API_KEY) {
        Write-Host '警告：DEEPSEEK_API_KEY 未设置（当前 shell 与用户环境变量都没有）' -ForegroundColor Yellow
    }
}

function Invoke-Build {
    Assert-Command 'go'
    if (-not $SkipWeb) {
        Assert-Command 'npm'
        $web = Join-Path $Root 'web'
        if (-not (Test-Path (Join-Path $web 'node_modules'))) {
            Invoke-Step 'npm install（web）' { Push-Location $web; try { npm install } finally { Pop-Location } }
        }
        Invoke-Step 'npm run build（web/dist）' { Push-Location $web; try { npm run build } finally { Pop-Location } }
    }
    $buildDir = Join-Path $Root 'build'
    if (-not (Test-Path $buildDir)) { New-Item -ItemType Directory -Path $buildDir -Force | Out-Null }
    $env:CGO_ENABLED = '0'
    $ldflags = "-s -w -X main.version=$Version"
    Invoke-Step "go build -> $Bin" {
        Push-Location $Root
        try { & go build -trimpath -ldflags $ldflags -o $Bin ./cmd/peanuts } finally { Pop-Location }
    }
}

switch ($Task) {
    'build' {
        Invoke-Build
    }
    'check' {
        Ensure-Binary
        Ensure-Config
        Use-UserEnvKey
        Invoke-Step 'peanuts check' { & $Bin check --data $Data }
    }
    'serve' {
        Ensure-Binary
        Ensure-Config
        Use-UserEnvKey
        if ($Check) { Invoke-Step 'peanuts check' { & $Bin check --data $Data } }
        Write-Step "peanuts serve（管理台 http://127.0.0.1:8787，token 在 $(Join-Path $Data 'admin.token')）"
        & $Bin serve --data $Data
    }
    'test' {
        Assert-Command 'go'
        Invoke-Step 'go vet ./...' {
            Push-Location $Root; try { & go vet ./... } finally { Pop-Location }
        }
        if ($Race) {
            Invoke-Step 'go test -race ./... -count=1' {
                Push-Location $Root; try { & go test -race ./... -count=1 } finally { Pop-Location }
            }
        }
        else {
            Invoke-Step 'go test ./... -count=1' {
                Push-Location $Root; try { & go test ./... -count=1 } finally { Pop-Location }
            }
        }
        Assert-Command 'npm'
        Invoke-Step 'npm run build（vue-tsc --noEmit && vite build）' {
            Push-Location (Join-Path $Root 'web'); try { npm run build } finally { Pop-Location }
        }
    }
    'deploy' {
        Assert-Command 'docker'
        $deployDir = Join-Path $Root 'deploy'
        $envFile = Join-Path $deployDir 'peanuts.env'
        $composeData = Join-Path $deployDir 'data'
        if (-not (Test-Path $envFile)) {
            Copy-Item (Join-Path $deployDir 'peanuts.env.example') $envFile
            Write-Host "已生成 $envFile，请填入真实密钥后再启动" -ForegroundColor Yellow
        }
        if (-not (Test-Path (Join-Path $composeData 'config.yaml'))) {
            New-Item -ItemType Directory -Path $composeData -Force | Out-Null
            Copy-Item $Example (Join-Path $composeData 'config.yaml')
            Write-Host "已生成 $composeData/config.yaml；容器内请把 server.listen 改为 0.0.0.0:8787" -ForegroundColor Yellow
        }
        Push-Location $deployDir
        try {
            switch ($Action) {
                'up' { Invoke-Step 'docker compose up -d --build' { & docker compose up -d --build } }
                'down' { Invoke-Step 'docker compose down' { & docker compose down } }
                'logs' { Invoke-Step 'docker compose logs -f' { & docker compose logs -f } }
                'ps' { Invoke-Step 'docker compose ps' { & docker compose ps } }
                default { throw "未知 deploy 动作 $Action（可用 up | down | logs | ps）" }
            }
        }
        finally { Pop-Location }
    }
}
