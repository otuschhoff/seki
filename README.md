<p align="center">
  <img src="./docs/assets/seki-logo.svg" alt="seki logo (関)" width="96" height="96" />
</p>

# `seki` (関)

Pure-Go (`CGO_ENABLED=0`) service, CLI, and composable library for managing door access-control and time-attendance terminals. Speaks a TermProto-compatible UDP DataBlock protocol (`UDP 30464`) and provides modular adapters to interact with popular adjacent services such as TimeAccess.

See [PROTOCOL.md](PROTOCOL.md) for the complete wire-level specification (`UDP :30464` TermProto-compatible DataBlocks & commands, `TCP :3001` Helper XML, `TCP :3005` UTF-16BE booking push, and staging/audit file encodings).

## Architecture (Composable Library + Unified `seki` Multicall Binary)

- **Unified multicall binary (`cmd/seki`):** Consolidates the service daemon, optional embedded HTTPS admin UI, and management CLI into a single static binary (`seki` / `seki.exe`). Supports Linux `systemd` (`Type=notify` + watchdog) and native Windows Service (`golang.org/x/sys/windows/svc`), OS logging (Windows Event Log / journald), separate RFC 5424 syslog (`udp`, `tcp`, `unix`), local management IPC (Unix socket `/run/seki/sekid.sock` or Windows Named Pipe `\\.\pipe\sekid`), and optional integrated TimeAccess SQL adapter (`--bridge-config`) with durable offline catch-up buffering (`BufferedStore`):
  - `seki serve [--config ...] [--bridge-config ...] [--web-config ...]` — runs the TermProto daemon, SQL bridge, modular `TimeEngine`, Control IPC, and (when `--web-config` is supplied) the embedded HTTPS `sekiweb` console in-process.
  - `seki web [init-config|validate-config]` — runs the web console standalone or manages its configuration.
  - `seki <subcommand>` — runs all management CLI commands (`badge`, `group`, `terminal`, `door`, `orders`, `pending`, `mode`, `jobs`, `db`, `config`, `check`, `audit`, `monitor`, `debug`) with `github.com/otuschhoff/tblx` table rendering and CSV/JSON/XLSX/JSONL/HTML exports.
  - **Symlink / hardlink aliases:** Invoking `seki` via a symlink or NTFS hardlink named `sekid(.exe)`, `sekiweb(.exe)`, or `sekictl(.exe)` dispatches automatically via `argv[0]`. *(On Windows, prefer file symlinks over hardlinks if you use rename-before-replace upgrades.)*
- **Modular `TimeEngine` (`adapters/timeaccess/engine`):** Eight independently toggleable SQL time-attendance & workflow components — **all disabled by default** — each with per-component `enabled`, `dry_run` shadow mode, independent schedules (`interval`, `daily_times`, `window_start`/`window_end`, `weekdays`), manual on-demand triggers, dedicated `slog` component logger + `log_level` override, panic recovery, and a bounded 50-run history ring (`seki jobs list|enable|disable|config|run|history` and `sekiweb` **Engine Jobs**):
  - `pc_clock` (`dbo.STEMPELUNGEN` poller + validation + `dbo.STEMPELFEHLER`), `day_calc` (`BUCHUNGEN`/`BUPAUSEN`/`TAGESPLAENE`/`RUNDUNGEN` with in-run rule caching & `ARBEITSPLAENE` fallback), `tariff_calc` (`TARIFEINSTELLUNGEN` + `TARIFLOGIK` DSL → `ZEITKONTENWERTE`, preserving manual monthly `ZWM` overrides & dirty-row persistence), `target_check` (nightly target-time backfill, holiday sync, and table deduplication/pruning), `portal_workflow` (`ANTRAEGE` & `BUCHUNGSANTRAEGE`), `digest_mailer` (authenticated mail delivery via `github.com/otuschhoff/ztmail` supporting Kerberos SASL GSSAPI and mTLS/EXTERNAL with race-safe per-ID queue deletion), `badge_export` (atomic CSV export), and `sync_trigger` (`FLAGS 5555/5556` & `AUSWEISWARTESCHLANGE`).
- **Root library (`package seki`):** Composable `seki.Daemon` with functional options (`WithLogger`, `WithReadOnly`, `WithTerminalMode`, `WithBookingSink`, `WithAppPush`, `WithHelperServer`, `WithInfluxDB`, `WithShutdownTimeout`), direct native methods (`SendBatches`, `BroadcastCommit`, `SyncDateTime`, `SyncDST`), and LegacyBridge methods (`SubmitOrder`, `ReadOrderStatus`).
- **Reusable subpackages:**
  - `termproto` — Exact big-endian TermProto-compatible UDP `DataBlock` codec (`Decode`/`Encode`/`EncodeTo`), per-terminal actor goroutines, direct controller-parallel `SendBatches`/`SyncDateTime`/`SyncDST`/`BroadcastCommit`, and graceful `Offline`-mode shutdown.
  - `adapters/timeaccess` & `adapters/timeaccess/engine` — TimeAccess SQL store, crash-safe `BufferedStore`, direct native `InMemoryTransport`, LegacyBridge `NetworkTransport`, and the 8 modular `TimeEngine` components.
  - `control` — Local HTTP+JSON management IPC server & client (Unix domain socket on Linux/macOS, ACL-restricted Windows Named Pipe on Windows) + live NDJSON event streaming (`seki monitor`).
  - `recorder`, `audit` — Rotating, storage-bounded raw UDP I/O recording and persistent daily UTC audit trails (`config`, `terminal`, `sql`, `bridge`).
  - `web` — Embedded Svelte 5 SPA + HTTPS BFF with SPNEGO/OIDC authentication, RBAC, CSRF protection, and SSE live streaming.
  - `logging` — Console/journald, Windows Event Log, and separate RFC 5424 syslog `slog.Handler`.
  - `influx` — Optional pure-Go InfluxDB v2 Line Protocol HTTP sender (`/api/v2/write`, token via `influxdb.token` or `SEKI_INFLUX_TOKEN`).
  - `orders`, `helperxml`, `apppush` — LegacyBridge-compatible staging and stream protocols (`TCP :3001` UTF-16BE Helper XML with peer-IP allowlist, `TCP :3005` UTF-16BE booking push + spool, `SEND.REC`/`PARA.rec`/`ZUTRITT.*` splitter & order store).
  - `config`, `charset`, `pcapverify`, `sim` — Config/INI import, ISO-8859-1/DIN 66003/UTF-16 codecs, `.pcap`/`.pcapng` verifier, and UDP terminal simulator.

## Embedding as a Go Library

```go
cfg, err := config.Load("seki.json")
// ...
daemon, err := seki.New(cfg,
    seki.WithLogger(logger),
    seki.WithAppPush(false),       // direct Go BookingSink without TCP :3005 or stream*.booking spool
    seki.WithHelperServer(false),  // direct Go SendBatches/SyncDateTime/SyncDST without TCP :3001
    seki.WithInfluxDB(false),      // optional InfluxDB v2 metrics push (controlled via cfg.InfluxDB)
    seki.WithBookingSink(func(ctx context.Context, ev termproto.BookingEvent) error {
        // Persist live terminal swipes in-process before DataEightAck
        return myStore.SaveBooking(ctx, ev)
    }),
)
// ...
if err := daemon.Run(ctx); err != nil {
    return err
}
```

## Quick Start

```bash
# Run tests with race detector
make test

# Build static Linux & Windows unified seki binaries
make build

# Generate & validate default STREAM01 config (JSON or YAML)
./bin/seki config init --out seki.yaml
./bin/seki config validate --config seki.yaml

# Verify captured UDP 30464 traffic byte-for-byte
./bin/seki debug pcap re-encode --file capture.pcapng --port 30464

# Run unified daemon + embedded HTTPS web UI in foreground
./bin/seki serve -f --config seki.yaml --bridge-config timeaccess.yaml --web-config sekiweb.yaml --terminal-mode manual-confirm

# Inspect & control modular TimeEngine components (all disabled by default)
./bin/seki jobs list
./bin/seki jobs run day_calc --dry-run
./bin/seki jobs enable tariff_calc --dry-run
./bin/seki jobs history tariff_calc

# Inspect live daemon, terminals, TimeAccess DB health, and real-time events via sekictl
./bin/sekictl check daemon
./bin/sekictl monitor --history 20 --level info
./bin/sekictl terminal list --output-csv=terminals.csv --output-xlsx=terminals.xlsx
./bin/sekictl terminal show 0100
./bin/sekictl terminal add --name "Side Door" --ip 192.0.2.105 --gid 0 --did 5 --model "TimeTerm-9300" --color "#34d399"
./bin/sekictl terminal modify 0005 --color "#fb7185"
./bin/sekictl terminal modify 0005 --disable
./bin/sekictl terminal delete 0005
./bin/sekictl terminal reload
./bin/sekictl door list
./bin/sekictl door show 0001
./bin/sekictl door add --controller 0000 --did 5 --name "Server Room" --access
./bin/sekictl door modify 0005 --disable
./bin/sekictl door delete 0005
./bin/sekictl door reload
./bin/sekictl badge list
./bin/sekictl group list
./bin/sekictl group show 7
./bin/sekictl group add --name "Night Contractors"
./bin/sekictl group disable 7
./bin/sekictl group enable 7
./bin/sekictl group rule list 7
./bin/sekictl group rule add 7 --door 0103 --from 06:00 --to 21:00 --days Mon-Fri
./bin/sekictl db config
./bin/sekictl db health
```

## Running as a `systemd` Service (Linux)

`sekid` natively supports `systemd` `Type=notify` (`READY=1`, `WATCHDOG=1`, `STOPPING=1`) and creates `/run/seki/sekid.sock` via `RuntimeDirectory=seki`.

```bash
# 1. Create dedicated system user and install binaries
sudo useradd --system --no-create-home --shell /usr/sbin/nologin seki
sudo install -m 0755 bin/sekid /usr/local/bin/sekid
sudo install -m 0755 bin/sekictl /usr/local/bin/sekictl
sudo install -d -o seki -g seki -m 0750 /etc/seki /var/lib/seki

# 2. Generate and customize /etc/seki/seki.json (set data_dir="/var/lib/seki")
sudo /usr/local/bin/sekictl config init --out /etc/seki/seki.json
sudo chown seki:seki /etc/seki/seki.json
sudo chmod 0640 /etc/seki/seki.json

# 3. Install and enable the hardened unit file
sudo install -m 0644 deploy/systemd/sekid.service /etc/systemd/system/sekid.service
sudo systemctl daemon-reload
sudo systemctl enable --now sekid.service

# 4. Inspect status via systemd or sekictl
sudo systemctl status sekid.service
sudo -u seki sekictl check daemon
sudo -u seki sekictl terminal list
```

## Least-Privilege SQL Server Grants (`TimeAccess`)

`sekid` and `sekictl` support passwordless Kerberos authentication (`authenticator=krb5` via `github.com/otuschhoff/adkit`, plus native Windows SSPI) and do **not** require `sysadmin` or `db_owner`. Grant only the exact table permissions needed:

```sql
USE [TimeAccess];

-- 1. Read-only AD group for sekictl operators (badge list, door list, check db)
CREATE USER [CORP\GG_SEKI_ReadOnly] FROM LOGIN [CORP\GG_SEKI_ReadOnly];
GRANT SELECT ON dbo.TERMINALS       TO [CORP\GG_SEKI_ReadOnly];
GRANT SELECT ON dbo.PERSONAL        TO [CORP\GG_SEKI_ReadOnly];
GRANT SELECT ON dbo.FIRMEN          TO [CORP\GG_SEKI_ReadOnly];
GRANT SELECT ON dbo.WEBBENUTZER     TO [CORP\GG_SEKI_ReadOnly];
GRANT SELECT ON dbo.ZUTRITT         TO [CORP\GG_SEKI_ReadOnly];
GRANT SELECT ON dbo.ZUTRITTSGRUPPEN TO [CORP\GG_SEKI_ReadOnly];

-- 2. Dedicated sekid service account (Kerberos keytab / gMSA)
CREATE USER [CORP\svc_seki] FROM LOGIN [CORP\svc_seki];
GRANT SELECT ON dbo.TERMINALS            TO [CORP\svc_seki];
GRANT SELECT ON dbo.PERSONAL             TO [CORP\svc_seki];
GRANT SELECT ON dbo.WEBBENUTZER          TO [CORP\svc_seki];
GRANT SELECT ON dbo.ZUTRITT              TO [CORP\svc_seki];
GRANT SELECT ON dbo.ZUTRITTSGRUPPEN      TO [CORP\svc_seki];
GRANT SELECT ON dbo.FLAGS                TO [CORP\svc_seki];
GRANT UPDATE ON dbo.FLAGS                TO [CORP\svc_seki];
GRANT SELECT ON dbo.AUSWEISWARTESCHLANGE TO [CORP\svc_seki];
GRANT DELETE ON dbo.AUSWEISWARTESCHLANGE TO [CORP\svc_seki];
GRANT INSERT ON dbo.BUCHUNGSDATEI        TO [CORP\svc_seki];
GRANT SELECT, INSERT, UPDATE ON dbo.BUZEITEN TO [CORP\svc_seki];
GRANT SELECT, INSERT, UPDATE ON dbo.TARIFBEARBEITUNGEN TO [CORP\svc_seki];
GRANT INSERT ON dbo.ZUTRITTSDATEN        TO [CORP\svc_seki];
GRANT INSERT ON dbo.EREIGNIS             TO [CORP\svc_seki];
```

## Diagnostics, Telemetry & Incident Triage

- **Zero-restart live triage:**
  ```bash
  # Live structured event stream & non-destructive T8 hardware probes
  sekictl monitor --level warn
  sekictl check preflight
  sekictl check terminal

  # Temporarily capture raw UDP :30464 frames without restarting sekid
  sekictl debug record config --enable
  sekictl debug record show --limit 50
  sekictl debug record config --disable

  # Export a 0600 PII-redacted diagnostic .tar.gz bundle (live IPC or --offline)
  sekictl debug bundle --out seki-incident.tar.gz
  ```
- **InfluxDB v2 telemetry & recommended alerting thresholds:**
  - `seki_terminal`: `online`, `configured`, `packets_in`, `packets_out`, `retransmits`, `bookings_total`, `nacks` (`0x0004`), `config_requests` (reboots), `consecutive_timeouts`, `last_ack_rtt_ms`, and `last_seen_age_s`.
  - `seki_daemon`: `udp_dropped_packets`, `orders_total`, `orders_failed`, `bookings_spooled`, `bookings_pushed`, `bookings_filtered`, `bookings_push_errors`, `buffer_pending_bookings`, and `buffer_replayed_total`.
  - Recommended alerts: active terminal `last_seen_age_s > 2 * alive_timeout` (critical); `buffer_pending_bookings > 0` sustained `> 5m` (critical); `udp_dropped_packets` delta `> 0` (critical); `nacks`, `consecutive_timeouts`, or `config_requests` bursts (warning).
- **Fuzzing & Differential Verification:** Run `make fuzz` (override duration with `make fuzz FUZZ_TIME=30s`) to fuzz all 6 wire and file parsers (`termproto`, `helperxml`, `pcapverify`, `adapters/timeaccess`, `charset`, `config`). See [docs/differential-fuzzing.md](docs/differential-fuzzing.md) for the sidecar oracle protocol and documented intentional safety divergences when fuzzing against an external reference implementation.
- **Windows Production Cutover:** See [docs/windows-cutover.md](docs/windows-cutover.md) for Windows Service SCM setup, `pktmon` passive shadow validation, single-terminal canary cutover checklist, and <60-second rollback steps.

## Web Admin Console (`sekiweb`)

`cmd/sekiweb` is a standalone HTTPS backend-for-frontend (BFF) binary that embeds the Svelte 5 admin SPA (`web/frontend/`) and proxies authenticated admin/viewer requests to `sekid` over the local control socket (`/run/seki/sekid.sock`) or Windows Named Pipe (`\\.\pipe\sekid`). `sekid` itself never exposes HTTP on the network.

### Build & Local Verification

```bash
# Install dependencies, run svelte-check + Vitest, build dist/, and embed into bin/sekiweb
make web-install web-check web-test web-build build-sekiweb

# Generate and validate starter config
./bin/sekiweb init-config --out /etc/seki/sekiweb.yaml
./bin/sekiweb validate-config --config /etc/seki/sekiweb.yaml
```

### Authentication & RBAC

- **Entra ID (OIDC Auth Code + PKCE):** Register a confidential web app in Entra ID with redirect URI `https://seki.corp.example.com/auth/oidc/callback`, define App Roles (`seki.admin`, `seki.viewer`), assign security groups to those roles, and provide the client secret via the environment variable referenced in `auth.oidc.client_secret_env` (default `SEKIWEB_OIDC_CLIENT_SECRET`).
- **Active Directory SSO (Kerberos / SPNEGO) & Automatic Keytab Rotation:** Provision a `0600` keytab containing the service account principal and `HTTP/seki.corp.example.com@CORP.EXAMPLE.COM`, configure `auth.spnego.keytab_file`, `service_principal`, `domain`, and full AD group DNs in `admin_groups` / `operator_groups` / `viewer_groups`. `sekiweb` verifies RFC 4559 / RFC 4178 SPNEGO `NegTokenInit` (including Microsoft legacy `MSKRB5` and standard `KRB5` OIDs, rejecting NTLM fail-closed), returns RFC 4178 mutual-auth `NegTokenResp` replies, enforces cross-request RFC 4120 §3.2.3 AP-REQ replay protection via `adkit`'s shared replay cache with automatic keytab hot-reload (`AutoReload: true`), and resolves nested AD group memberships via `LDAP_MATCHING_RULE_IN_CHAIN`. Enable `auth.keytab_rotation.enabled: true` (inheriting `keytab_file`, `domain`, and the SPNEGO SPN) for automatic RFC 3244 (`kpasswd`) principal password & keytab rotation via `adkit v0.10.1`, plus on-demand rotation via `seki web keytab rotate [--force]` or `POST /api/v1/auth/keytab-rotation/rotate`. Both `oidc` and `spnego` can run simultaneously with `auth.mode: oidc+spnego`.
- **Least-Privilege Roles:** `viewer` can inspect all objects, view live SSE events, and run non-destructive terminal probes; `admin` can create/edit/delete terminals, doors, access groups, and rules (persisted atomically by `sekid` with full actor attribution in the config audit trail), reset terminals, trigger SQL syncs, toggle audit/recording streams, and download redacted `.tar.gz` diagnostic bundles.

### Running `sekiweb` under Linux `systemd`

```bash
sudo install -m 0755 bin/sekiweb /usr/local/bin/sekiweb
sudo /usr/local/bin/sekiweb init-config --out /etc/seki/sekiweb.yaml
sudo chown seki:seki /etc/seki/sekiweb.yaml && sudo chmod 0640 /etc/seki/sekiweb.yaml
sudo install -m 0644 deploy/systemd/sekiweb.service /etc/systemd/system/sekiweb.service
sudo systemctl daemon-reload
sudo systemctl enable --now sekiweb.service
```
