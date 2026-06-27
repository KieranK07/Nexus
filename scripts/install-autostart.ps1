# install-autostart.ps1 — register Nexus (and its Cloudflare tunnel) as
# per-user scheduled tasks that start at logon and auto-restart if they die.
#
# Runs as the logged-in owner (no admin, no LocalSystem) so the Claude Code
# terminal keeps the owner's ~/.claude session and billing. Re-run any time;
# it replaces existing tasks. Stop/start manually with:
#   Stop-ScheduledTask -TaskName Nexus ;  Start-ScheduledTask -TaskName Nexus
[CmdletBinding()]
param(
    # Defaults derive from this script's location (repo root = scripts/..).
    [string]$Root = (Resolve-Path (Join-Path $PSScriptRoot "..")).Path,
    [string]$Exe,
    [string]$Cloudflared = "C:\Program Files (x86)\cloudflared\cloudflared.exe",
    [string]$Tunnel = "nexus"
)

$ErrorActionPreference = "Stop"
if (-not $Exe) { $Exe = Join-Path $Root "nexus.exe" }

function Install-Task($name, $program, $arguments, $workdir) {
    if ([string]::IsNullOrWhiteSpace($arguments)) {
        $action = New-ScheduledTaskAction -Execute $program -WorkingDirectory $workdir
    } else {
        $action = New-ScheduledTaskAction -Execute $program -Argument $arguments -WorkingDirectory $workdir
    }
    $trigger = New-ScheduledTaskTrigger -AtLogOn -User $env:USERNAME
    # Restart on failure indefinitely; no run-time limit; only one instance.
    $settings = New-ScheduledTaskSettingsSet `
        -AllowStartIfOnBatteries -DontStopIfGoingOnBatteries `
        -StartWhenAvailable -RestartInterval (New-TimeSpan -Minutes 1) -RestartCount 999 `
        -MultipleInstances IgnoreNew -ExecutionTimeLimit ([TimeSpan]::Zero)
    $principal = New-ScheduledTaskPrincipal -UserId $env:USERNAME -LogonType Interactive -RunLevel Limited

    Unregister-ScheduledTask -TaskName $name -Confirm:$false -ErrorAction SilentlyContinue
    Register-ScheduledTask -TaskName $name -Action $action -Trigger $trigger `
        -Settings $settings -Principal $principal | Out-Null
    Write-Host "registered task: $name"
}

Install-Task -name "Nexus" -program $Exe -arguments "" -workdir $Root
Install-Task -name "NexusTunnel" -program $Cloudflared -arguments "tunnel run $Tunnel" -workdir $Root

# Start them now so the box is up without waiting for the next logon.
Start-ScheduledTask -TaskName Nexus
Start-ScheduledTask -TaskName NexusTunnel
Write-Host "started Nexus + NexusTunnel"
