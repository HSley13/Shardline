# Shardline - one-command launcher for Windows.
#
#   irm https://raw.githubusercontent.com/HSley13/shardline/main/shardline.ps1 | iex
#   .\shardline.ps1 [local|demo|live|join|stop] [-Docker|-Binary] [-Offline]
#
# Docker mode runs every node in its own container; binary mode (used when
# Docker is not available) downloads one self-contained executable and runs
# the nodes as local processes. Nothing else is installed.
#
# Works on Windows PowerShell 5.1 and PowerShell 7. Arguments are parsed from
# $args (no param block) so the script also runs through "irm | iex".

$ErrorActionPreference = 'Stop'
[Net.ServicePointManager]::SecurityProtocol = [Net.SecurityProtocolType]::Tls12

function Get-Setting($name, $default) {
    $v = [Environment]::GetEnvironmentVariable($name)
    if ([string]::IsNullOrEmpty($v)) { return $default } else { return $v }
}

$Repo      = 'HSley13/shardline'
$Version   = Get-Setting 'SHARDLINE_VERSION' 'latest'   # pinned to the release tag when a release is cut
$Image     = 'ghcr.io/hsley13/shardline'
$Port      = Get-Setting 'SHARDLINE_PORT' '7473'
$GrpcPort  = Get-Setting 'SHARDLINE_GRPC_PORT' '7474'
$HomeDir   = Get-Setting 'SHARDLINE_HOME' (Join-Path $env:USERPROFILE '.shardline')
$LiveUrl   = Get-Setting 'SHARDLINE_LIVE_URL' 'https://shardline.hslay13.online'
$NoBrowser = Get-Setting 'SHARDLINE_NO_BROWSER' ''

# Repository checkout, when the script runs from one.
$SrcDir = ''
if ($PSCommandPath) {
    $d = Split-Path -Parent $PSCommandPath
    if (Test-Path (Join-Path $d 'go.mod')) { $SrcDir = $d }
}

# Every message is printed in English, then in Traditional Chinese. The Chinese
# text is written as \uXXXX escapes and decoded at run time (Zh), because
# Windows PowerShell 5.1 misreads non-ASCII characters in a script file.
function Zh($s) { return [regex]::Unescape($s) }
function Info($msg, $zh) {
    Write-Host "==> $msg" -ForegroundColor Cyan
    if ($zh) { Write-Host "    $zh" -ForegroundColor Cyan }
}
function Say($msg, $zh) { Write-Host $msg; if ($zh) { Write-Host $zh } }
# throw rather than exit: under "irm | iex", exit would close the PowerShell window.
function Fail($msg, $zh) { if ($zh) { $msg = "$msg`n$zh" }; throw "shardline: $msg" }
# The command that stops everything, ready to copy. Through "irm | iex" no
# argument can be passed, so it sets SHARDLINE_CMD for one run.
function Get-StopCommand {
    if ($PSCommandPath) { return '.\shardline.ps1 stop' }
    return "`$env:SHARDLINE_CMD='stop'; irm https://raw.githubusercontent.com/$Repo/main/shardline.ps1 | iex"
}
function Have($cmd) { return [bool](Get-Command $cmd -ErrorAction SilentlyContinue) }

# Quiet runs a native command with its output discarded and returns its exit
# code. Windows PowerShell 5.1 turns a native command's stderr into an error
# record even when redirected, which $ErrorActionPreference = 'Stop' would make
# fatal, so the preference is relaxed for the duration of the call.
function Quiet {
    $exe, $rest = $args
    $old = $ErrorActionPreference
    $ErrorActionPreference = 'Continue'
    try { & $exe @rest *> $null } finally { $ErrorActionPreference = $old }
    return $LASTEXITCODE
}

# ---------------------------------------------------------------------------
# Arguments, platform and mode
# ---------------------------------------------------------------------------

$Cmd = ''; $Mode = ''; $Offline = $false
foreach ($a in $args) {
    switch -Regex ($a) {
        '^(local|demo|live|join|stop)$' { $Cmd = $a }
        '^-{1,2}docker$'  { $Mode = 'docker' }
        '^-{1,2}binary$'  { $Mode = 'binary' }
        '^-{1,2}offline$' { $Offline = $true }
        default { Fail "unknown argument: $a" ((Zh '\u672a\u77e5\u7684\u53c3\u6578\uff1a{0}') -f $a) }
    }
}
# "irm | iex" cannot pass arguments: SHARDLINE_CMD (e.g. stop) stands in for
# one, and is cleared so that the next run shows the menu again.
if (-not $Cmd -and $env:SHARDLINE_CMD) {
    $Cmd = $env:SHARDLINE_CMD
    Remove-Item Env:SHARDLINE_CMD -ErrorAction SilentlyContinue
    if ($Cmd -notmatch '^(local|demo|live|join|stop)$') { Fail "unknown SHARDLINE_CMD: $Cmd" ((Zh '\u672a\u77e5\u7684 SHARDLINE_CMD\uff1a{0}') -f $Cmd) }
}

$arch = $env:PROCESSOR_ARCHITEW6432
if (-not $arch) { $arch = $env:PROCESSOR_ARCHITECTURE }
switch ($arch) {
    'AMD64' { $Arch = 'amd64' }
    'ARM64' { $Arch = 'arm64' }
    default { Fail "unsupported CPU: $arch" ((Zh '\u4e0d\u652f\u63f4\u7684 CPU\uff1a{0}') -f $arch) }
}

function Test-Compose {
    if (-not (Have 'docker')) { return $false }
    return ((Quiet docker compose version) -eq 0)
}

if (-not $Mode) {
    $Mode = 'binary'
    if (Have 'docker') {
        if ((Quiet docker info) -eq 0 -and (Test-Compose)) { $Mode = 'docker' }
        else { Info 'Docker is installed but not running; using binary mode (no Docker needed).' (Zh '\u5df2\u5b89\u88dd Docker \u4f46\u672a\u57f7\u884c\uff1b\u6539\u7528\u57f7\u884c\u6a94\u6a21\u5f0f\uff08\u4e0d\u9700\u8981 Docker\uff09\u3002') }
    }
}

function Resolve-Version {
    if ($script:Version -ne 'latest' -or $Offline) { return }
    try {
        # The /releases/latest page redirects to the newest tag; no API token needed.
        $req = [Net.WebRequest]::Create("https://github.com/$Repo/releases/latest")
        $req.Method = 'HEAD'
        $resp = $req.GetResponse()
        $tag = $resp.ResponseUri.Segments[-1]
        $resp.Close()
        if ($tag -like 'v*') { $script:Version = $tag; return }
    } catch { }
    if ($Mode -ne 'docker') { Fail 'could not find a Shardline release to download (no network?). Try -Offline from a checkout.' (Zh '\u627e\u4e0d\u5230\u53ef\u4e0b\u8f09\u7684 Shardline \u7248\u672c\uff08\u6c92\u6709\u7db2\u8def\uff1f\uff09\u3002\u53ef\u5728\u539f\u59cb\u78bc\u76ee\u9304\u4e2d\u6539\u7528 -Offline\u3002') }
}

function Save-Url($url, $dest) {
    Invoke-WebRequest -UseBasicParsing -Uri $url -OutFile "$dest.part"
    Move-Item -Force "$dest.part" $dest
}

# ---------------------------------------------------------------------------
# Binary mode
# ---------------------------------------------------------------------------

$Bin = ''
function Get-Binary {
    $name = "shardline_windows_$Arch.exe"
    # A checkout with built binaries (or the hand-in's dist\) needs no download;
    # if both a release build and a dev build exist, the newer one wins.
    if ($SrcDir) {
        $cands = @((Join-Path $SrcDir "dist\$name"), (Join-Path $SrcDir 'bin\shardline.exe')) | Where-Object { Test-Path $_ }
        if ($cands) {
            $script:Bin = ($cands | Sort-Object { (Get-Item $_).LastWriteTime } -Descending | Select-Object -First 1)
            # Files unzipped from a downloaded hand-in carry a "from the internet" mark.
            Unblock-File $script:Bin -ErrorAction SilentlyContinue
            Info "Using $script:Bin" ((Zh '\u4f7f\u7528 {0}') -f $script:Bin)
            return
        }
    }
    if ($Offline) { Fail "-Offline needs dist\$name next to this script" ((Zh '-Offline \u9700\u8981\u6b64\u8173\u672c\u65c1\u7684 dist\\{0}') -f $name) }
    Resolve-Version
    $dir = Join-Path $HomeDir $script:Version
    $script:Bin = Join-Path $dir 'shardline.exe'
    if (Test-Path $script:Bin) { return }
    New-Item -ItemType Directory -Force $dir | Out-Null
    $base = "https://github.com/$Repo/releases/download/$script:Version"
    Info "Downloading Shardline $script:Version for windows/$Arch..." ((Zh '\u6b63\u5728\u4e0b\u8f09\u9069\u7528\u65bc windows/{1} \u7684 Shardline {0}\u2026') -f $script:Version, $Arch)
    try {
        Save-Url "$base/$name" (Join-Path $dir $name)
        Save-Url "$base/SHA256SUMS" (Join-Path $dir 'SHA256SUMS')
    } catch { Fail "download failed: $base/$name" ((Zh '\u4e0b\u8f09\u5931\u6557\uff1a{0}') -f "$base/$name") }
    $line = Get-Content (Join-Path $dir 'SHA256SUMS') | Where-Object { $_ -match " $([regex]::Escape($name))$" } | Select-Object -First 1
    $want = if ($line) { ($line -split '\s+')[0] } else { '' }
    $got = (Get-FileHash -Algorithm SHA256 (Join-Path $dir $name)).Hash.ToLower()
    if (-not $want -or $want -ne $got) { Remove-Item -Force (Join-Path $dir $name); Fail "checksum mismatch for $name" ((Zh '{0} \u7684\u6aa2\u67e5\u78bc\u4e0d\u7b26') -f $name) }
    # Downloaded files carry a "from the internet" mark; this one was verified above.
    Unblock-File (Join-Path $dir $name)
    Move-Item -Force (Join-Path $dir $name) $script:Bin
}

$PidFile = Join-Path $HomeDir 'local.pid'
function Start-BinaryCluster {
    Get-Binary
    Stop-BinaryCluster -Silent
    $logs = Join-Path $HomeDir 'logs'
    New-Item -ItemType Directory -Force $logs | Out-Null
    $results = Join-Path (Get-Location) ("shardline-results\" + (Get-Date -Format 'yyyyMMdd-HHmmss'))
    $argsList = @('local', '--listen', "127.0.0.1:$GrpcPort", '--dashboard', "127.0.0.1:$Port", '--results', "`"$results`"")
    $p = Start-Process -FilePath $script:Bin -ArgumentList $argsList -WindowStyle Hidden -PassThru `
        -RedirectStandardOutput (Join-Path $logs 'local.out.log') -RedirectStandardError (Join-Path $logs 'local.log')
    Set-Content -Path $PidFile -Value "$($p.Id)|$script:Bin"
    Info "Cluster starting (coordinator, 4 workers, client) - logs: $(Join-Path $logs 'local.log')" ((Zh '\u53e2\u96c6\u555f\u52d5\u4e2d\uff08\u5354\u8abf\u5668\u30014 \u500b\u5de5\u4f5c\u7bc0\u9ede\u3001\u7528\u6236\u7aef\uff09\u2014 \u65e5\u8a8c\uff1a{0}') -f (Join-Path $logs 'local.log'))
    Info "Metrics (CSV): $results" ((Zh '\u91cf\u6e2c\u8cc7\u6599\uff08CSV\uff09\uff1a{0}') -f $results)
}

function Stop-BinaryCluster([switch]$Silent) {
    if (-not (Test-Path $PidFile)) { return }
    $procId, $exe = (Get-Content $PidFile -Raw).Trim() -split '\|', 2
    if (Get-Process -Id $procId -ErrorAction SilentlyContinue) {
        # Windows does not stop child processes with their parent: kill the
        # launcher's tree. taskkill reports children that exited on their own
        # as failures, so its exit code is ignored.
        Quiet taskkill /PID $procId /T /F | Out-Null
    }
    # Anything that survived (e.g. a worker restarted mid-kill) runs the same
    # executable; stop it too so the ports are free for the next run.
    if ($exe) {
        Get-Process -Name shardline -ErrorAction SilentlyContinue |
            Where-Object { $_.Path -eq $exe } | Stop-Process -Force -ErrorAction SilentlyContinue
    }
    Remove-Item -Force $PidFile
    if (-not $Silent) { Info 'Stopped the local cluster.' (Zh '\u5df2\u505c\u6b62\u672c\u6a5f\u53e2\u96c6\u3002') }
}

# ---------------------------------------------------------------------------
# Docker mode
# ---------------------------------------------------------------------------

$ComposeFile = ''
function Get-ComposeFile {
    if ($SrcDir -and (Test-Path (Join-Path $SrcDir 'docker-compose.yml'))) { $script:ComposeFile = Join-Path $SrcDir 'docker-compose.yml'; return }
    Resolve-Version
    New-Item -ItemType Directory -Force $HomeDir | Out-Null
    $script:ComposeFile = Join-Path $HomeDir 'docker-compose.yml'
    $ref = $script:Version; if ($ref -eq 'latest') { $ref = 'main' }
    try { Save-Url "https://raw.githubusercontent.com/$Repo/$ref/docker-compose.yml" $script:ComposeFile }
    catch { Fail 'could not download docker-compose.yml' (Zh '\u7121\u6cd5\u4e0b\u8f09 docker-compose.yml') }
}

function Invoke-Compose {
    $env:SHARDLINE_VERSION = $script:Version.TrimStart('v')
    $env:SHARDLINE_PORT = $Port
    $env:SHARDLINE_GRPC_PORT = $GrpcPort
    docker compose -f $script:ComposeFile @args
}

function Start-DockerCluster {
    Get-ComposeFile
    if ($Offline) {
        $tar = Join-Path $(if ($SrcDir) { $SrcDir } else { '.' }) "shardline-image-$Arch.tar"
        if (-not (Test-Path $tar)) { Fail "-Offline needs $tar" ((Zh '-Offline \u9700\u8981 {0}') -f $tar) }
        Info "Loading image from $tar..." ((Zh '\u6b63\u5728\u5f9e {0} \u8f09\u5165\u6620\u50cf\u6a94\u2026') -f $tar); docker load -i $tar | Out-Null
    } else {
        Info 'Pulling the Shardline image...' (Zh '\u6b63\u5728\u4e0b\u8f09 Shardline \u6620\u50cf\u6a94\u2026')
        if ((Quiet Invoke-Compose pull --quiet) -ne 0) {
            if (-not $SrcDir) { Fail "could not pull $Image" ((Zh '\u7121\u6cd5\u4e0b\u8f09 {0}') -f $Image) }
            Info 'Pull failed; building the image locally (a few minutes, once)...' (Zh '\u4e0b\u8f09\u5931\u6557\uff1b\u6539\u5728\u672c\u6a5f\u5efa\u7f6e\u6620\u50cf\u6a94\uff08\u53ea\u9700\u4e00\u6b21\uff0c\u7d04\u6578\u5206\u9418\uff09\u2026')
            Invoke-Compose build
        }
    }
    Invoke-Compose up -d --remove-orphans
    if ($LASTEXITCODE -ne 0) { Fail 'docker compose up failed' (Zh 'docker compose up \u5931\u6557') }
    Info 'Cluster starting (coordinator, 4 workers, client) in Docker - logs: docker compose logs -f' (Zh '\u53e2\u96c6\u5728 Docker \u4e2d\u555f\u52d5\uff08\u5354\u8abf\u5668\u30014 \u500b\u5de5\u4f5c\u7bc0\u9ede\u3001\u7528\u6236\u7aef\uff09\u2014 \u65e5\u8a8c\uff1adocker compose logs -f')
}

function Stop-DockerCluster {
    if (-not $script:ComposeFile) { Get-ComposeFile }
    if ((Quiet Invoke-Compose down --remove-orphans) -eq 0) { Info 'Stopped the Docker cluster.' (Zh '\u5df2\u505c\u6b62 Docker \u53e2\u96c6\u3002') }
}

# ---------------------------------------------------------------------------
# Shared
# ---------------------------------------------------------------------------

function Show-ClusterLog {
    $log = Join-Path $HomeDir 'logs\local.log'
    if (($Mode -eq 'binary') -and (Test-Path $log)) {
        Write-Host "--- last lines of $log ---"
        Get-Content $log -Tail 30 | ForEach-Object { Write-Host $_ }
    }
}

function Wait-Ready {
    # 127.0.0.1 rather than localhost: on Windows, localhost tries IPv6 first.
    $deadline = (Get-Date).AddSeconds(60)
    while ((Get-Date) -lt $deadline) {
        try { Invoke-WebRequest -UseBasicParsing -TimeoutSec 2 "http://127.0.0.1:$Port/healthz" | Out-Null; return } catch { }
        if (($Mode -eq 'binary') -and (Test-Path $PidFile)) {
            $procId = ((Get-Content $PidFile -Raw).Trim() -split '\|', 2)[0]
            if (-not (Get-Process -Id $procId -ErrorAction SilentlyContinue)) {
                Show-ClusterLog
                Fail 'the cluster exited during startup (log above)' (Zh '\u53e2\u96c6\u5728\u555f\u52d5\u6642\u7d50\u675f\uff08\u8acb\u770b\u4e0a\u65b9\u65e5\u8a8c\uff09')
            }
        }
        Start-Sleep -Milliseconds 500
    }
    Show-ClusterLog
    Fail "the dashboard did not come up on port $Port within 60 s (log above)" ((Zh '\u5100\u8868\u677f\u672a\u5728 60 \u79d2\u5167\u65bc\u9023\u63a5\u57e0 {0} \u555f\u52d5\uff08\u8acb\u770b\u4e0a\u65b9\u65e5\u8a8c\uff09') -f $Port)
}

function Open-Url($url) {
    if (-not $NoBrowser) { Start-Process $url }
    Info "Dashboard: $url" ((Zh '\u5100\u8868\u677f\uff1a{0}') -f $url)
}

function Invoke-Ctl {
    if ($Mode -eq 'docker') { Invoke-Compose exec -T coordinator shardline ctl --coordinator localhost:7474 @args | Out-Null }
    else { & $script:Bin ctl --coordinator "127.0.0.1:$GrpcPort" @args | Out-Null }
}

function Start-Local {
    if ($Mode -eq 'docker') { Start-DockerCluster } else { Start-BinaryCluster }
    Wait-Ready
    Open-Url "http://localhost:$Port"
    Write-Host ''
    Say "  Create an account on the dashboard, then use the Slow / Freeze / Crash / Heal buttons on any worker." (Zh '  \u5148\u5728\u5100\u8868\u677f\u5efa\u7acb\u5e33\u865f\uff0c\u518d\u5c0d\u4efb\u4e00\u5de5\u4f5c\u7bc0\u9ede\u4f7f\u7528\u300c\u6e1b\u901f / \u51cd\u7d50 / \u7576\u6a5f / \u5fa9\u539f\u300d\u6309\u9215\u3002')
    Write-Host ''
    Say '  To stop everything, run:' (Zh '  \u82e5\u8981\u505c\u6b62\u5168\u90e8\uff0c\u8acb\u57f7\u884c\uff1a')
    Write-Host "    $(Get-StopCommand)"
}

function Step($seconds, $msg, $zh) {
    Write-Host ''
    Write-Host "[demo] $msg" -ForegroundColor Yellow
    if ($zh) { Write-Host "       $zh" -ForegroundColor Yellow }
    Start-Sleep -Seconds $seconds
}

function Start-Demo {
    Start-Local
    Write-Host ''
    Info 'Scripted demo (about 2.5 minutes). Watch the dashboard.' (Zh '\u8173\u672c\u793a\u7bc4\uff08\u7d04 2 \u5206\u534a\uff09\u3002\u8acb\u770b\u5100\u8868\u677f\u3002')
    Step 15 '1-2. Four workers joined (speeds 100/60/25/10); shards are 51/31/13/5 %. Steady state...' (Zh '1\u20132. \u56db\u500b\u5de5\u4f5c\u7bc0\u9ede\u5df2\u52a0\u5165\uff08\u901f\u5ea6 100/60/25/10\uff09\uff1b\u5206\u914d\u6bd4\u4f8b\u70ba 51/31/13/5 %\u3002\u7a69\u5b9a\u904b\u4f5c\u4e2d\u2026')
    Invoke-Ctl slow medium 3
    Step 25 '3. medium is now 3x slower. After 2 drift checks (~10 s) the coordinator re-shards it down.' (Zh '3. medium \u73fe\u5728\u6162\u4e86 3 \u500d\u3002\u7d93\u904e 2 \u6b21\u504f\u79fb\u6aa2\u67e5\uff08\u7d04 10 \u79d2\uff09\u5f8c\uff0c\u5354\u8abf\u5668\u6703\u964d\u4f4e\u5b83\u7684\u5206\u914d\u6bd4\u4f8b\u3002')
    if ($Mode -eq 'docker') { docker kill shardline-local-worker-slow-1 | Out-Null } else { Invoke-Ctl crash slow }
    Step 15 '4. slow crashed: its stream broke -> SUSPECTED at once, chunk reassigned, DEAD after 10 s.' (Zh '4. slow \u7576\u6a5f\uff1a\u9023\u7dda\u4e2d\u65b7 \u2192 \u7acb\u5373\u5224\u5b9a\u70ba\u7591\u4f3c\u6545\u969c\uff0c\u5340\u584a\u91cd\u65b0\u6307\u6d3e\uff0c10 \u79d2\u5f8c\u5224\u5b9a\u70ba\u5931\u6548\u3002')
    if ($Mode -eq 'docker') { docker start shardline-local-worker-slow-1 | Out-Null }
    Step 15 '5. slow restarts and rejoins -> immediate re-shard back to four workers.' (Zh '5. slow \u91cd\u65b0\u555f\u52d5\u4e26\u52a0\u5165 \u2192 \u7acb\u5373\u91cd\u65b0\u5206\u914d\u56de\u56db\u500b\u5de5\u4f5c\u7bc0\u9ede\u3002')
    Invoke-Ctl freeze tiny
    Step 15 '6. tiny is frozen (a hang): no heartbeats -> SUSPECTED at 6 s, DEAD at 10 s.' (Zh '6. tiny \u88ab\u51cd\u7d50\uff08\u505c\u6eef\uff09\uff1a\u6c92\u6709\u5fc3\u8df3 \u2192 6 \u79d2\u6642\u5224\u5b9a\u70ba\u7591\u4f3c\u6545\u969c\uff0c10 \u79d2\u6642\u5224\u5b9a\u70ba\u5931\u6548\u3002')
    Invoke-Ctl heal tiny; Invoke-Ctl heal medium
    Step 25 "7. Both healed: tiny RECOVERS; medium's throughput is noticed and it gets its share back." (Zh '7. \u5169\u8005\u90fd\u5df2\u5fa9\u539f\uff1atiny \u6062\u5fa9\uff1b\u5354\u8abf\u5668\u6ce8\u610f\u5230 medium \u7684\u541e\u5410\u91cf\u4e26\u6b78\u9084\u5b83\u7684\u5206\u914d\u6bd4\u4f8b\u3002')
    Info 'Demo finished. The cluster keeps running. To stop it, run:' (Zh '\u793a\u7bc4\u7d50\u675f\u3002\u53e2\u96c6\u4ecd\u5728\u57f7\u884c\uff1b\u82e5\u8981\u505c\u6b62\uff0c\u8acb\u57f7\u884c\uff1a')
    Write-Host "    $(Get-StopCommand)"
}

function Start-Live {
    if (-not $LiveUrl) { Fail 'no live cluster URL configured (set SHARDLINE_LIVE_URL)' (Zh '\u672a\u8a2d\u5b9a\u7dda\u4e0a\u53e2\u96c6\u7db2\u5740\uff08\u8acb\u8a2d\u5b9a SHARDLINE_LIVE_URL\uff09') }
    Open-Url $LiveUrl
}


# Join-Live lends this computer to the live cluster: a worker that reaches the
# coordinator through the dashboard's address (a WebSocket over HTTPS), with
# the join code from the cluster's owner, and measures its own speed. It
# always runs as a local process, so it needs no Docker.
function Join-Live {
    if (-not $LiveUrl) { Fail 'no live cluster URL configured (set SHARDLINE_LIVE_URL)' (Zh '\u672a\u8a2d\u5b9a\u7dda\u4e0a\u53e2\u96c6\u7db2\u5740\uff08\u8acb\u8a2d\u5b9a SHARDLINE_LIVE_URL\uff09') }
    Get-Binary
    $code = $env:SHARDLINE_JOIN_CODE
    if (-not $code) { $code = Read-Host ('  Join code (from the cluster owner) / ' + (Zh '\u52a0\u5165\u4ee3\u78bc\uff08\u5411\u53e2\u96c6\u64c1\u6709\u8005\u7d22\u53d6\uff09')) }
    if (-not $code) { Fail 'a join code is needed to join the live cluster' (Zh '\u52a0\u5165\u7dda\u4e0a\u53e2\u96c6\u9700\u8981\u52a0\u5165\u4ee3\u78bc') }
    $name = $env:SHARDLINE_WORKER_NAME
    if (-not $name) { $name = 'guest-{0:x4}' -f (Get-Random -Maximum 65536) }
    Info "Joining $LiveUrl as `"$name`": the first 2 s measure this computer's speed." ((Zh '\u4ee5\u300c{0}\u300d\u52a0\u5165 {1}\uff1a\u6700\u521d 2 \u79d2\u6703\u91cf\u6e2c\u9019\u53f0\u96fb\u8166\u7684\u901f\u5ea6\u3002') -f $name, $LiveUrl)
    Info 'It appears on the dashboard as a real machine. Press Ctrl-C to leave.' (Zh '\u5b83\u6703\u4ee5\u771f\u5be6\u6a5f\u5668\u986f\u793a\u5728\u5100\u8868\u677f\u4e0a\u3002\u6309 Ctrl-C \u96e2\u958b\u3002')
    Open-Url $LiveUrl
    $env:JOIN_TOKEN = $code
    # A Crash from the dashboard makes the worker exit with status 3; like the
    # cluster's own workers, it comes back 15 s later.
    do {
        & $script:Bin worker --coordinator $LiveUrl --name $name --speed auto --host "$name (windows $Arch)" --crash-restart-delay 15s
        $rc = $LASTEXITCODE
        if ($rc -eq 3) { Info "$name was crashed from the dashboard; it rejoins in 15 s" ((Zh '{0} \u88ab\u5100\u8868\u677f\u8a2d\u70ba\u7576\u6a5f\uff1b15 \u79d2\u5f8c\u91cd\u65b0\u52a0\u5165') -f $name) }
    } while ($rc -eq 3)
    Remove-Item Env:JOIN_TOKEN -ErrorAction SilentlyContinue
    if ($rc -ne 0) { Fail 'the worker stopped (is the join code right?)' (Zh '\u5de5\u4f5c\u7bc0\u9ede\u5df2\u505c\u6b62\uff08\u52a0\u5165\u4ee3\u78bc\u6b63\u78ba\u55ce\uff1f\uff09') }
}

function Stop-All {
    Stop-BinaryCluster
    if ((Have 'docker') -and (Quiet docker info) -eq 0) { Stop-DockerCluster }
}

if (-not $Cmd) {
    Write-Host ''
    Say "  Shardline - adaptive distributed inference scheduler   ($Mode mode)" ((Zh '  Shardline - \u81ea\u9069\u61c9\u5206\u6563\u5f0f\u63a8\u8ad6\u6392\u7a0b\u5668   \uff08{0} \u6a21\u5f0f\uff09') -f $Mode)
    Write-Host ''
    Say '  1) Run locally   - start a cluster on this machine and open the dashboard' (Zh '     \u672c\u6a5f\u57f7\u884c     - \u5728\u9019\u53f0\u96fb\u8166\u4e0a\u555f\u52d5\u53e2\u96c6\u4e26\u958b\u555f\u5100\u8868\u677f')
    Say '  2) Demo          - like 1, then play the scenario: slowdown, crash, rejoin, hang, recovery' (Zh '     \u793a\u7bc4         - \u540c 1\uff0c\u63a5\u8457\u64ad\u653e\u60c5\u5883\uff1a\u6e1b\u901f\u3001\u7576\u6a5f\u3001\u91cd\u65b0\u52a0\u5165\u3001\u505c\u6eef\u3001\u5fa9\u539f')
    Say '  3) Live cluster  - open the dashboard of the cluster running on a Raspberry Pi 5' (Zh '     \u7dda\u4e0a\u53e2\u96c6     - \u958b\u555f\u5728 Raspberry Pi 5 \u4e0a\u57f7\u884c\u7684\u53e2\u96c6\u5100\u8868\u677f')
    Say '  4) Stop          - stop everything this script started' (Zh '     \u505c\u6b62         - \u505c\u6b62\u6b64\u8173\u672c\u555f\u52d5\u7684\u6240\u6709\u7a0b\u5f0f')
    Say '  5) Join          - lend this computer to the live cluster as a worker (needs a join code)' (Zh '     \u52a0\u5165         - \u8b93\u9019\u53f0\u96fb\u8166\u4ee5\u5de5\u4f5c\u7bc0\u9ede\u8eab\u5206\u52a0\u5165\u7dda\u4e0a\u53e2\u96c6\uff08\u9700\u8981\u52a0\u5165\u4ee3\u78bc\uff09')
    Write-Host ''
    switch (Read-Host ('  Choose / ' + (Zh '\u8acb\u9078\u64c7') + ' [1-5]')) {
        '1' { $Cmd = 'local' } '2' { $Cmd = 'demo' } '3' { $Cmd = 'live' } '4' { $Cmd = 'stop' } '5' { $Cmd = 'join' }
        default { Fail 'no choice made' (Zh '\u672a\u9078\u64c7\u4efb\u4f55\u9805\u76ee') }
    }
}

switch ($Cmd) {
    'local' { Start-Local }
    'demo'  { Start-Demo }
    'live'  { Start-Live }
    'join'  { Join-Live }
    'stop'  { Stop-All }
}
# Leave a clean exit code: a native command above may have set a failing one.
$global:LASTEXITCODE = 0
