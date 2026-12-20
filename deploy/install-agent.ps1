#Requires -RunAsAdministrator
param(
    [Parameter(Mandatory = $true)][string]$Server,
    [Parameter(Mandatory = $true)][string]$Token,
    [string]$Binary = "",
    [ValidateSet("stable", "beta")][string]$Channel = "stable",
    [string]$User = "",
    [switch]$CreateUser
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

function Test-AdminGroupMember {
    param([System.Security.Principal.SecurityIdentifier]$Sid)
    try {
        $adminSid = New-Object System.Security.Principal.SecurityIdentifier('S-1-5-32-544')
        $admins = Get-LocalGroup -SID $adminSid -ErrorAction Stop
        foreach ($member in (Get-LocalGroupMember -Group $admins -ErrorAction Stop)) {
            if ([string]$member.SID -eq [string]$Sid) { return $true }
        }
    } catch {
        Write-Warning "could not check Administrators membership: $($_.Exception.Message)"
    }
    return $false
}

function New-RoostLocalUser {
    param([string]$Name)
    if ($Name -notmatch '^[A-Za-z0-9][A-Za-z0-9._-]{0,19}$' -or $Name.EndsWith('.')) {
        throw "invalid local account name: $Name"
    }
    $account = Get-LocalUser -Name $Name -ErrorAction SilentlyContinue
    if ($null -eq $account) {
        $alphabet = 'ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789!@#$%'
        $bytes = New-Object 'byte[]' 32
        $rng = [System.Security.Cryptography.RandomNumberGenerator]::Create()
        $rng.GetBytes($bytes)
        $random = -join ($bytes | ForEach-Object { $alphabet[$_ % $alphabet.Length] })
        $secure = ConvertTo-SecureString -String ("Aa1!" + $random) -AsPlainText -Force
        New-LocalUser -Name $Name -Password $secure -FullName "Roost Agent" `
            -Description "Dedicated non-admin account for the Roost agent" `
            -AccountNeverExpires -PasswordNeverExpires -UserMayNotChangePassword | Out-Null
        $account = Get-LocalUser -Name $Name -ErrorAction Stop
        Write-Host "created local user $Name (random password is not stored; the S4U task does not need it)"
    } else {
        Write-Host "using existing local user $Name"
    }
    if (-not $account.Enabled) { throw "local user $Name is disabled" }
    $usersSid = New-Object System.Security.Principal.SecurityIdentifier('S-1-5-32-545')
    $usersGroup = Get-LocalGroup -SID $usersSid -ErrorAction SilentlyContinue
    if ($null -ne $usersGroup) {
        $isMember = $false
        foreach ($entry in @(Get-LocalGroupMember -Group $usersGroup -ErrorAction SilentlyContinue)) {
            if ([string]$entry.SID -eq [string]$account.SID) { $isMember = $true; break }
        }
        if (-not $isMember) { Add-LocalGroupMember -Group $usersGroup -Member $account -ErrorAction Stop }
    }
    return $account
}

function Resolve-AgentUser {
    param([string]$Name)
    try {
        $nt = New-Object System.Security.Principal.NTAccount($Name)
        $sid = $nt.Translate([System.Security.Principal.SecurityIdentifier])
        $canonical = $sid.Translate([System.Security.Principal.NTAccount]).Value
    } catch {
        throw "user not found: $Name"
    }
    $leaf = ($Name -split '\\')[-1]
    $local = Get-LocalUser -Name $leaf -ErrorAction SilentlyContinue
    if ($null -ne $local -and [string]$local.SID -eq [string]$sid -and -not $local.Enabled) {
        throw "user $Name is disabled"
    }
    return [pscustomobject]@{ Name = $canonical; SID = $sid }
}

function Grant-BatchLogonRight {
    param([System.Security.Principal.SecurityIdentifier]$Sid)
    $sidToken = "*" + $Sid.Value
    $suffix = [guid]::NewGuid().ToString("N")
    $cfg = Join-Path $env:TEMP ("roost-secedit-" + $suffix + ".inf")
    $db = Join-Path $env:TEMP ("roost-secedit-" + $suffix + ".sdb")
    try {
        secedit /export /cfg $cfg /areas USER_RIGHTS | Out-Null
        if ($LASTEXITCODE -ne 0) { throw "secedit export failed ($LASTEXITCODE)" }
        $lines = New-Object System.Collections.ArrayList
        foreach ($line in (Get-Content -Path $cfg)) { [void]$lines.Add([string]$line) }
        $section = -1
        $entry = -1
        for ($i = 0; $i -lt $lines.Count; $i++) {
            $trim = ([string]$lines[$i]).Trim()
            if ($trim -eq '[Privilege Rights]') { $section = $i; continue }
            if ($trim -match '^SeBatchLogonRight\s*=') { $entry = $i; break }
        }
        $changed = $false
        if ($entry -ge 0) {
            $value = ([string]$lines[$entry] -split '=', 2)[1].Trim()
            $members = @()
            if ($value -ne '') { $members = @($value -split '\s*,\s*' | Where-Object { $_ -ne '' }) }
            if ($members -notcontains $sidToken) {
                $members += $sidToken
                $lines[$entry] = "SeBatchLogonRight = " + ($members -join ',')
                $changed = $true
            }
        } else {
            if ($section -lt 0) { throw "could not find [Privilege Rights] in exported security policy" }
            $lines.Insert($section + 1, "SeBatchLogonRight = " + $sidToken)
            $changed = $true
        }
        if (-not $changed) { return }
        $text = (($lines | ForEach-Object { [string]$_ }) -join "`r`n") + "`r`n"
        [System.IO.File]::WriteAllText($cfg, $text, [System.Text.Encoding]::Unicode)
        secedit /configure /db $db /cfg $cfg /areas USER_RIGHTS /quiet | Out-Null
        if ($LASTEXITCODE -ne 0) { throw "secedit configure failed ($LASTEXITCODE)" }
    } finally {
        foreach ($path in @($cfg, $db, ($db + ".jfm"), ($db + ".ldb"), ($db + ".log"))) {
            Remove-Item -Path $path -Force -ErrorAction SilentlyContinue
        }
    }
}

function Invoke-Icacls {
    param([string[]]$Arguments)
    & icacls @Arguments | Out-Null
    if ($LASTEXITCODE -ne 0) { throw "icacls failed ($LASTEXITCODE): $($Arguments -join ' ')" }
}

$installUser = [System.Security.Principal.WindowsIdentity]::GetCurrent()
$idleUser = $installUser.Name
$explicitAccount = $CreateUser -or ($User -ne "")
if ($CreateUser) {
    if ($User -match '[\\@]') {
        throw "-CreateUser creates a local account; pass a plain name or omit -User for roost-agent"
    }
    $localName = if ($User -ne "") { $User } else { "roost-agent" }
    $null = New-RoostLocalUser -Name $localName
    $resolved = Resolve-AgentUser -Name $localName
    $agentUser = $resolved.Name
} elseif ($User -ne "") {
    if ($User.Trim() -ne $User) { throw "invalid user name" }
    $resolved = Resolve-AgentUser -Name $User
    $agentUser = $resolved.Name
} else {
    $agentUser = $installUser.Name
}
$agentSid = (New-Object System.Security.Principal.NTAccount($agentUser)).Translate([System.Security.Principal.SecurityIdentifier])
if (Test-AdminGroupMember -Sid $agentSid) {
    if ($explicitAccount) { throw "$agentUser must not be a member of Administrators" }
    Write-Warning "running the agent as administrator account $agentUser; use -User <non-admin> or -CreateUser for a dedicated least-privilege account"
}
if ($explicitAccount) {
    Grant-BatchLogonRight -Sid $agentSid
}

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

foreach ($dir in @($agentDir, $logDir)) {
    Invoke-Icacls @($dir, "/reset", "/T", "/C", "/Q")
}
Invoke-Icacls @($agentDir, "/grant:r", "$($agentUser):(OI)(CI)M")
Invoke-Icacls @($logDir, "/grant:r", "$($agentUser):(OI)(CI)M")
if ($idleUser -ne $agentUser) {
    Invoke-Icacls @($idleDir, "/grant:r", "$($idleUser):(OI)(CI)M")
    Invoke-Icacls @($idleExe, "/grant:r", "$($idleUser):(RX)")
}

$tokenFile = Join-Path $root "agent-token"
Set-Content -Path $tokenFile -Value $Token -NoNewline
Invoke-Icacls @($tokenFile, "/reset")
Invoke-Icacls @($tokenFile, "/inheritance:r", "/grant:r", "$($agentUser):(R)", "*S-1-5-18:(F)", "*S-1-5-32-544:(F)")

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
$principal = New-ScheduledTaskPrincipal -UserId $agentUser -LogonType S4U -RunLevel Limited
$settings = New-ScheduledTaskSettingsSet -AllowStartIfOnBatteries -DontStopIfGoingOnBatteries -StartWhenAvailable -ExecutionTimeLimit ([TimeSpan]::Zero) -RestartCount 3 -RestartInterval (New-TimeSpan -Minutes 1)
Register-ScheduledTask -TaskName $taskName -Action $action -Trigger $trigger -Principal $principal -Settings $settings -Force | Out-Null
Start-ScheduledTask -TaskName $taskName
$started = $false
for ($i = 0; $i -lt 10; $i++) {
    Start-Sleep -Milliseconds 500
    if (Get-Process roost-agent -ErrorAction SilentlyContinue) { $started = $true; break }
}
if (-not $started) {
    $taskInfo = Get-ScheduledTaskInfo -TaskName $taskName -ErrorAction SilentlyContinue
    $lastResult = if ($null -ne $taskInfo) { $taskInfo.LastTaskResult } else { "unknown" }
    Write-Warning "$taskName did not start roost-agent.exe (last result $lastResult); check the agent account's batch logon right and $logFile"
}

# roost-agent-idle.exe is built with -H=windowsgui (no console subsystem), so
# Task Scheduler can run it in the user session without opening a console.
$idleAction = New-ScheduledTaskAction -Execute $idleExe -Argument "-idle-dir `"$idleDir`"" -WorkingDirectory $agentDir
$idleTrigger = New-ScheduledTaskTrigger -AtLogOn -User $idleUser
$idlePrincipal = New-ScheduledTaskPrincipal -UserId $idleUser -LogonType Interactive -RunLevel Limited
$idleSettings = New-ScheduledTaskSettingsSet -AllowStartIfOnBatteries -DontStopIfGoingOnBatteries -StartWhenAvailable -ExecutionTimeLimit ([TimeSpan]::Zero) -RestartCount 3 -RestartInterval (New-TimeSpan -Minutes 1)
Register-ScheduledTask -TaskName $idleTaskName -Action $idleAction -Trigger $idleTrigger -Principal $idlePrincipal -Settings $idleSettings -Force | Out-Null
Start-ScheduledTask -TaskName $idleTaskName -ErrorAction SilentlyContinue

Write-Host "installed $taskName (startup, user $agentUser, S4U limited) and $idleTaskName (interactive idle helper for $idleUser)"
