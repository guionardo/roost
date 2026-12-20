#Requires -RunAsAdministrator
param(
    [Parameter(Mandatory = $true)][string]$Server,
    [Parameter(Mandatory = $true)][string]$Token,
    [string]$Binary = "",
    [ValidateSet("stable", "beta")][string]$Channel = "stable"
)

$ErrorActionPreference = "Stop"

if ($Server -notmatch '^https?://[A-Za-z0-9._:/-]+$') { throw "invalid server URL" }
if ($Token -notmatch '^[A-Za-z0-9_-]+$') { throw "invalid machine token" }

$root = "C:\ProgramData\Roost"
$agentDir = Join-Path $root "agent"
$logDir = Join-Path $root "logs"
$logFile = Join-Path $logDir "agent.log"
$idleDir = Join-Path $logDir "idle"
$taskName = "RoostAgent"
$idleTaskName = "RoostAgentIdle"
New-Item -ItemType Directory -Force -Path $agentDir, $logDir, $idleDir | Out-Null

# Clear stale running tasks before replacing the executable; Task Scheduler can
# otherwise refuse with 0x800710E0.
Stop-ScheduledTask -TaskName $taskName -ErrorAction SilentlyContinue
Stop-ScheduledTask -TaskName $idleTaskName -ErrorAction SilentlyContinue
Get-CimInstance Win32_Process -Filter "Name = 'cmd.exe'" -ErrorAction SilentlyContinue |
    Where-Object { $_.CommandLine -like "*agent-run.cmd*" -or $_.CommandLine -like "*agent-idle-run.cmd*" } |
    ForEach-Object { Stop-Process -Id $_.ProcessId -Force -ErrorAction SilentlyContinue }
Get-CimInstance Win32_Process -Filter "Name = 'wscript.exe'" -ErrorAction SilentlyContinue |
    Where-Object { $_.CommandLine -like "*agent-idle-run.vbs*" } |
    ForEach-Object { Stop-Process -Id $_.ProcessId -Force -ErrorAction SilentlyContinue }
Get-Process roost-agent, roost-agent-idle -ErrorAction SilentlyContinue | Stop-Process -Force
Unregister-ScheduledTask -TaskName $taskName -Confirm:$false -ErrorAction SilentlyContinue
Unregister-ScheduledTask -TaskName $idleTaskName -Confirm:$false -ErrorAction SilentlyContinue
Start-Sleep -Seconds 1

$exe = Join-Path $agentDir "roost-agent.exe"
$prefix = if ($Channel -eq "beta") { "beta/" } else { "" }
if ($Binary -ne "") {
    if (-not (Test-Path $Binary)) { throw "binary not found: $Binary" }
    Copy-Item $Binary $exe -Force
} else {
    $url = $Server.TrimEnd('/') + "/download/agent/" + $prefix + "windows/amd64"
    Write-Host "downloading $url"
    Invoke-WebRequest -Uri $url -OutFile $exe -UseBasicParsing
}
$idleExe = Join-Path $agentDir "roost-agent-idle.exe"
$idleUrl = $Server.TrimEnd('/') + "/download/agent/" + $prefix + "windows/idle"
Write-Host "downloading $idleUrl"
Invoke-WebRequest -Uri $idleUrl -OutFile $idleExe -UseBasicParsing

$user = [System.Security.Principal.WindowsIdentity]::GetCurrent().Name
icacls $agentDir /grant "$($user):(OI)(CI)M" | Out-Null
icacls $logDir /grant "$($user):(OI)(CI)M" | Out-Null

$tokenFile = Join-Path $root "agent-token"
Set-Content -Path $tokenFile -Value $Token -NoNewline
icacls $tokenFile /inheritance:r /grant:r "$($user):(R)" "SYSTEM:(F)" "Administrators:(F)" | Out-Null

$runner = Join-Path $agentDir "agent-run.cmd"
$cmd = @"
@echo off
set /p TOKEN=<"$tokenFile"
:run
"$exe" -server "$Server" -token "%TOKEN%" -heartbeat 10s -metrics 30s -update-channel "$Channel" -log-file "$logFile"
if errorlevel 1 (
  ping -n 4 127.0.0.1 >nul
  goto run
)
"@
Set-Content -Path $runner -Value $cmd -Encoding ASCII

$action = New-ScheduledTaskAction -Execute $runner -WorkingDirectory $agentDir
$trigger = New-ScheduledTaskTrigger -AtStartup
$principal = New-ScheduledTaskPrincipal -UserId $user -LogonType S4U -RunLevel Limited
$settings = New-ScheduledTaskSettingsSet -AllowStartIfOnBatteries -DontStopIfGoingOnBatteries -StartWhenAvailable -ExecutionTimeLimit ([TimeSpan]::Zero) -RestartCount 3 -RestartInterval (New-TimeSpan -Minutes 1)
Register-ScheduledTask -TaskName $taskName -Action $action -Trigger $trigger -Principal $principal -Settings $settings -Force | Out-Null
Start-ScheduledTask -TaskName $taskName

# roost-agent-idle.exe is built with -H=windowsgui (no console subsystem), so
# Task Scheduler can run it in the user session without opening a console.
$idleAction = New-ScheduledTaskAction -Execute $idleExe -Argument "-idle-dir `"$idleDir`"" -WorkingDirectory $agentDir
$idleTrigger = New-ScheduledTaskTrigger -AtLogOn -User $user
$idlePrincipal = New-ScheduledTaskPrincipal -UserId $user -LogonType Interactive -RunLevel Limited
$idleSettings = New-ScheduledTaskSettingsSet -AllowStartIfOnBatteries -DontStopIfGoingOnBatteries -StartWhenAvailable -ExecutionTimeLimit ([TimeSpan]::Zero) -RestartCount 3 -RestartInterval (New-TimeSpan -Minutes 1)
Register-ScheduledTask -TaskName $idleTaskName -Action $idleAction -Trigger $idleTrigger -Principal $idlePrincipal -Settings $idleSettings -Force | Out-Null
Start-ScheduledTask -TaskName $idleTaskName -ErrorAction SilentlyContinue

Write-Host "installed $taskName (startup) and $idleTaskName (interactive idle helper) for $user with a limited token (not SYSTEM)"
