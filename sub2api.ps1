<#
.SYNOPSIS
    Sub2API 一键启动/停止脚本（含 PostgreSQL + Redis 中间件）

.DESCRIPTION
    子命令:
      start   - 启动中间件容器 + sub2api 后端
      stop    - 停止 sub2api 后端 + 中间件容器
      restart - 先 stop 再 start
      status  - 查看各组件运行状态
      rebuild - 构建前端(pnpm) + 后端(go, -tags embed) 后重启（开发调试用）

.EXAMPLE
    .\sub2api.ps1 start
    .\sub2api.ps1 stop
    .\sub2api.ps1 status
    .\sub2api.ps1 rebuild                # 全量重建（前端 + 后端）并重启
    .\sub2api.ps1 rebuild -SkipFrontend  # 仅重编后端（后端改动时更快）
#>

param(
    [Parameter(Position = 0)]
    [ValidateSet("start", "stop", "restart", "status", "rebuild")]
    [string]$Action = "start",

    # 仅 rebuild 使用：跳过前端构建，只编译后端（后端改动时更快）
    [switch]$SkipFrontend
)

$ErrorActionPreference = "Stop"

# ─── 配置 ───────────────────────────────────────────────────────────────────────
$ProjectDir    = $PSScriptRoot
$BinaryPath    = Join-Path $ProjectDir "backend\sub2api.exe"
$ConfigPath    = Join-Path $ProjectDir "config.yaml"
$PidFile       = Join-Path $ProjectDir ".sub2api.pid"
$LogFile       = Join-Path $ProjectDir "sub2api.log"

# Docker 容器配置
$PgContainer   = "sub2api-postgres"
$PgImage       = "postgres:16"
$PgPort        = "15433"
$PgVolume      = "sub2api-pgdata"
$PgPassword    = "sub2api"
$PgDatabase    = "sub2api"

$RedisContainer = "sub2api-redis"
$RedisImage     = "redis:7-alpine"
$RedisPort      = "16380"
$RedisVolume    = "sub2api-redisdata"

# ─── 辅助函数 ───────────────────────────────────────────────────────────────────

function Write-Info  { param($msg) Write-Host "[INFO] " -NoNewline -ForegroundColor Cyan; Write-Host $msg }
function Write-Ok    { param($msg) Write-Host "[OK]   " -NoNewline -ForegroundColor Green; Write-Host $msg }
function Write-Warn  { param($msg) Write-Host "[WARN] " -NoNewline -ForegroundColor Yellow; Write-Host $msg }
function Write-Err   { param($msg) Write-Host "[ERR]  " -NoNewline -ForegroundColor Red; Write-Host $msg }

function Test-ContainerRunning {
    param([string]$Name)
    $state = docker inspect -f '{{.State.Running}}' $Name 2>$null
    return $state -eq "true"
}

function Test-ContainerExists {
    param([string]$Name)
    $id = docker inspect -f '{{.ID}}' $Name 2>$null
    return -not [string]::IsNullOrEmpty($id)
}

function Get-Sub2ApiPid {
    if (Test-Path $PidFile) {
        $savedPid = Get-Content $PidFile -ErrorAction SilentlyContinue
        if ($savedPid -and (Get-Process -Id $savedPid -ErrorAction SilentlyContinue)) {
            return [int]$savedPid
        }
    }
    # 回退：按进程名查找
    $proc = Get-Process -Name "sub2api" -ErrorAction SilentlyContinue | Select-Object -First 1
    if ($proc) { return $proc.Id }
    return $null
}

# ─── 启动 ───────────────────────────────────────────────────────────────────────

function Start-Middleware {
    Write-Info "正在启动中间件..."

    # PostgreSQL
    if (Test-ContainerRunning $PgContainer) {
        Write-Ok "PostgreSQL 已在运行 (端口 $PgPort)"
    } else {
        if (Test-ContainerExists $PgContainer) {
            docker start $PgContainer | Out-Null
        } else {
            Write-Info "创建 PostgreSQL 容器..."
            docker run -d `
                --name $PgContainer `
                -e POSTGRES_PASSWORD=$PgPassword `
                -e POSTGRES_DB=$PgDatabase `
                -p "127.0.0.1:${PgPort}:5432" `
                -v "${PgVolume}:/var/lib/postgresql/data" `
                --restart unless-stopped `
                $PgImage | Out-Null
        }
        Write-Ok "PostgreSQL 已启动 (端口 $PgPort)"
    }

    # Redis
    if (Test-ContainerRunning $RedisContainer) {
        Write-Ok "Redis 已在运行 (端口 $RedisPort)"
    } else {
        if (Test-ContainerExists $RedisContainer) {
            docker start $RedisContainer | Out-Null
        } else {
            Write-Info "创建 Redis 容器..."
            docker run -d `
                --name $RedisContainer `
                -p "127.0.0.1:${RedisPort}:6379" `
                -v "${RedisVolume}:/data" `
                --restart unless-stopped `
                $RedisImage | Out-Null
        }
        Write-Ok "Redis 已启动 (端口 $RedisPort)"
    }

    # 等待 PostgreSQL 就绪
    Write-Info "等待 PostgreSQL 就绪..."
    $ready = $false
    for ($i = 0; $i -lt 30; $i++) {
        $result = docker exec $PgContainer pg_isready -U postgres 2>$null
        if ($LASTEXITCODE -eq 0) { $ready = $true; break }
        Start-Sleep -Milliseconds 500
    }
    if (-not $ready) {
        Write-Err "PostgreSQL 未在 15 秒内就绪，请检查容器日志: docker logs $PgContainer"
        return $false
    }
    Write-Ok "中间件就绪"
    return $true
}

function Start-Sub2Api {
    if (-not (Test-Path $BinaryPath)) {
        Write-Err "未找到可执行文件: $BinaryPath"
        Write-Err "请先执行构建: cd backend && go build -tags embed -o sub2api.exe ./cmd/server"
        return
    }

    $existingPid = Get-Sub2ApiPid
    if ($existingPid) {
        Write-Warn "sub2api 已在运行 (PID: $existingPid)"
        return
    }

    Write-Info "启动 sub2api..."
    # 设置 DATA_DIR 确保配置/锁文件读取路径一致（子进程自动继承）
    $env:DATA_DIR = $ProjectDir
    $proc = Start-Process -FilePath $BinaryPath `
        -WorkingDirectory $ProjectDir `
        -RedirectStandardOutput $LogFile `
        -RedirectStandardError (Join-Path $ProjectDir "sub2api-error.log") `
        -PassThru -WindowStyle Hidden

    $proc.Id | Set-Content $PidFile
    Start-Sleep -Seconds 3

    if (Get-Process -Id $proc.Id -ErrorAction SilentlyContinue) {
        Write-Ok "sub2api 已启动 (PID: $($proc.Id), 日志: sub2api.log)"
    } else {
        Write-Err "sub2api 启动失败，请查看日志:"
        Write-Err "  sub2api.log / sub2api-error.log"
    }
}

# ─── 停止 ───────────────────────────────────────────────────────────────────────

function Stop-Sub2Api {
    $procId = Get-Sub2ApiPid
    if ($procId) {
        Write-Info "停止 sub2api (PID: $procId)..."
        Stop-Process -Id $procId -Force -ErrorAction SilentlyContinue
        Start-Sleep -Milliseconds 500
        Write-Ok "sub2api 已停止"
    } else {
        Write-Info "sub2api 未在运行"
    }
    if (Test-Path $PidFile) { Remove-Item $PidFile -Force }
}

function Stop-Middleware {
    Write-Info "停止中间件容器..."

    if (Test-ContainerRunning $RedisContainer) {
        docker stop $RedisContainer | Out-Null
        Write-Ok "Redis 已停止"
    } else {
        Write-Info "Redis 未在运行"
    }

    if (Test-ContainerRunning $PgContainer) {
        docker stop $PgContainer | Out-Null
        Write-Ok "PostgreSQL 已停止"
    } else {
        Write-Info "PostgreSQL 未在运行"
    }
}

# ─── 重新构建（开发调试） ───────────────────────────────────────────────────────

function Invoke-Rebuild {
    param([switch]$SkipFrontend)

    # 原生命令(pnpm/go)非零退出码不抛异常，统一用 $LASTEXITCODE 判断
    $PSNativeCommandUseErrorActionPreference = $false

    $FrontendDir = Join-Path $ProjectDir "frontend"
    $BackendDir  = Join-Path $ProjectDir "backend"
    $NewBinary   = Join-Path $BackendDir "sub2api.new.exe"

    # 1. 前端（vite 产物会被 -tags embed 打进后端二进制）
    if ($SkipFrontend) {
        Write-Warn "跳过前端构建 (-SkipFrontend)"
    } elseif (-not (Get-Command pnpm -ErrorAction SilentlyContinue)) {
        Write-Err "未找到 pnpm；请先安装，或加 -SkipFrontend 仅编译后端"
        return
    } else {
        Write-Info "构建前端 (pnpm build)..."
        Push-Location $FrontendDir
        try { pnpm build } finally { Pop-Location }
        if ($LASTEXITCODE -ne 0) { Write-Err "前端构建失败 (exit=$LASTEXITCODE)"; return }
        Write-Ok "前端构建完成"
    }

    # 2. 后端（先编译到临时文件，编译失败也不会让在跑的服务下线）
    if (-not (Get-Command go -ErrorAction SilentlyContinue)) {
        Write-Err "未找到 go 工具链"
        return
    }
    Write-Info "编译后端 (go build -tags embed)..."
    Push-Location $BackendDir
    try { go build -tags embed -o sub2api.new.exe ./cmd/server } finally { Pop-Location }
    if ($LASTEXITCODE -ne 0) {
        Write-Err "后端编译失败 (exit=$LASTEXITCODE)"
        if (Test-Path $NewBinary) { Remove-Item $NewBinary -Force -ErrorAction SilentlyContinue }
        return
    }
    Write-Ok "后端编译完成"

    # 3. 停止旧进程 → 替换二进制 → 重新启动
    Stop-Sub2Api
    $swapped = $false
    for ($i = 0; $i -lt 10; $i++) {
        try { Move-Item -Force $NewBinary $BinaryPath -ErrorAction Stop; $swapped = $true; break }
        catch { Start-Sleep -Milliseconds 500 }
    }
    if (-not $swapped) {
        Write-Err "替换二进制失败：旧进程可能仍占用 $BinaryPath（请手动停止后重试）"
        return
    }
    Write-Ok "已更新二进制 ($BinaryPath)"

    $ok = Start-Middleware
    if ($ok) { Start-Sub2Api }
}

# ─── 状态 ───────────────────────────────────────────────────────────────────────

function Show-Status {
    Write-Host ""
    Write-Host "═══ Sub2API 组件状态 ═══" -ForegroundColor White
    Write-Host ""

    # PostgreSQL
    if (Test-ContainerRunning $PgContainer) {
        Write-Ok "PostgreSQL   运行中  127.0.0.1:$PgPort"
    } else {
        Write-Err "PostgreSQL   已停止"
    }

    # Redis
    if (Test-ContainerRunning $RedisContainer) {
        Write-Ok "Redis        运行中  127.0.0.1:$RedisPort"
    } else {
        Write-Err "Redis        已停止"
    }

    # sub2api
    $procId = Get-Sub2ApiPid
    if ($procId) {
        Write-Ok "sub2api      运行中  PID: $procId"
    } else {
        Write-Err "sub2api      已停止"
    }

    Write-Host ""
}

# ─── 主逻辑 ─────────────────────────────────────────────────────────────────────

switch ($Action) {
    "start" {
        Write-Host ""
        Write-Host "═══ 启动 Sub2API ═══" -ForegroundColor White
        Write-Host ""
        $ok = Start-Middleware
        if ($ok) { Start-Sub2Api }
        Write-Host ""
    }
    "stop" {
        Write-Host ""
        Write-Host "═══ 停止 Sub2API ═══" -ForegroundColor White
        Write-Host ""
        Stop-Sub2Api
        Stop-Middleware
        Write-Host ""
    }
    "restart" {
        Write-Host ""
        Write-Host "═══ 重启 Sub2API ═══" -ForegroundColor White
        Write-Host ""
        Stop-Sub2Api
        Stop-Middleware
        Start-Sleep -Seconds 1
        $ok = Start-Middleware
        if ($ok) { Start-Sub2Api }
        Write-Host ""
    }
    "rebuild" {
        Write-Host ""
        Write-Host "═══ 重新构建 Sub2API ═══" -ForegroundColor White
        Write-Host ""
        Invoke-Rebuild -SkipFrontend:$SkipFrontend
        Write-Host ""
    }
    "status" {
        Show-Status
    }
}
