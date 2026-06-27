-- 0007_control_targets: process/service control & monitoring targets.
-- Each target is a user-entered shell command set: a check command whose exit
-- code (0 = up) is polled on an interval, plus optional start/stop commands.

CREATE TABLE control_targets (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    name       TEXT    NOT NULL,
    check_cmd  TEXT    NOT NULL DEFAULT '',
    start_cmd  TEXT    NOT NULL DEFAULT '',
    stop_cmd   TEXT    NOT NULL DEFAULT '',
    sort_order INTEGER NOT NULL DEFAULT 0,
    created_at TEXT    NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
);

-- Seed the things the owner asked to watch out of the box. Commands are
-- PowerShell (this box is Windows); edit/remove from the Control tab as needed.
-- The Nexus/Tunnel start/stop drive the scheduled tasks the installer creates.
INSERT INTO control_targets (name, check_cmd, start_cmd, stop_cmd, sort_order) VALUES
  ('Nexus dashboard',
   'try { if ((Invoke-RestMethod -TimeoutSec 5 http://127.0.0.1:8765/healthz).status -eq ''ok'') { exit 0 } } catch {}; exit 1',
   'Start-ScheduledTask -TaskName Nexus',
   'Stop-ScheduledTask -TaskName Nexus',
   10),
  ('Cloudflare tunnel',
   'if (Get-Process cloudflared -ErrorAction SilentlyContinue) { exit 0 } else { exit 1 }',
   'Start-ScheduledTask -TaskName NexusTunnel',
   'Stop-ScheduledTask -TaskName NexusTunnel',
   20),
  ('Docker daemon',
   'docker info 1>$null 2>$null; exit $LASTEXITCODE',
   'Start-Process ''C:\Program Files\Docker\Docker\Docker Desktop.exe''',
   '',
   30),
  ('Docker containers',
   'docker ps --format "{{.Names}}: {{.Status}}"; exit $LASTEXITCODE',
   '',
   '',
   40);
