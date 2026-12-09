#Requires -RunAsAdministrator
param(
    [Parameter(Mandatory = $true)][string]$Server,
    [Parameter(Mandatory = $true)][string]$Token,
    [string]$Repo = "guionardo/roost",
    [string]$Binary = ""
)

$ErrorActionPreference = "Stop"

if ($Server -notmatch '^https?://[A-Za-z0-9._:/-]+$') { throw "invalid server URL" }
if ($Token -notmatch '^[A-Za-z0-9_-]+$') { throw "invalid machine token" }

$installDir = "C:\Program Files\Roost"
$dataDir = "C:\ProgramData\Roost"
New-Item -ItemType Directory -Force -Path $installDir, $dataDir | Out-Null

$exe = Join-Path $installDir "roost-agent.exe"
if ($Binary -ne "") {
    if (-not (Test-Path $Binary)) { throw "binary not found: $Binary" }
    Copy-Item $Binary $exe -Force
} else {
    $url = "https://github.com/$Repo/releases/latest/download/roost-agent_windows_amd64.exe"
    Write-Host "downloading $url"
    Invoke-WebRequest -Uri $url -OutFile $exe -UseBasicParsing
}

$tokenFile = Join-Path $dataDir "agent-token"
Set-Content -Path $tokenFile -Value $Token -NoNewline
icacls $tokenFile /inheritance:r /grant:r "SYSTEM:(R)" "Administrators:(R)" | Out-Null

$runner = Join-Path $installDir "agent-run.cmd"
$cmd = @"
@echo off
set /p TOKEN=<"$tokenFile"
"$exe" -server "$Server" -token "%TOKEN%" -heartbeat 10s -metrics 30s
"@
Set-Content -Path $runner -Value $cmd -Encoding ASCII

$action = New-ScheduledTaskAction -Execute $runner
$trigger = New-ScheduledTaskTrigger -AtStartup
$principal = New-ScheduledTaskPrincipal -UserId "SYSTEM" -LogonType ServiceAccount -RunLevel Highest
Register-ScheduledTask -TaskName "RoostAgent" -Action $action -Trigger $trigger -Principal $principal -Force | Out-Null
Start-ScheduledTask -TaskName "RoostAgent"

Write-Host "installed and started RoostAgent scheduled task"
