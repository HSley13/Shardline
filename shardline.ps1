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

function Info($msg) { Write-Host "==> $msg" -ForegroundColor Cyan }
# throw rather than exit: under "irm | iex", exit would close the PowerShell window.
function Fail($msg) { throw "shardline: $msg" }
# How to stop: through "irm | iex" there is no script file to run again.
function Get-StopHint {
    if ($PSCommandPath) { return '.\shardline.ps1 stop' }
    return 'run the same command again and choose 4 (Stop)'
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
        default { Fail "unknown argument: $a" }
    }
}

$arch = $env:PROCESSOR_ARCHITEW6432
if (-not $arch) { $arch = $env:PROCESSOR_ARCHITECTURE }
switch ($arch) {
    'AMD64' { $Arch = 'amd64' }
    'ARM64' { $Arch = 'arm64' }
    default { Fail "unsupported CPU: $arch" }
}

function Test-Compose {
    if (-not (Have 'docker')) { return $false }
    return ((Quiet docker compose version) -eq 0)
}

if (-not $Mode) {
    $Mode = 'binary'
    if (Have 'docker') {
        if ((Quiet docker info) -eq 0 -and (Test-Compose)) { $Mode = 'docker' }
        else { Info 'Docker is installed but not running; using binary mode (no Docker needed).' }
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
    if ($Mode -ne 'docker') { Fail 'could not find a Shardline release to download (no network?). Try -Offline from a checkout.' }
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
            Info "Using $script:Bin"
            return
        }
    }
    if ($Offline) { Fail "-Offline needs dist\$name next to this script" }
    Resolve-Version
    $dir = Join-Path $HomeDir $script:Version
    $script:Bin = Join-Path $dir 'shardline.exe'
    if (Test-Path $script:Bin) { return }
    New-Item -ItemType Directory -Force $dir | Out-Null
    $base = "https://github.com/$Repo/releases/download/$script:Version"
    Info "Downloading Shardline $script:Version for windows/$Arch..."
    try {
        Save-Url "$base/$name" (Join-Path $dir $name)
        Save-Url "$base/SHA256SUMS" (Join-Path $dir 'SHA256SUMS')
    } catch { Fail "download failed: $base/$name" }
    $line = Get-Content (Join-Path $dir 'SHA256SUMS') | Where-Object { $_ -match " $([regex]::Escape($name))$" } | Select-Object -First 1
    $want = if ($line) { ($line -split '\s+')[0] } else { '' }
    $got = (Get-FileHash -Algorithm SHA256 (Join-Path $dir $name)).Hash.ToLower()
    if (-not $want -or $want -ne $got) { Remove-Item -Force (Join-Path $dir $name); Fail "checksum mismatch for $name" }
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
    Info "Cluster starting (coordinator, 4 workers, client) - logs: $(Join-Path $logs 'local.log')"
    Info "Metrics (CSV): $results"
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
    if (-not $Silent) { Info 'Stopped the local cluster.' }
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
    catch { Fail 'could not download docker-compose.yml' }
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
        if (-not (Test-Path $tar)) { Fail "-Offline needs $tar" }
        Info "Loading image from $tar..."; docker load -i $tar | Out-Null
    } else {
        Info 'Pulling the Shardline image...'
        if ((Quiet Invoke-Compose pull --quiet) -ne 0) {
            if (-not $SrcDir) { Fail "could not pull $Image" }
            Info 'Pull failed; building the image locally (a few minutes, once)...'
            Invoke-Compose build
        }
    }
    Invoke-Compose up -d --remove-orphans
    if ($LASTEXITCODE -ne 0) { Fail 'docker compose up failed' }
    Info 'Cluster starting (coordinator, 4 workers, client) in Docker - logs: docker compose logs -f'
}

function Stop-DockerCluster {
    if (-not $script:ComposeFile) { Get-ComposeFile }
    if ((Quiet Invoke-Compose down --remove-orphans) -eq 0) { Info 'Stopped the Docker cluster.' }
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
                Fail 'the cluster exited during startup (log above)'
            }
        }
        Start-Sleep -Milliseconds 500
    }
    Show-ClusterLog
    Fail "the dashboard did not come up on port $Port within 60 s (log above)"
}

function Open-Url($url) {
    if (-not $NoBrowser) { Start-Process $url }
    Info "Dashboard: $url"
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
    Write-Host "  The dashboard's Slow / Freeze / Crash / Heal buttons inject faults."
    Write-Host "  Stop everything:  $(Get-StopHint)"
}

function Step($seconds, $msg) {
    Write-Host ''
    Write-Host "[demo] $msg" -ForegroundColor Yellow
    Start-Sleep -Seconds $seconds
}

function Start-Demo {
    Start-Local
    Write-Host ''
    Info 'Scripted demo (about 2.5 minutes). Watch the dashboard.'
    Step 15 '1-2. Four workers joined (speeds 100/60/25/10); shards are 51/31/13/5 %. Steady state...'
    Invoke-Ctl slow medium 3
    Step 25 '3. medium is now 3x slower. After 2 drift checks (~10 s) the coordinator re-shards it down.'
    if ($Mode -eq 'docker') { docker kill shardline-local-worker-slow-1 | Out-Null } else { Invoke-Ctl crash slow }
    Step 15 '4. slow crashed: its stream broke -> SUSPECTED at once, chunk reassigned, DEAD after 10 s.'
    if ($Mode -eq 'docker') { docker start shardline-local-worker-slow-1 | Out-Null }
    Step 15 '5. slow restarts and rejoins -> immediate re-shard back to four workers.'
    Invoke-Ctl freeze tiny
    Step 15 '6. tiny is frozen (a hang): no heartbeats -> SUSPECTED at 6 s, DEAD at 10 s.'
    Invoke-Ctl heal tiny; Invoke-Ctl heal medium
    Step 25 "7. Both healed: tiny RECOVERS; medium's throughput is noticed and it gets its share back."
    Info "Demo finished. The cluster keeps running. To stop it: $(Get-StopHint)"
}

function Start-Live {
    if (-not $LiveUrl) { Fail 'no live cluster URL configured (set SHARDLINE_LIVE_URL)' }
    Open-Url $LiveUrl
}


# Join-Live lends this computer to the live cluster: a worker that reaches the
# coordinator through the dashboard's address (a WebSocket over HTTPS), with
# the join code from the cluster's owner, and measures its own speed. It
# always runs as a local process, so it needs no Docker.
function Join-Live {
    if (-not $LiveUrl) { Fail 'no live cluster URL configured (set SHARDLINE_LIVE_URL)' }
    Get-Binary
    $code = $env:SHARDLINE_JOIN_CODE
    if (-not $code) { $code = Read-Host '  Join code (from the cluster owner)' }
    if (-not $code) { Fail 'a join code is needed to join the live cluster' }
    $name = $env:SHARDLINE_WORKER_NAME
    if (-not $name) { $name = 'guest-{0:x4}' -f (Get-Random -Maximum 65536) }
    Info "Joining $LiveUrl as `"$name`": the first 2 s measure this computer's speed."
    Info 'It appears on the dashboard as a real machine. Press Ctrl-C to leave.'
    Open-Url $LiveUrl
    $env:JOIN_TOKEN = $code
    # A Crash from the dashboard makes the worker exit with status 3; like the
    # cluster's own workers, it comes back 15 s later.
    do {
        & $script:Bin worker --coordinator $LiveUrl --name $name --speed auto --host "$name (windows $Arch)" --crash-restart-delay 15s
        $rc = $LASTEXITCODE
        if ($rc -eq 3) { Info "$name was crashed from the dashboard; it rejoins in 15 s" }
    } while ($rc -eq 3)
    Remove-Item Env:JOIN_TOKEN -ErrorAction SilentlyContinue
    if ($rc -ne 0) { Fail 'the worker stopped (is the join code right?)' }
}

function Stop-All {
    Stop-BinaryCluster
    if ((Have 'docker') -and (Quiet docker info) -eq 0) { Stop-DockerCluster }
}

if (-not $Cmd) {
    Write-Host ''
    Write-Host "  Shardline - adaptive distributed inference scheduler   ($Mode mode)"
    Write-Host ''
    Write-Host '  1) Run locally   - start a cluster on this machine and open the dashboard'
    Write-Host '  2) Demo          - like 1, then play the scenario: slowdown, crash, rejoin, hang, recovery'
    Write-Host '  3) Live cluster  - open the dashboard of the cluster running on a Raspberry Pi 5'
    Write-Host '  4) Stop          - stop everything this script started'
    Write-Host '  5) Join          - lend this computer to the live cluster as a worker (needs a join code)'
    Write-Host ''
    switch (Read-Host '  Choose [1-5]') {
        '1' { $Cmd = 'local' } '2' { $Cmd = 'demo' } '3' { $Cmd = 'live' } '4' { $Cmd = 'stop' } '5' { $Cmd = 'join' }
        default { Fail 'no choice made' }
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
