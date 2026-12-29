# Windows Production Deployment, Shadow Validation & Canary Cutover Guide

This runbook covers safely validating and cutting over a Windows production host
from a legacy TermProto server to `sekid.exe` / `sekictl.exe` with zero surprise
interruptions to physical doors or time-attendance bookings.

---

## 1. Windows Host Layout & Least-Privilege ACLs

`sekid.exe` runs natively under the **Windows Service Control Manager (SCM)**
(`golang.org/x/sys/windows/svc`), logs to the **Windows Event Log** (plus
optional RFC 5424 syslog), and exposes its local management IPC over an
ACL-restricted Windows Named Pipe (`\\.\pipe\sekid`).

Recommended directory layout:

```text
C:\Program Files\seki\
  sekid.exe
  sekictl.exe
C:\ProgramData\seki\
  seki.yaml          # daemon & terminal config (0640-equivalent ACL)
  bridge.yaml       # SQL Server / Kerberos config (no plaintext password)
  svc_seki.keytab    # Kerberos keytab for CORP\svc_seki (service account only)
  data\              # orders.json, audit/, recording/, timeaccess_bookings.spool
```

Lock down `C:\ProgramData\seki` using PowerShell (`icacls`):

```powershell
New-Item -ItemType Directory -Force -Path "C:\ProgramData\seki\data" | Out-Null

# Restrict config & keytab strictly to Administrators, SYSTEM, and CORP\svc_seki
icacls "C:\ProgramData\seki" /inheritance:r `
  /grant:r "NT AUTHORITY\SYSTEM:(OI)(CI)F" `
  /grant:r "BUILTIN\Administrators:(OI)(CI)F" `
  /grant:r "CORP\svc_seki:(OI)(CI)M"

icacls "C:\ProgramData\seki\svc_seki.keytab" /inheritance:r `
  /grant:r "NT AUTHORITY\SYSTEM:R" `
  /grant:r "BUILTIN\Administrators:R" `
  /grant:r "CORP\svc_seki:R"
```

Verify configuration & least-privilege SQL/AD/InfluxDB readiness before
registering the service:

```powershell
& "C:\Program Files\seki\sekictl.exe" config validate -c "C:\ProgramData\seki\seki.yaml"
& "C:\Program Files\seki\sekictl.exe" --offline `
  -c "C:\ProgramData\seki\seki.yaml" `
  --bridge-config "C:\ProgramData\seki\bridge.yaml" `
  check preflight
```

---

## 2. Phase 1 — Zero-Risk Passive Shadow Validation (24–72 Hours)

Before transmitting a single UDP packet to physical hardware, validate wire and
SQL parity against your live Windows host without stopping the legacy service:

### 2.1 Capture Live UDP `:30464` Traffic Using Built-In Windows `pktmon`
Windows Server 2019/2022/2025 includes `pktmon` (no third-party driver needed):

```powershell
# Filter strictly to TermProto UDP :30464
pktmon filter remove
pktmon filter add TermProtoUDP -t UDP -p 30464
pktmon start --etw -f "C:\Temp\termproto.etl"

# ... wait across a scheduled sync window (e.g. 04:00 or 10:00) + live swipes ...

pktmon stop
pktmon filter remove
pktmon pcapng "C:\Temp\termproto.etl" -o "C:\Temp\termproto.pcapng"
```

> **Kerberos & Windows SSPI:**
> - **Recommended on Windows (keytab-free SSPI):** Run the `sekid` Windows
>   Service as `CORP\svc_seki` (or a gMSA) and omit `user`, `password`, and
>   `authenticator=krb5` from `sql_dsn` (e.g.
>   `sqlserver://sql01.corp.example.com:1433?database=TimeAccess&encrypt=true&TrustServerCertificate=true`).
>   Both MSSQL (`winsspi`) and Active Directory GSS-SEAL LDAP (`sAMAccountName`
>   enrichment via `github.com/otuschhoff/adkit`) automatically authenticate
>   using the service account's Windows LSA Kerberos ticket store with **zero
>   keytab files on disk**.
> - **Keytab / Linux mode (`authenticator=krb5`):** Powered by
>   `github.com/otuschhoff/adkit` with AD-aware DNS SRV DC/KDC discovery and
>   keytab principal inference by default, so **no external `krb5.ini` or
>   `krb5.conf` file is required**. Pass
>   `krb5-configfile=C:/ProgramData/seki/krb5.ini` in `sql_dsn` only if you need
>   custom KDC/realm overrides.
>
> **Standalone `mode: "inmem"`:** You can set `mode: "inmem"` directly in
> `C:\ProgramData\seki\bridge.yaml` without duplicating `seki:` — both
> `sekid.exe` and `sekictl.exe` automatically inject `-c seki.yaml`.

### 2.2 Run Read-Only Parity Verification (`debug pcap re-encode` & `debug diff-sync`)
Verify 100% byte-for-byte UDP decode/re-encode parity and line-for-line staging
& booking-parser parity against the live SQL Server:

```powershell
# 1. Verify every captured UDP :30464 frame round-trips byte-for-byte
& "C:\Program Files\seki\sekictl.exe" debug pcap re-encode -f "C:\Temp\termproto.pcapng"

# 2. Compare live SQL seki generation against legacy staging files & archived bookings
& "C:\Program Files\seki\sekictl.exe" --offline `
  -c "C:\ProgramData\seki\seki.yaml" `
  --bridge-config "C:\ProgramData\seki\bridge.yaml" `
  debug diff-sync `
  --send-rec "C:\Terminaldaten\SEND.REC" `
  --zutritt-dir "C:\Terminaldaten" `
  --pcap "C:\Temp\termproto.pcapng"
```

### 2.3 Optional Live Mirror Shadow Run (`--read-only-terminals`)
If your switch supports a SPAN/port-mirror to a staging host (Windows or Linux),
run `sekid` in strictly passive mode for 24–72 hours:

```powershell
& "C:\Program Files\seki\sekid.exe" `
  --foreground `
  --read-only-terminals `
  -c "C:\ProgramData\seki\seki.yaml" `
  --bridge-config "C:\ProgramData\seki\bridge.yaml"
```

Enable raw I/O recording and audit trails in `seki.yaml` (`recording.enabled: true`,
`audit.config_enabled: true`, `audit.terminal_enabled: true`) and confirm zero
decode errors, zero `udp_dropped_packets`, and clean SQL/AD badge enrichment via
`sekictl.exe badge list`.

---

## 3. Phase 2 — Single-Terminal Off-Hours Canary Cutover

Move **one** non-critical standalone terminal (e.g., a single time-attendance
terminal during off-hours) onto `sekid.exe` first:

1. **Isolate the canary terminal** (either deploy `sekid.exe` on a secondary
   host IP and point that single controller's server IP to it, or use a spare
   bench controller).
2. **Start `sekid.exe` with live raw UDP recording enabled:**
   ```powershell
   & "C:\Program Files\seki\sekictl.exe" debug record config --enable
   & "C:\Program Files\seki\sekictl.exe" monitor --level info
   ```
3. **Run the 8-Point Hardware Verification Checklist:**
   - [ ] **Cold power-cycle / reconnect:** Controller sends `ConfigRequest` (`0x0001`), receives `ConfigData` (`0x0002`, matching `BPS`, `Mode = 0x7B`, `InterfaceType`, `Flags`, `PollTimeout`), and resumes with `Seq = 1` `Status` → `LivePulse` (`0x0000`). Confirm `ConfigRequests = 1` and `Configured = true` in `sekictl.exe terminal show <id>`.
   - [ ] **Non-destructive probe:** `sekictl.exe check terminal <id>` returns `0x0003` (`AckStatusOK`) and reports `ProgramNumber`.
   - [ ] **Live badge swipe:** Swipe a test badge; confirm `DataEightAck` (`0x0009`) in `sekictl.exe debug record show` and verify the resulting row in `TimeAccess` (`dbo.ZUTRITTSDATEN` or `dbo.BUCHUNGSDATEI`) has the exact expected `PENR` and `ZDB` (`-1` granted / `0` denied).
   - [ ] **Live badge grant & revoke:** Queue a test badge update in `TimeAccess`, trigger sync (`sekictl.exe db sync`), and verify the physical reader unlocks after `Y0` + `Y9` and denies after `Y1` + `Y9`.
   - [ ] **Clock sync (`U1`):** Verify controller display clock updates cleanly on sync.
   - [ ] **DST sync (`>3E01`):** Verify `sekictl.exe audit changes` logs `T8 → [>8E01] → >3E01... → >9` with `0x0003` ACKs.
   - [ ] **SQL outage resilience:** Temporarily block SQL port `1433` in Windows Firewall, swipe a test badge, verify `sekictl.exe db health` reports `BufferedPending = 1`, unblock port `1433`, and verify automatic FIFO replay (`BufferedPending = 0`, row persisted once in SQL).
   - [ ] **Graceful service restart:** Stop and start `sekid`; confirm `T1` (`Offline`) is sent cleanly on shutdown and the controller reconnects immediately on startup.
4. **Disable verbose raw recording** once verified (`sekictl.exe debug record config --disable`) or keep bounded retention (`max_bytes: 50MB`).

### Instant Rollback (< 60 Seconds)
If any issue occurs during canary or full cutover:
1. Capture a redacted incident bundle **before** stopping `sekid`:
   ```powershell
   & "C:\Program Files\seki\sekictl.exe" debug bundle --out "C:\Temp\seki-incident.tar.gz"
   ```
2. Stop the `sekid` Windows Service (`Stop-Service sekid`) and re-enable/start
   the legacy service (or repoint the canary terminal's server IP). Because
   `sekid` withholds `DataEightAck` on persistence failure and spools swipes to
   `timeaccess_bookings.spool` during SQL outages, no acknowledged swipe is lost.

---

## 4. Phase 3 — Production Windows Service Cutover

Register `sekid.exe` as a Windows Service running under `CORP\svc_seki`:

```powershell
sc.exe create sekid `
  binPath= "`"C:\Program Files\seki\sekid.exe`" -c `"C:\ProgramData\seki\seki.yaml`" --bridge-config `"C:\ProgramData\seki\bridge.yaml`"" `
  start= auto `
  DisplayName= "Seki TermProto Access-Control Daemon"

sc.exe description sekid "Pure-Go TermProto UDP :30464 daemon and SQL TimeAccess bridge"
sc.exe failure sekid reset= 86400 actions= restart/5000/restart/15000/restart/30000
```

Configure the service account (`CORP\svc_seki` or gMSA) in `services.msc` (or
`sc.exe config sekid obj= "CORP\svc_seki"`), ensure Windows Defender Firewall
allows inbound/outbound **UDP `30464`** strictly from your controller sutimeterms:

```powershell
New-NetFirewallRule -DisplayName "Seki TermProto UDP 30464" `
  -Direction Inbound -Protocol UDP -LocalPort 30464 `
  -RemoteAddress 192.0.2.0/24,198.51.100.0/24 `
  -Action Allow
```

Cutover sequence during a maintenance window:
1. Stop and disable the legacy TermProto service **and** legacy LegacyBridge service (confirm UDP `30464` and TCP `3005` are free via `Get-NetUDPEndpoint -LocalPort 30464` and `Get-NetTCPConnection -LocalPort 3005 -State Listen`). Note that `sekid.exe` with `--bridge-config` automatically checks local Windows services and TCP `:3005` at startup and refuses to start if a conflicting LegacyBridge is still running (override only if intentional via `--allow-legacy-conflict`).
2. Start `sekid` (`Start-Service sekid`). Physical controllers do **not** require a reboot or automatic reset on cutover — `sekid` immediately echoes their live sequence numbers on `Status` → `LivePulse` and `DataEight` → `DataEightAck`. If any controller ever needs a clean remote resync (for example after changing serial `ConfigData` settings), run `sekictl.exe terminal reset <id>` to send a 4-byte `BlockReset` (`0x0003`) on demand.
3. Verify all controllers report `Online = true` within one heartbeat cycle:
   ```powershell
   & "C:\Program Files\seki\sekictl.exe" check preflight
   & "C:\Program Files\seki\sekictl.exe" terminal list
   ```
4. Monitor live events for 15–30 minutes (`sekictl.exe monitor --level warn`)
   and confirm InfluxDB v2 telemetry (`nacks`, `config_requests`,
   `consecutive_timeouts`, `last_ack_rtt_ms`, `udp_dropped_packets`,
   `buffer_pending_bookings`) is flowing into your dashboards/alerts.

### Safe Cutover Modes & Post-Mortem Logging

`sekid` supports three runtime-switchable outbound operating modes (`terminal_mode` in `seki.yaml` or `--terminal-mode` on `sekid`):

- **`read-only`**: Receives live terminal `Status` / `DataEight` swipes (echoes `LivePulse` / `DataEightAck` and persists swipes to SQL) while suppressing all outbound controller writes and SQL `FLAGS`/`AUSWEISWARTESCHLANGE` polling.
- **`manual-confirm`**: Same outbound safety as `read-only` by default, except any outbound provisioning sync, clock/DST update, commit, or terminal reset is staged into the **Pending Changes** queue with its exact raw TermProto wire records. Operators can inspect every record and approve or reject it via `sekictl pending list|show|approve|reject` or the `sekiweb` **Pending Changes** view.
- **`active`**: Autonomous live operation.

Switch modes live without restarting `sekid` or dropping controller sessions:
```powershell
& "C:\Program Files\seki\sekictl.exe" mode set manual-confirm
& "C:\Program Files\seki\sekictl.exe" pending list
& "C:\Program Files\seki\sekictl.exe" pending show chg-1 --raw
& "C:\Program Files\seki\sekictl.exe" pending approve chg-1 --note "verified badge update"
```

For full post-mortem capture during cutover, enable raw UDP capture and all three daily NDJSON audit streams (config changes, terminal events, and parameterized SQL query telemetry) in `seki.yaml` or at runtime without restarting:
```powershell
& "C:\Program Files\seki\sekictl.exe" debug record config --enable
& "C:\Program Files\seki\sekictl.exe" audit config --config-enable --terminal-enable --sql-enable
& "C:\Program Files\seki\sekictl.exe" audit sql --limit 50
```

---

## Optional: Installing `sekiweb.exe` as a Windows Service

`sekiweb.exe` runs as an independent Windows Service communicating with `sekid.exe` over `\\.\pipe\sekid` so browser HTTPS traffic remains isolated from the UDP `:30464` terminal daemon:

```powershell
# 1. Generate and validate configuration (configure TLS cert/key and Entra OIDC or AD SPNEGO)
& "C:\Program Files\seki\sekiweb.exe" init-config --out "C:\ProgramData\seki\sekiweb.yaml"
& "C:\Program Files\seki\sekiweb.exe" validate-config --config "C:\ProgramData\seki\sekiweb.yaml"

# 2. Grant sekiweb's dedicated unprivileged service account access to sekid's Windows Named Pipe
#    by passing --control-allow-account "CORP\svc_sekiweb" to sekid.exe, and run sekiweb.exe
#    under CORP\svc_sekiweb (zero local admin or SQL privileges):
sc.exe create sekiweb binPath= "`"C:\Program Files\seki\sekiweb.exe`" --config `"C:\ProgramData\seki\sekiweb.yaml`"" start= auto obj= "CORP\svc_sekiweb" depend= sekid
sc.exe description sekiweb "Seki Admin Web Console (HTTPS BFF)"
Start-Service sekiweb
```

If using Active Directory Kerberos SSO (`auth.mode: spnego` or `oidc+spnego`), register the HTTP SPN on the dedicated `CORP\svc_sekiweb` service account (`setspn -S HTTP/seki.corp.example.com CORP\svc_sekiweb`) and restrict `C:\ProgramData\seki\http_sekiweb.keytab` and `sekiweb.key` strictly to `SYSTEM`, `Administrators`, and `CORP\svc_sekiweb` (unreadable by `CORP\svc_seki`).
