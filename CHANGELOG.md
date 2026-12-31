# Changelog

All notable changes to `seki` are documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

## [0.7.0] - 2026-12-31

### Added
- **Unified `seki` multicall binary (`cmd/seki`):** Consolidated `sekid`, `sekiweb`, and `sekictl` into a single binary with `argv[0]` multicall dispatch (`sekid(.exe)` → `serve`, `sekiweb(.exe)` → `web`, `sekictl(.exe)` → CLI) and optional `--web-config` to run the HTTPS Admin Console in-process inside `seki serve`.
- **Modular `TimeEngine` background workers (`adapters/timeaccess/engine`, `control`, `cmd/seki`, `web`):**
  - Implemented 8 independently toggleable components (all disabled by default), each with dry-run shadow mode, independent schedules, manual triggers, component-scoped `slog` logging with runtime log-level overrides, and a 50-run history ring: `pc_clock`, `day_calc` (with `ARBEITSPLAENE` fallback, `TADG` auto-end, and bounded rule cache), `tariff_calc` (`TARIFLOGIK` DSL parser/evaluator + `ZEITKONTENWERTE` persistence preserving manual `ZWM` overrides), `target_check` (bulk `PERSONENKALENDER` holiday sync and table housekeeping), `portal_workflow` (`ANTRAEGE` & `BUCHUNGSANTRAEGE`), `digest_mailer` (zero-trust authenticated mail via `github.com/otuschhoff/ztmail` supporting Kerberos SASL GSSAPI and mTLS/EXTERNAL), `badge_export` (atomic CSV export), and `sync_trigger` (`FLAGS 5555/5556` & `AUSWEISWARTESCHLANGE`).
  - Exposed `/v1/jobs*` Control IPC endpoints, `seki jobs` CLI commands, `/api/v1/jobs*` BFF routes, and the **Operations → Engine Jobs** UI (`JobsView.svelte`).
- **Persistent terminal baseline, delta filtering & wave superseding (`baseline.go`, `pending.go`, `config`, `control`, `cmd/seki`, `web`):**
  - Added `<data_dir>/terminal_baseline.json` tracking per-terminal master (`Y0`/`Y1` keyed by badge), parameter (`>3p`/`>3lk`/`>3L`), and DST-year state across restarts, automatically updated on approved and active-mode transmissions and invalidated on `ResetTerminal`.
  - Filtered incoming `manual-confirm` HelperXML orders against baseline: drops unconfigured/disabled targets, auto-skips zero-diff `MasterRecordDownload`/`ParameterDownload`/`DaylightSavingTime` waves and commit-only `PARA.rec` (`>9`) orders (preserving `ReadOrderStatus` `StateFinishedOK`), stages minimal per-badge `Y0`/`Y1` + `Y9` deltas, classifies display balance-only `Y0` edits across `68`/`174`/`55`/`175`-char hardware layouts (with optional `pending_filter.ignore_balance_only` / `ignore_clock_sync`), supersedes duplicate unreviewed waves in place (`wave_count`), and adds `AcceptPendingBaseline` (`POST /v1/pending/{id}/baseline`, `sekictl pending baseline`, and **Accept as Baseline** + **Delta Assessment** card in `PendingView.svelte`).
- **Per-terminal badge colours across the GUI (`config`, `control`, `cmd/seki`, `web/frontend`):**
  - Added optional `#RRGGBB` `TerminalConfig.Color` (validated and normalized to lowercase, with `--color` on `seki terminal add|modify`) and a 11-colour collision-free automatic fallback palette (`terminalColor.ts`).
  - Added a **Badge Colour** picker (presets, custom colour input, Auto reset) in `TerminalModal.svelte` and rendered a small coloured rounded square (`TerminalSwatch.svelte`) in front of terminal names across `TerminalsView`, `DoorsView`, `AuditView`, `PendingView`, `UserTraceView`, `CommandPalette`, `DataTable`, and `MultiFilterPicker`.
- **Automatic ICMP + TermProto T8 terminal keepalive (`config`, `seki`):** Added configurable periodic ICMP and non-destructive TermProto T8 keepalive probing (`keepalive` config) to refresh L2/ARP state and wake idle controllers.
- **HelperXML peer allowlist, LegacyBridge audit stream & Audit Trail UX (`audit`, `helperxml`, `apppush`, `web/frontend`):**
  - Added `helper_allowed_ips` peer IP allowlist for `:3001` HelperXML and a persistent `bridge-YYYY-MM-DD.ndjson` audit stream logging separate `rx`/`tx` HelperXML, booking-push, and file-parse events.
  - Enriched the `sekiweb` **Audit Trail** (defaulting to Terminal stream) with clickable door/terminal/user links, rule-drift `Valid` indicator, From–Till timestamp date/time picker, grey monospace IDs, and bottom auto-scroll (`autoScrollBottom`).
  - Added custom `関` shield SVG branding to `sekiweb` and `README.md`, and supported read-only SQL inventory mounting when `app_push` forwards to a LegacyBridge.

### Changed
- **Authenticated digest mail (`adapters/timeaccess/engine`):** Replaced raw `net/smtp` and plaintext SMTP credential fields in `digest_mailer` with `github.com/otuschhoff/ztmail` `v0.7.2` (Kerberos SASL GSSAPI via keytab/ccache/Windows SSPI or explicit mTLS / SMTP AUTH EXTERNAL, reusing one AD/ztmail session per run).
- **Concurrency, panic recovery & conformity hardening (`adapters/timeaccess/engine`, `control`, `web`, `orders`):**
  - Hardened `TimeEngine` with panic recovery, 10-minute default run timeouts, `NotifyEvent` coalescing, PK-collision sequence retries (`retrySeqInsert`), idempotent `EnsureBookingDay`, fixed `ZEITKONTENWERTE` argument preallocation, and shared `AccessZDBValue` mapping.
  - Replaced per-flight stop-watcher goroutines in `control.Server` with a zero-goroutine `withStopTimeout` cancel registry, guarded `control.Server.recoverMiddleware` against double-writing committed streaming headers, matched `Config.Validate()` canonical IPv4/IPv6-mapped IP checks in terminal CRUD (`409 Conflict`), logged recovered SSE heartbeat panics, bounded non-`ReadSeeker` static asset fallbacks at 32 MiB, and exposed `DSTExtendedOverride` (`*bool`) with a 3-state **DST Format** selector in `TerminalModal.svelte` so UI edits never wipe explicit `dst_extended` overrides.

### Fixed
- **TimeAccess SQL & swipe parity (`adapters/timeaccess`):** Populated `ZDLNR` sequence, `ZDB` (`-1`, `3`, `4`, `1`, `9`, `10`), `ZDSUB=NULL`, `BUZEITEN` intervals, `B3`/`B4` `BDTEXT` formatting, dual-written `A0` access logs, `TARIFBEARBEITUNGEN` enqueueing, and `LoadReasonCodes` / `UpdateAccessPresence` / `InsertBookingError` / `IsDuplicateTimeBooking`.
- **Hybrid `manual-confirm` HelperXML & UI fixes (`seki`, `web/frontend`, `orders`):** Staged HelperXML `WriteOrder*` and `SendDataRecord` calls in `manual-confirm` mode and resolved staged/skipped IDs in `ReadOrderStatus` & `ListOrders`; resolved badge `access_group` by group ID (`ZGLNR`) before hardware code (`ZGBEZGR`); deflaked `TestWorkerSurvivesPanicAndTimeout` on Windows CI.

## [0.6.1] - 2026-12-29

### Added
- **Standalone `sekiweb` HTTPS Admin Web Console (`cmd/sekiweb`, `web/`, `web/auth/`, `web/frontend/`, `deploy/systemd/sekiweb.service`):**
  - Built the standalone Go HTTPS BFF + embedded Svelte 5 / Tailwind CSS v4 / TypeScript SPA talking to `sekid` over local IPC (Unix socket / Windows Named Pipe) with zero direct UDP or SQL privileges.
  - Added enterprise SSO authentication supporting OIDC (`Authorization Code + PKCE`) and RFC 4559 / RFC 4178 Active Directory Kerberos HTTP SPNEGO (`adkit v0.10.0` keytab verification, `NegTokenInit` `MSKRB5`/`KRB5` preference, fail-closed NTLM rejection, cross-session replay cache, and AD group RBAC mapping to `viewer` / `admin` roles), plus CSRF protection, strict CSP/HSTS headers, SSE live event streaming with reconnect deduplication, and redacted diagnostic bundle downloads (`POST /api/v1/debug/bundle`).
  - Added atomic admin CRUD modals for Terminals, Doors, Access Groups, and Door Rules with `X-Seki-Actor` audit trail attribution (`control/server_config_crud.go`).
  - Built smart `DataTable` filtering, column show/hide/drag-reorder persisted in `localStorage`, server-side `POST /api/v1/export` (`tblx` CSV/JSON/Excel XLSX), resizable left/middle/right/bottom panes, Back/Forward navigation history (`Alt+Left`/`Alt+Right`), full-field Jump-to command palette (`Ctrl+K`), **Companies** view, cross-object navigation links, and **User Trace** visual 4-stage access-flow diagram with 24/7 rule formatting, expandable rule lists, and multi-select door/terminal/group filters.
- **Persistent, runtime-toggleable SQL query audit stream (`audit`, `config`, `adapters/timeaccess`, `control`, `cmd/sekid`, `cmd/sekictl`, `web`):**
  - Added daily `sql-YYYY-MM-DD.ndjson` query logging (`audit.sql_enabled`) with lock-free `atomic.Pointer` `MSSQLStore.SetSQLTracer` covering all SQL operations, parameterized query templates, elapsed milliseconds, row counts, and sanitized errors.
  - Exposed `GET /v1/audit/sql-entries`, `POST /v1/audit/config` (`sql_enabled`), `sekictl audit sql` (`--op`, `--errors-only`), `sekictl audit config --sql-enable/--sql-disable`, and the **SQL Stream** tab + runtime toggle in `sekiweb`.
- **Three-state `terminal_mode` & Pending Changes queue (`config`, `termproto`, `seki`, `adapters/timeaccess`, `control`, `cmd/sekid`, `cmd/sekictl`, `web`):**
  - Added `active`, `manual-confirm`, and `read-only` outbound operating modes (`terminal_mode` / `--terminal-mode`) with atomic runtime switching (`GET/POST /v1/mode`, `sekictl mode`, and `sekiweb` Admin mode switcher with explicit `ACTIVE` confirmation modal) and dynamic `timeaccess.Bridge` poll gating.
  - Added a bounded, race-safe `PendingChange` staging queue in `manual-confirm` mode capturing exact raw TermProto wire records per target address across full/partial TimeAccess syncs, commits, clock/DST updates, records, and terminal resets, with double-approve `409 Conflict` guards, read-only fail-closed protection, actor-attributed audit logging, `sekictl pending [list|show|approve|reject]`, and the `sekiweb` **Pending Changes** review & approval UI.
- **Least-privilege Windows Named Pipe ACLs (`control`, `cmd/sekid`):** Added `--control-allow-account` to grant specific unprivileged service accounts access to `\\.\pipe\sekid` without requiring `LocalSystem` or local administrator privileges.

### Changed
- **Shared bundle packaging, OIDC/SPNEGO hardening & performance (`internal/bundle`, `web`, `web/auth`, `control`, `web/frontend`):**
  - Extracted shared redacted `.tar.gz` bundle building into `internal/bundle`, enforced clean RFC 6454 `external_url`, RFC 8414 §3.3 discovery issuer/HTTPS validation, OIDC Core §3.1.3.7 `azp` enforcement, safe RSA JWK exponent bounds, detached singleflight discovery contexts, earliest-expiry cache eviction, `409 Conflict` CRUD update checks, single-pass `tblx` JSON export encoding, `O(1)` group resolver, single-pass `DataTable` rendering, and SSE/Windows Service panic recovery.

### Fixed
- **Windows Named Pipe SDDL & AD/read-only production fixes (`control`, `adapters/timeaccess`, `web/auth`, `web/frontend`):**
  - Replaced `CREATOR OWNER` (`CO`) with the process's explicit token user SID (`GetTokenUser()`) in Windows Named Pipe SDDL so unprivileged service accounts accept pipe connections without `STATUS_ACCESS_DENIED`.
  - Raised `ADGroupAuthorizer` `SearchUsers` `MaxEntries` to accommodate multi-partition AD search referrals, suppressed SQL `FLAGS`/badge-queue polling and `SyncNow` in `read-only` mode, and fixed Svelte `each_key_duplicate` errors on duplicate `"0"` badge members.

## [0.6.0] - 2026-12-29

### Added
- **Windows runtime hardening, `adkit v0.9.0` migration, LegacyBridge conflict guard & `terminal reset` (`cmd/sekid`, `cmd/sekictl`, `termproto`, `control`, `adapters/timeaccess`):**
  - Migrated all Active Directory LDAP, Kerberos, DC/KDC discovery, domain inference, SPN building/canonicalization, user correlation, TTL/singleflight caching, and Windows SSPI authentication in `adapters/timeaccess` to `github.com/otuschhoff/adkit` (`v0.9.0`: `adcli.GSSAPIPool` + `GSSAPIExchange` + `GSSAPIInitiator` + `ClientConfig.Open` + auto credential/SSPI discovery, `adclient.BulkReadProfile` + `UserIndexCache` + cached/coalesced `BaseDN`/`SearchUsers`, `addns.CanonicalizeSPN`, `directory.UserIndex`, `hostinfo.ResolveDomain`, `kerberos.BuildServiceSPN` + `NormalizePrincipalAndRealm` + `SSPISupported`, `kerberos/keytab`, `schema`), removing all direct `gokrb5`, `go-ldap`, and `sspi` dependencies from `seki` while adding MS-TDS SPN validation (IPv6 bracketing, zone IDs, loopback hostname, port `<= 65535`), 3-state `kdcLookupMode` with fail-closed `krb5-dnslookupkdc=false`, `DialTimeout` clamping, shared `KRB5_CLIENT_KTNAME` support, lock-free KDC I/O with instant `Free()` cancellation, and explicit `krb5-configfile=` static-KDC overrides.
  - Added `timeaccess.LoadConfigWithSeki` so standalone `bridge.yaml` files work with `mode: "inmem"` alongside `-c seki.yaml`, and updated Windows Server 2019 `pktmon` syntax in `docs/windows-cutover.md`.
  - Embedded `time/tzdata` in `sekid` and `sekictl` so IANA timezones (e.g. `Europe/Berlin`) work out of the box on Windows Server without `ZONEINFO`, and disabled Windows UDP `SIO_UDP_CONNRESET` (`WSAECONNRESET` 10054) in `termproto/socket_windows.go` to prevent read-error log floods when a terminal is offline.
  - Added local LegacyBridge startup conflict detection (`cmd/sekid/conflict_check*.go`) refusing startup with `--bridge-config` when a running local LegacyBridge Windows service, interactive Windows process (`CreateToolhelp32Snapshot`), Unix `/proc` process (excluding `os.Getpid()`), or active TCP `:3005` booking listener is detected (with explicit `--allow-legacy-conflict` override and config-driven `conflict_processes`).
  - Persisted per-terminal `lastRecvSeq` atomically in `<data_dir>/terminal_seq.json` across `termproto.Engine` restarts (`termproto/seq_state.go`, auto-creating missing `DataDir`) so retried `DataEight` swipes across a restart window are ACKed without duplicating SQL bookings (requiring zero extra SQL `SELECT` grants), and added a defensive `DefaultUDPPort` fallback in `terminalActor.peerAddr()`.
  - Exposed `POST /v1/terminals/{id}/reset` (`control.Client.ResetTerminal`) and `sekictl terminal reset <id>`, serialized `terminalActor.SendReset` through the actor goroutine, cleared `lastSentSeq = 0` alongside `lastRecvSeq = 0` on reboot/reset, and refreshed `peerAddr()` on every `DataEleven` retry attempt.
- **Controller reset command & Windows cutover runbook (`termproto`, `seki`, `docs/windows-cutover.md`):**
  - Added `termproto.Engine.ResetTerminal` and `seki.Daemon.ResetTerminal` transmitting the 4-byte `BlockReset` (`0x0003`, `Seq=0`) frame to trigger an immediate controller `ConfigRequest` → `ConfigData` re-handshake (suppressed safely in read-only mode), plus `termproto` conformity tests for `BlockReset`, `FlagSubtermSupport` `ConfigData` ranges, and interleaved full-duplex `DataEight` handling during in-flight `DataEleven` commands.
  - Added [docs/windows-cutover.md](docs/windows-cutover.md) covering Windows Service SCM deployment, least-privilege ACLs, `pktmon` passive shadow validation, single-terminal canary checklist, and rollback steps.
- **Differential verification guide (`docs/differential-fuzzing.md`):** Documented the persistent `stdin`/`stdout` sidecar oracle protocol for differential fuzzing against external TermProto reference implementations and cataloged all intentional wire/security divergences enforced by `termproto.TestDifferentialEdgeCaseConformity`.
- **Operational visibility, health-gated watchdog & redacted incident bundles (`termproto`, `orders`, `influx`, `control`, `adapters/timeaccess`, `internal/sdnotify`, `cmd/sekid`, `cmd/sekictl`):**
  - Added `Nacks` (`0x0004`), `ConfigRequests` (reboot counter), `ConsecutiveTimeouts`, and `LastAckRTTMs` to `termproto.TerminalHealth` and `control.TerminalInfo` (`sekictl terminal show`).
  - Exported `nacks`, `config_requests`, `consecutive_timeouts`, `last_ack_rtt_ms`, `last_seen_age_s`, `udp_dropped_packets` (via `orders.Manager.DroppedPackets()`), and TimeAccess catch-up `buffer_pending_bookings`/`buffer_replayed_total` (`influx.Sender.SetBufferMetrics`, `Daemon.SetBufferMetrics`, `BufferedStore.BufferMetrics`) in InfluxDB v2 Line Protocol.
  - Added `sdnotify.StartWatchdogWithCheck` and wired `sekid` to gate `systemd` `WATCHDOG=1` pings on live daemon responsiveness.
  - Added `sekictl debug bundle` (`--out`, `--limit`, `--redact-pii=true` by default) to atomically write a `0600` `.tar.gz` diagnostic archive across live IPC or `--offline` mode (`cmd/sekictl/cmd_debug_bundle_test.go`).
- **Native Go fuzzing, CI matrix & fault-injection/mock-SQL suites (`.github/workflows/ci.yml`, `Makefile`):**
  - Added 6 native Go `testing.F` fuzz suites (`termproto/fuzz_test.go`, `helperxml/fuzz_test.go`, `pcapverify/fuzz_test.go`, `adapters/timeaccess/fuzz_test.go`, `charset/fuzz_test.go`, `config/fuzz_test.go`) and `make fuzz`.
  - Upgraded `.github/workflows/ci.yml` to run full-repository `golangci-lint-report run ./...`, `govulncheck ./...`, Windows CI tests (`windows-latest`), and fuzz smoke tests.
  - Added pure-stdlib mock `database/sql/driver` tests for `MSSQLStore` (`adapters/timeaccess/store_mssql_conformity_test.go`) and end-to-end fault-injection/visibility tests (`chaos_conformity_test.go`).
- **PCAP/PCAPNG format & link-layer conformity (`pcapverify`):** Added big-endian PCAPNG Section Header Block byte-order switching, 32-bit block-alignment and trailing-length validation, Interface Description Block (`0x00000001`) + Simple Packet Block (`0x00000003`) parsing, Linux SLL (`113`, `tcpdump -i any`) / SLL2 (`276`), BSD loopback (`DLT_NULL`), raw IPv4/IPv6, stacked 802.1Q/802.1ad QinQ VLANs, IPv6 UDP, and expanded `pcapverify/verify_test.go`.
- **Simulator `LocalAddr` & lifecycle tests (`sim`):** Added `Terminal.LocalAddr()`, thread-safe idempotent `Start`/`Stop`, and expanded `sim/terminal_test.go`.
- **GitHub Actions CI & zero-lint repository policy (`.github/workflows/ci.yml`, `.golangci.yml`):** Added automated CI running custom `golangci-lint-report` (with `nilaway`, `gocognit: 20`, `godoclint`, `godot`, `contextcheck`, `containedctx`, `noctx`, `dupl`, `goconst`, `mnd`, `gosec`, `sloglint`, and `wrapcheck`), race-checked tests (`-race -shuffle=on`), and cross-platform builds — achieving **0 lint issues across all 19 repository packages**.
- **Order execution timeouts, coalescing & zero-copy splitting (`orders`):** Added `Manager.SetOrderTimeout` per-order deadlines, coalescing of redundant pending `DateTimeWrite`/`DaylightSavingTime` orders, NACK storm error capping (`maxBatchSampleErrors = 5`), and zero-copy `orders.SplitBytes`.
- **Explicit lifecycle sentinel errors (`termproto`, `helperxml`):** Exported `ErrEngineStarted`, `ErrEngineStopped`, `ErrEngineNotStarted`, `ErrServerStarted`, and `ErrServerStopped` to guard repeated start/stop transitions cleanly.
- **Multi-word badge search (`cmd/sekictl`):** Added `"First Last"` and `"Last First"` full-name matching to `sekictl badge list --search` and updated `--search` help text to document `sAMAccountName` matching.
- **Protocol, safety & changelog conformity test suites:** Added `termproto/conformity_test.go`, `termproto/actor_conformity_test.go`, `adapters/timeaccess/conformity_test.go`, `orders/executor_conformity_test.go`, `helperxml/conformity_test.go`, `apppush/spool_conformity_test.go`, `config/conformity_test.go`, `control/conformity_test.go`, `cmd/sekictl/cli_conformity_test.go`, `cmd/sekictl/cmd_badge_test.go` (100% coverage on `cmd_badge.go`), and `changelog_test.go`.

### Changed
- **Clean-room package & config naming and Node 24 CI (`termproto`, `adapters/timeaccess`, `config`, `charset`, `.github/workflows/ci.yml`):**
  - Standardized package, flag, and config naming (`termproto/`, `adapters/timeaccess/`, `config/stream_ini.go`, `charset.DIN66003`, `--bridge-config`, `SEKI_BRIDGE_CONFIG`, `TIMEACCESS_SQL_DSN`) and moved site/legacy identifiers (`audit_file_prefix`, `wide_name_terminal_types`, `conflict_processes`) into `timeaccess.Config`.
  - Upgraded GitHub Actions CI (`actions/checkout` v7 / `actions/setup-go` v7, SHA-pinned) off Node 20 to Node 24 and added full Windows Named Pipe + root-relative path CI test coverage.
- **CLI deduplication & cognitive-complexity decomposition (`cmd/sekictl`):**
  - Unified badge/user table schemas, row builders, and toning across `badge list`, `door show --show-users`, and `group show` into `badgeDirectoryColumns` and `buildBadgeDirectoryRow` (with typed `badgeFilterOpts`).
  - Unified 10× repeated CRUD save/reload/print flows into `saveAndReloadConfig`, unified `audit status` and `debug record status` into generic `newStatusCmd[T]`, deduplicated `audit` subcommands and table renderers, removed global candidate slices in `offline.go`, and decomposed complex commands below cognitive complexity 20.
- **Allocation hygiene & zero-global cleanup (`influx`, `config`, `control`, `termproto`, `helperxml`, `apppush`, `logging`, `charset`, `seki`, `adapters/timeaccess`, `cmd/sekictl`):**
  - Replaced global `strings.NewReplacer` escapers in `influx` with zero-alloc `appendEscapedInflux`, `ParseDayMask` map with a zero-alloc switch, 34 `control` error maps with `writeErrorJSON`, `helperxml` marshaling copies with `strings.Builder` + `xml.NewEncoder`, `Packet.GroupAndDeviceID` string allocs with a byte helper, `charset` UTF-16 writes with `binary.AppendUint16`, and `EmployeeNo` search with stack-buffered `bytes.Contains`.
  - Moved all `sync.Pool` instances onto owning structs (`Trail`, `Recorder`, `Sender`, `Engine`, `Server`), deduplicated `seki.Daemon` reload diffing (`diffConfigSlice[K, V]`, `closeStorage`), shared `termproto.BuildDSTFollowupRecords`, and eliminated remaining mutable package globals (`syslogFacilities`, `din66003`, `quotedRequiredKeys`, `bridgeACK16`/`NAK16`, `requiredBridgeTables`).
- **Context control & lifecycle synchronization (`termproto`, `control`, `helperxml`, `seki`, `cmd/sekid`, `adapters/timeaccess`):**
  - Eliminated `containedctx` (`sendRequest` `Done`/`Err` accessors and removed `Engine.runCtx`), synchronized `Engine.conn` via `atomic.Pointer[net.UDPConn]` and `helperxml.Server` lifecycle via `RWMutex`, and switched `control`/`helperxml` listeners to context-aware `net.ListenConfig.Listen`.
  - Propagated shutdown contexts via `context.WithoutCancel(ctx)`, upgraded `NetworkTransport.handleBookingConn` shutdown to `conn.SetDeadline(time.Now())`, and decomposed high-complexity functions across `config`, `control`, `termproto`, and `adapters/timeaccess` below cognitive complexity 20.

### Fixed
- **Daemon lifecycle, reload race & PCAP/simulator correctness (`seki`, `pcapverify`, `sim`):**
  - Fixed `termproto.terminalActor.sendConfigData` so controllers with `FlagSubtermSupport` (`0x10`) emit their own master `DID..DID` in the 56-byte `ConfigData` wire frame while preserving full `DeviceRangeStart..DeviceRangeEnd` sub-terminal address routing (matching live hardware reconnect captures byte-for-byte).
  - Rejected truncated 5-byte `BlockConfigRequest` / `BlockEncConfigRequest` frames in `termproto.DecodeTo` with `ErrInvalidLength` (surfaced by differential fuzzing) and added `TestDifferentialEdgeCaseConformity` covering all wire boundaries.
  - Closed recorder and audit trail file handles via `closeStorage()` on `Daemon.Start` UDP bind failures, serialized `Daemon.ReloadTerminals` with `reloadMu` to prevent engine-vs-config races, deep-copied `*bool` pointers in `Daemon.Config()`, and clarified `WithAppPush` documentation.
  - Clamped IPv4 packet bounds to `Total Length` (ignoring trailing Ethernet padding), skipped non-initial IPv4 fragments in `pcapverify`, replaced `os.Stat`+`os.ReadFile` with TOCTOU-free `io.LimitReader`, and switched `verifyAndDecode` to stack-buffered `termproto.DecodeTo`/`EncodeTo`.
  - Synchronized `sim.Terminal` `Start`/`Stop` state transitions under `t.mu` and deduplicated bounded history shifting with `appendBounded[T]`.
- **TermProto `ConfigData` (`0x0002`) wire encoding, `0x0004` NACK retries & 4-step legacy DST sync (`termproto`, `config`, `orders`):**
  - Added `termproto.EncodeConfigBPS` / `DecodeConfigBPS` (`38400..300` → wire enum `0..7`) and `termproto.EncodeConfigMode` enforcing mandatory `ModeBase = 0x03` (`Mode7E1 = 123 / 0x7B`), and extended `config.ImportStreamINI` for serial and subterminal settings.
  - Retried `DataEleven` frames up to `max_retries` on `AckStatusNACK` (`0x0004`) while preserving trailing `>9` commits, and added `<addr> >8E01` DST readback for legacy 14-char `[660]` controllers.
- **TermProto post-reboot sequence reset & request/reload races (`termproto`):** Reset `terminalActor.lastRecvSeq = 0` on inbound `BlockConfigRequest` so a terminal's first post-reboot `Seq=1` `DataEight` booking is never falsely dropped as a duplicate, short-circuited already-canceled queued `SendRecord` requests before allocating sequence numbers, normalized reloaded terminal IPs via `netip.Addr.Unmap()`, and fixed `SyncDST` abort handling on concurrently removed terminals.
- **TimeAccess booking parsing, archive replay, `SEND.REC`/`ZUTRITT.*` & audit parser parity (`adapters/timeaccess`, `audit`, `cmd/sekictl`):**
  - Fixed off-by-one `DefaultBookingLayout().BadgePos` (`27` → `26`, len `5`), mapped non-`'0'` `ErrorByte` on `A0` swipes to `ZDB = 0`, classified `A* sa`/`sb` and `b0` frames as `BookingKindStatus`, added `timeaccess.NormalizeArchivedBooking` for `bookings_*.dat` hour-tens decoding, and aligned `audit.ParseOutboundCommand` / `ParseInboundRecord`.
  - Joined `ZUTRITTSGRUPPEN.ZGBEZGR` with 7-digit master badges, `TESTAMM`/`TECOM='Netz'` filtering, `PETERMINAL` `Y0`/`Y1` routing, per-controller `Y0` templates, 134-char hex `>3p` (`EncodeWeekdayHolidayHex`, `EncodeSpecialFlagsHex`, `EncodeDoorBitmaskHex`), profile `99` sentinel, `>3lk`, and `>3L01..04` (100% parity on `ZUTRITT.0`, `.256`, `.1290`, `.1536`).
- **Helper XML charset, entity unescaping, GID/DID validation & TCP framing (`helperxml`):**
  - Added ISO-8859-1/Windows-1252/UTF-16 declaration support, UTF-8 BOM stripping, Latin-1 high-byte normalization, and `xml:",chardata"` entity unescaping.
  - Enforced strict `[0..63]` `parseTermProtoID` and `<Order>` > `<HelperCommand>` > INI precedence without silent wildcard fallback, wired inline `<Order Data="..."/>`, filtered `ReadOrdersExecuted` to terminal states, fixed XML 1.0 quote-aware `>` and multi-occurrence prefix-collision framing in `isCompleteHelperFrame`, fixed `flushFrame` buffer aliasing across `buf.Reset()`, hardened UTF-16BE BOM/whitespace detection, and added nil-controller/panic recovery guards.
- **Order executor targeting & panic safety (`orders`):** Fixed partial-wildcard `(GID, DID)` filtering in `targetAddresses`, replaced substring `isMaster` checks with explicit `orderTypeMasterRecord`, tracked dynamic `RecordsTotal`, and widened panic recovery across the full `executeOrder` lifecycle.
- **Config, Control IPC & badge CLI filtering/toning (`config`, `control`, `cmd/sekictl`):**
  - Fixed `config.ParseDayMask` rejecting comma-only specs, caught dangling YAML aliases and empty YAML documents cleanly (`nilnil`), canonicalized terminal IP dedup via `Unmap()`, and fixed `eventLogHandler.WithAttrs`/`WithGroup` attribute ordering in `control/events.go`.
  - Fixed SQL-padded `--badge` and numeric `--group` matching via shared `canonicalNumericID` (including `--group 0` matching `"00"` without matching `""`), trimmed SQL padding in `formatBadgeGroupLabel`, enforced assigned+active filtering for `--active-only` with `--all`, restricted `ToneWarning` to active *assigned* badges without `ADUsername`, and corrected CLI help strings (`0..63` IDs, `123` / `0x7B` default mode).
- **Cross-cutting audit hardening across protocol, lifecycle, durability & conformity (`termproto`, `adapters/timeaccess`, `apppush`, `orders`, `control`, `config`, `logging`, `influx`, `sim`, `internal/fsutil`, `internal/sdnotify`, `cmd/sekid`, `cmd/sekictl`):**
  - Enforced `MaxPacketLen` (`512` B) fail-closed in `termproto.DecodeTo`, matched `NetworkTransport` TCP `:3005` control frames positionally (`<-c`, `<-e`, `<2B-addr>0S7`) to prevent silent booking loss, and parsed `BUCHUNGSDATEI.BDAUS` badge IDs as exact non-negative `int64` instead of lossy `float64`.
  - Rejected impossible calendar dates (e.g. Feb 30, Apr 31, month 99) in `timeaccess.ParseBooking`, fixed `BufferedStore` restart `countPendingFromFile` to reuse `readBoundedBufferLine` across leading oversized spool lines, and synced parent directories on Unix after `fsutil.AtomicWriteFile` renames.
  - Eliminated `Start`/`Stop` `WaitGroup` and cancellation races across `apppush.Client`, `orders.Manager`, `sim.Terminal`, and `timeaccess.NetworkTransport`; defaulted zero `OrderPollTimeout` to `30s` and cleared `InMemoryTransport.daemon` on `Stop()`; guarded Windows SCM `SERVICE_RUNNING` after `SERVICE_STOP_PENDING`.
  - Fixed `log/slog.Handler` `WithAttrs`/`WithGroup` scoping in `SyslogHandler` and `winEventLogHandler`, avoided cancel-poisoned syslog reconnect cooldowns and offline SQL reader caching, propagated `control` probe-wave panics as HTTP `500`, rejected multi-document YAML streams, replaced `bufio.NewScanner` over in-memory strings with `strings.SplitSeq` in `config` and `orders`, and prevented empty InfluxDB Line Protocol tags on control-only inputs.
- **Static-analysis & resource-handling fixes (all packages):** Added `nilaway` guards, checked SQL `rows.Close()` and deferred `Close()` handles, eliminated `nilnil` returns, and completed exhaustive enum switches across all 19 packages.

### Security
- **Support-bundle credential redaction, strict IPC JSON & protocol input sanitization (`cmd/sekictl`, `control`, `apppush`, `logging`, `influx`, `internal/sdnotify`):**
  - Scrubbed URL userinfo passwords, ODBC/query `password`/`pwd`/`secret`/`token`/`apikey` values, and `Bearer` tokens unconditionally from `meta.json` errors in `sekictl debug bundle`, and replaced `Stat`+`ReadFile` in `cmd_debug_diff.go` with TOCTOU-free `io.LimitReader`.
  - Enforced strict single-object JSON decoding (`http.MaxBytesReader` `413`, `DisallowUnknownFields`, `io.EOF` trailing-data check) on `/v1/recording/config` and `/v1/audit/config`, verified `os.ModeSocket` before unlinking in Unix `cleanupIPC`, and bounded `apppush` ASCII replies to `1024` B.
  - Enforced RFC 5424 `PRINTUSASCII` and length limits on syslog `HOSTNAME`/`APP-NAME`, sanitized NUL bytes in syslog and `sd_notify` `STATUS=` payloads, and rejected control characters in InfluxDB API tokens and `audit_file_prefix`.
- **Kernel-enforced `os.OpenRoot` file containment (`audit`, `recorder`, `orders`):** Upgraded audit trail readers/rotators, raw UDP I/O recorders, and order audit file writes to `os.OpenRoot`, eliminating TOCTOU symlink races and path traversal (`gosec G304`).
- **Bounded spool/buffer reads & spool injection sanitization (`apppush`, `adapters/timeaccess`):** Replaced unbounded `ReadString`/`ReadBytes` calls with `readBoundedSpoolLine` (`maxSpoolLineBytes = 16 KiB`) and `readBoundedBufferLine` (`bufferScannerMaxBytes = 64 KiB`) so corrupt oversized lines cannot trigger OOM while preserving partial-EOF waits, persisted `.offset` resets on truncated startup reopens, and sanitized CR/LF/TAB characters in `apppush.appendSpool` to prevent spool-line injection.
- **XML smuggling, TCP line-splitting & integer-bounds hardening (`helperxml`, `adapters/timeaccess`, `termproto`, `charset`):** Rejected trailing XML tokens after `</HelperCommand>`, sanitized `\r`/`\n` in outbound `Answer.Message` to enforce single-line TCP `:3001` responses, and added explicit bounds checks on Kerberos GSSAPI HMAC lengths and `int→uint16`/`uint32`/`byte` conversions (`gosec G115`).

## [0.5.25] - 2026-12-21

### Added
- **Read-only legacy parity verification (`cmd/sekictl`, `pcapverify`):** Added `sekictl debug diff-sync` to compare reference staging/PCAP artifacts (`--send-rec`, `--zutritt-dir`, `--bookings`, `--pcap`) against live SQL `seki` output and `ParseBooking` without sending terminal packets or writing to SQL. Added single-pass `pcapverify.VerifyAndDecodeFile` / `VerifyAndDecodeBytes`.
- **Architecture & process diagrams (`docs/diagrams`):** Added SVG + PNG diagrams for Physical Access Control architecture and typical operational processes.

### Fixed
- **AD directory cache singleflight & panic recovery (`adapters/timeaccess`):** Coalesced concurrent AD LDAP lookups behind an `inFlight` gate with context-aware waiting, wrapped AD fetch calls in `recover()`, deduplicated Kerberos DSN parsing via shared `parseKrb5V9Login`, and named LDAP/SASL constants.

## [0.5.24] - 2026-12-21

### Added
- **Active Directory `sAMAccountName` enrichment (`adapters/timeaccess`, `cmd/sekictl`):** Added automatic Kerberos LDAPS/StartTLS (`_ldap._tcp.<realm>` SRV discovery, 5m cached index, 30s error backoff) AD user correlation in `MSSQLStore.LoadBadgeDirectory` reusing the existing `sql_dsn` Kerberos credentials. Matches TimeAccess login (`WBNAME`), email (`PEMAIL`), employee number (`PENR`), or unambiguous `(givenName, sn)` to a lowercased AD `sAMAccountName` (`ADUsername`), displayed in `badge list`, `door show --show-users`, and `group show` and searchable via `--search`.
- **Warning highlight & compact badge columns (`cmd/sekictl`):** Active badge rows with no matched AD `sAMAccountName` are highlighted yellow (`tblx.ToneWarning`); `Login` and `Email` columns are hidden by default and revealed with `-w, --wide`.

### Fixed
- **TimeAccess email column (`adapters/timeaccess`):** Read real email addresses from `dbo.PERSONAL.PEMAIL` (`varchar(255)`) instead of `dbo.WEBBENUTZER.WBEMAIL` (which is a `smallint` notification flag).

## [0.5.23] - 2026-12-21

### Changed
- **Hide unassigned badges (`BADGE = 0`) by default (`cmd/sekictl`):** `sekictl badge list` now hides employees without an assigned badge (`PEAUSWEIS = 0` or empty) by default and adds `-a, --all` to include them. Unassigned badges display as `-` (styled grey when `Active = false`) across `badge list`, `door show --show-users`, and `group show`.

## [0.5.22] - 2026-12-21

### Changed
- **Batched booking catch-up replay (`adapters/timeaccess`):** Replaced per-line file open, 64 KiB `bufio.Reader` allocation, and per-line offset `fsync` in `BufferedStore.DrainOnce` with 64-line batched reads (`readNextBufferedBatch`) and batch offset checkpointing (`advanceOffsetBatch`), flushing immediately on mid-batch SQL error, context cancellation, or EOF compaction.
- **Reduced control event & order store allocations (`control`, `orders`):** Pre-sized `eventLogHandler` attribute maps with `len(h.attrs) + r.NumAttrs()`, streamed NDJSON events directly via `json.NewEncoder`, extracted shared `parseAuditEntryQuery` for audit entry endpoints, and switched `orders.json` persistence to compact JSON.

### Fixed
- **Test-lint hygiene (`control`, `adapters/timeaccess`):** Replaced `!= context.Canceled` with `!errors.Is(serr, context.Canceled)` and checked the `(*InMemoryTransport)` type assertion in tests (`errorlint` & `forcetypeassert` = 0 issues across all packages).

## [0.5.21] - 2026-12-20

### Changed
- **Deduplicated control reload handlers (`control`):** Consolidated `handleReloadTerminals`, `handleReloadDoors`, and `handleReloadGroups` into a shared `handleReload` helper.

### Fixed
- **Serialized daemon config reloads (`cmd/sekid`):** Guarded `reloadAll` with a `sync.Mutex` so concurrent `/v1/{terminals,doors,groups}/reload` requests cannot interleave different config snapshots, and replaced its 11-value return signature with a typed `reloadSummary` struct.
- **Context-aware DNS & network I/O (`adapters/timeaccess`, `logging`):** Bounded Kerberos SPN CNAME lookup with a 3-second context timeout (`net.DefaultResolver.LookupCNAME`), switched TCP booking listener creation to `net.ListenConfig.Listen(ctx, ...)`, and threaded `ctx` into `SyslogHandler.dialLocked` via `net.Dialer.DialContext`.
- **Explicit cleanup error handling (`logging`):** Explicitly discarded `closeAll(closers)` on the syslog init unwind path.

## [0.5.20] - 2026-12-20

### Changed
- **Test loop-variable modernization (`termproto`, `charset`, `config`, `control`, `helperxml`):** Removed obsolete pre-Go-1.22 `tc := tc` / `i := i` loop copies (`copyloopvar` = 0 issues).

### Fixed
- **Generation-guarded DB read cache invalidation (`control`):** Added monotonic `dbReadCacheGen` on `control.Server` so `invalidateDBReadCache()` clears both cached entries and in-flight maps, preventing pre-reload/pre-sync SQL flights from repopulating stale snapshots into `dbReadCache`.
- **Actor RX pool drain on shutdown (`termproto`):** Drained unread `inboundDatagram` items from `terminalActor.inCh` on exit so pooled `rxPayloadPool` buffers are returned immediately.

## [0.5.19] - 2026-12-20

### Changed
- **Go 1.27.5 & tooling upgrade (`go.mod`, `.custom-gcl.yml`):**
  - Upgraded `go.mod` toolchain to `go 1.27.5` and `.custom-gcl.yml` to `golangci-lint` `v2.16.0` (with `nilaway` rebuilt for Go 1.27.5).
- **Short-TTL DB read cache & zero-alloc TermProto RX path (`control`, `termproto`):**
  - Added a 5-second TTL read cache inside `coalesceDBRead` for `GET /v1/db/{badges,doors,groups}`, invalidated on `POST /v1/db/sync` and `POST /v1/{terminals,doors,groups}/reload`.
  - Added `termproto.DecodeTo` and pooled `[MaxPacketLen]byte` RX buffers (`rxPayloadPool`) released cleanly on both inbound handling and ACK delivery paths.

### Fixed
- **Static analysis & correctness hardening (`cmd/sekictl`, `control`, `adapters/timeaccess`, `audit`, `helperxml`, `influx`, `recorder`, `pcapverify`, `config`, `seki.go`):**
  - Fixed `exitAfterDefer` in `cmd/sekictl/main.go` (`os.Exit(run())`) so `defer opts.close()` runs on error exits.
  - Replaced `context.Background()` with `context.WithoutCancel(r.Context())` in terminal probe waves (`G118`), checked all `sync.Pool.Get()` type assertions, wrapped errors with `%w`, placed `ctx` first in `callBookingSinkSafely` / `coalesceDBRead`, removed an ineffectual assignment in `adapters/timeaccess/record.go`, and resolved all `errorlint`, `forcetypeassert`, `gocritic`, `ineffassign`, `staticcheck`, and `nilaway` findings (0 issues).

## [0.5.18] - 2026-12-20

### Changed
- **Audit buffer pooling & CRUD deduplication (`audit`, `control`, `cmd/sekictl`):**
  - Pooled JSON encoder buffers (`auditBufPool`, 8 KiB cap) in `audit.Trail.RecordConfigChange` and `RecordTerminalEvent`.
  - Unified `control.ReloadResponse` (aliasing `TerminalReloadResponse`, `DoorReloadResponse`, `GroupReloadResponse`), removed trivial `maybeReloadLive*` wrappers, extracted `printCRUDResult` across all 13 `sekictl` CRUD handlers, and exported `control.DayMaskNoneLabel`.

### Fixed
- **Panic safety, type-safe DB coalescing & uniform SQL query guards (`control`, `adapters/timeaccess`, `sim`, `cmd/sekictl`):**
  - Made `coalesceDBRead[T any]` generic (eliminating unchecked type assertions), added panic-safe `runSafeDBRead` around all parallel SQL goroutines in `handleDBGroups` and `offlineReader.ListGroups`, coalesced `GET /v1/db/doors` via shared `dbFlightSQLTerminals`, and added outer panic recovery to `sim.Terminal.loop`.
  - Unified `s.db == nil` checks and default `sqlPingTimeout` deadlines via `MSSQLStore.queryCtx(ctx)` across all read and write SQL methods.

## [0.5.17] - 2026-12-20

### Changed
- **Performance, coalescing & code deduplication (`control`, `cmd/sekictl`, `config`, `audit`):**
  - Cached the opened SQL store and `dbo.TERMINALS` lookup across queries in `sekictl`'s `offlineReader` (closed via `PersistentPostRun` + `defer opts.close()`) and parallelized the 4 SQL reads in `offlineReader.ListGroups`.
  - Added panic-safe singleflight coalescing (`coalesceDBRead`) for concurrent `GET /v1/db/badges` and `GET /v1/db/groups` and parallelized the 4 SQL queries in `control.Server.handleDBGroups`.
  - Deduplicated CRUD save/reload/matching/formatting helpers (`saveEditedConfig`, generic `newReloadCmd`, `control.FindAccessGroup`, `accessGroupStateCell`, `companyLabel`) and promoted magic literals (`TEIndexStride`, `DayMask*`, `DefaultRuleFrom/To`, `DateLayoutISO`, `doorGroupBadgesColIdx`, `defaultReadLimit`/`maxReadLimit`).

### Fixed
- **Concurrency, panic recovery & query safety (`termproto`, `orders`, `adapters/timeaccess`, `cmd/sekictl`, `cmd/sekid`):**
  - Synchronized `termproto.Engine.Stop` with `actorsMu.Lock()` to prevent any concurrent `ReloadTerminals` from racing `e.wg.Add(1)` against `e.wg.Wait()`.
  - Added outer panic recovery to `orders.Manager` worker and backup scheduler goroutines, and propagated `cmd.Context()` into `sekictl debug simulate`.
  - Added consistent `s.db == nil` checks and `sqlPingTimeout` query bounds to `MSSQLStore.LoadActiveTerminals`, `LoadAccessRules`, `PopBadgeQueue`, and `PollAndClearFlag`.
  - Unified `sekid` reload callbacks (`reloadAll`) so terminal/door/group reloads always synchronize all config sections atomically, and preserved stricter existing config file permissions in `sekictl` `writeConfigOutput`.

## [0.5.16] - 2026-12-20

### Changed
- **Structural refactoring & separation of concerns (`config`, `control`, `termproto`, `audit`, `adapters/timeaccess`, `cmd/sekictl`):**
  - Split `config/config.go` into `config.go`, `access.go`, and `validate.go`.
  - Split `control/server.go` into `server.go`, `server_terminals.go`, and `server_db.go` (matching `server_record_audit.go`).
  - Split `termproto/engine.go` into `engine.go`, `engine_reload.go`, and `engine_batch.go`, and split `audit/audit.go` into `audit.go` and `reader.go`.
  - Split `adapters/timeaccess/store_mssql.go` into `store_mssql.go` and `store_mssql_schema.go`.
  - Reorganized `cmd/sekictl` into consistent per-command `cmd_*.go` files, extracted shared config/reload CRUD helpers into `crud_helpers.go`, and split `cli_test.go` / `cli_crud_test.go`.

## [0.5.15] - 2026-12-20

### Added
- **Badge directory enrichment & top-level `badge` group (`adapters/timeaccess`, `cmd/sekictl`):**
  - Moved `db badges` to `sekictl badge list` (aliases `badges`, `users`, `b`), muting inactive (`Active == false`) rows in grey.
  - Enriched `MSSQLStore.LoadBadgeDirectory` with schema-safe (`HAS_PERMS_BY_NAME`) lookups of company names (`dbo.FIRMEN.FINAME`) and access group names (`dbo.ZUTRITTSGRUPPEN.ZGNAME`).
- **Access Group & Rule management + live hot-reload (`adapters/timeaccess`, `config`, `seki.go`, `control`, `cmd/sekid`, `cmd/sekictl`):**
  - Added `MSSQLStore.LoadAccessGroups`, `ZUL01..ZUL16` sub-reader bitmask + `ZULFD` + `ZUGUELTIG` loading in `LoadAccessRules`, `config.AccessGroupConfig` / `config.AccessRuleConfig`, `control.BuildAccessGroups` (expanding `ZUL01..ZUL16` into individual enabled doors), `GET /v1/db/groups`, and `POST /v1/groups/reload`.
  - Added `sekictl group {list,show,add,modify,disable,enable,delete,reload}` and `sekictl group rule {list,show,add,modify,delete,reload}` with atomic YAML/JSON config persistence and live `sekid` hot-reload.
- **Door access-group & user visibility (`cmd/sekictl`, `control`):**
  - Extended `sekictl door show` to display all assigned access groups (direct, `ZUL01..ZUL16` sub-reader, and `32123` wildcard matches) with yellow `empty` badge indicators for empty groups (row muted in grey) and grey `-/<total>` when no badges are active, plus `--show-users` and `--active-only`.

### Fixed
- **Single offline fallback notice (`cmd/sekictl`):** Deduplicated `"note: sekid unreachable; falling back to offline/direct DB inspection"` across multi-query commands via `rootOpts.offlineFallbackNoted`.

## [0.5.14] - 2026-12-20

### Added
- **Door CRUD & live hot-reload (`config`, `seki.go`, `control`, `cmd/sekid`, `cmd/sekictl`):**
  - Added `config.DoorConfig` (`doors` list in `seki.yaml`/`seki.json`) merged with TimeAccess SQL `dbo.TERMINALS` in `control.BuildDoorMappings` (supporting explicit doors and SQL metadata overrides).
  - Added `seki.Daemon.ReloadDoors`, `POST /v1/doors/reload` (`control.DoorReloadResponse`, `Server.SetDoorReloader`, `Client.ReloadDoors`), and `sekid` wiring.
  - Renamed `doors` to the `door` command group (aliases `doors`, `d`) with `list`, `show`, `by-terminal`, `add`, `modify`, `delete`, and `reload` subcommands matching `terminal`.

### Changed
- **CLI Checks & Debugging restructuring (`cmd/sekictl`, `README.md`):**
  - Grouped `audit`, `check`, `debug`, and `monitor` under **Checks & Debugging Commands** and renamed `Daemon & Monitoring Commands` to **Daemon Commands**.
  - Moved top-level `ping` to `check daemon` (aliases `ping`, `d`) and required an explicit subcommand under `check` (`preflight` [alias `all`], `daemon`, `terminal`, `db`, `influx`).
  - Flattened `debug terminal simulate` → `debug simulate` (alias `sim`) and moved raw I/O recording under `debug record` (alias `rec`).
  - Consolidated `enable`/`disable`/`set-max-size` into `debug record config` and `audit config`, renamed segment listing to `files` (aliases `list`, `ls`), and removed redundant `audit show` in favor of `audit changes` and `audit bookings`.

## [0.5.13] - 2026-12-20

### Added
- **Terminal CRUD & live hot-reload (`termproto`, `seki.go`, `control`, `cmd/sekid`, `cmd/sekictl`):**
  - Added `termproto.Engine.ReloadTerminals` and `seki.Daemon.ReloadTerminals` to hot-reload terminal actors without restarting the UDP listener or interrupting unchanged terminals.
  - Added `POST /v1/terminals/reload` (`control.TerminalReloadResponse`, `Server.SetTerminalReloader`, `Client.ReloadTerminals`) wired in `sekid` to reload terminals from the active config file.
  - Added `sekictl terminal add`, `terminal modify <id|name|addr|ip>`, `terminal delete <id|name|addr|ip>`, and `terminal reload` with atomic YAML/JSON config persistence, full validation, and automatic live `sekid` hot-reload (with `--no-reload` and offline fallback).
- **Config auto-discovery & visual status styling (`cmd/sekictl`, `control`):**
  - Auto-discover `seki.{yaml,yml,json}` and sibling `timeaccess.{yaml,yml,json}` (CWD → `./local/` → `/etc/seki/`) when `sekid` is unreachable, including config-only fallback for `sekictl doors`.
  - Enabled TTY-aware `tblx` color output (`NO_COLOR` / `TERM=dumb` compliant): green/red `ACCESS` badges in `doors` and muted grey rows for inactive doors (`!Active` / disabled controller) and disabled terminals in `terminal list`.

### Changed
- **CLI command group rename (`cmd/sekictl`):** Renamed `terminals` to `terminal` (aliases `term`, `t`) with subcommands `list`, `show`, `add`, `modify`, `delete`, and `reload`.
- **Config defaults (`config`):** Exported `(*Config).ApplyDefaults()` and defaulted omitted `device_range_start`/`device_range_end` to `did` when `did > 0`.

## [0.5.12] - 2026-12-20

### Changed
- **Native `gokrb5/v9` credential acquisition with keytab preference (`adapters/timeaccess`, `deploy/systemd`, `README.md`):**
  - Updated `adapters/timeaccess/krb5_auth.go` to use native `github.com/otuschhoff/gokrb5/v9` resolvers (`krbconfig.Load`/`LoadDefault`, `keytab.ResolveName`/`Load`/`LoadDefaultClient`/`LoadDefault`, `credentials.LoadCCache`, `client.NewFromDefaultCCache`), supporting keytab, credential cache, and username/password methods while preferring keytab and inferring principal/realm from keytab entries when omitted.
  - Updated default `timeaccess.Config.SQLDSN` and `deploy/systemd/sekid.service` to use the dedicated least-privilege `CORP\svc_seki` keytab (`/etc/seki/svc_seki.keytab`, `KRB5_CLIENT_KTNAME`/`KRB5_KTNAME`), added `*.keytab` to `.gitignore`, and documented least-privilege T-SQL grants in `README.md`.

### Fixed
- **SQL schema check alignment (`adapters/timeaccess/store_mssql.go`):** Updated `VerifySchema` to require `SELECT, UPDATE` (instead of `SELECT, DELETE`) on `dbo.FLAGS` to match `PollAndClearFlag` and pass cleanly under strictly least-privileged `CORP\svc_seki` grants.

## [0.5.11] - 2026-12-20

### Added
- **Kerberos SQL authentication via `github.com/otuschhoff/gokrb5/v9` (`adapters/timeaccess/krb5_auth.go`, `go.mod`):**
  - Registered a custom `go-mssqldb` `"krb5"` `IntegratedAuthenticator` powered by `github.com/otuschhoff/gokrb5/v9` (`v9.7.12`), supporting credential caches (`KRB5CCNAME`/`krb5-credcachefile`), keytabs, and password auth without pulling in legacy `jcmturner/gokrb5/v8`.

### Fixed
- **Live `stream01.ini` & `TimeAccess` alignment (`config`, `control`, `adapters/timeaccess`, `cmd/sekictl`):**
  - Added UTF-16BE/UTF-16LE BOM decoding and `NETWORKADAPTER_<ip>` resolution (with authoritative adapter `SubterminalSupportEnabled`/`SubterminalsRange`) in `config.ImportStreamINI`.
  - Fixed `control.BuildDoorMappings` so standalone terminals (`DeviceRange=0..0`) no longer emit a phantom `DID=0` door, and added regression coverage in `TestBuildDoorMappingsBidirectional`.
  - Aligned `MSSQLStore.VerifySchema` (`dbo.PERSONAL`, `dbo.ZUTRITT`, `dbo.ZUTRITTSGRUPPEN`) and `MSSQLStore.LoadBadgeDirectory` (`PERSONAL.PEVNAME`, `WEBBENUTZER.WBNAME`/`WBEMAIL` via `OUTER APPLY (SELECT TOP 1 ...)` with cached schema probing) to live `TimeAccess`, deduplicated `employeesToBadgeDirectory`, and fixed `--badge 0` filtering.

## [0.5.10] - 2026-12-19

### Added
- **Badge-to-user directory inspection (`adapters/timeaccess`, `control`, `cmd/sekid`, `cmd/sekictl`):**
  - Added schema-safe `MSSQLStore.LoadBadgeDirectory` (probing optional `PEVORNAME`, `PEEMAIL`, and `dbo.WEBBENUTZER.WBBENUTZER` columns via `COL_LENGTH`/`OBJECT_ID`), `GET /v1/db/badges`, offline support, and `sekictl db badges` (`--badge`, `--search`, `--group`, `--active-only`, `tblx` exports).
- **Bidirectional door ↔ terminal mapping (`control`, `cmd/sekid`, `cmd/sekictl`):**
  - Added `control.BuildDoorMappings` merging TimeAccess `dbo.TERMINALS` rows with `seki` physical controllers and RS-485 sub-terminal ranges, `GET /v1/db/doors`, offline support (including config-only fallback), and `sekictl doors [list|by-terminal|show]`.

## [0.5.9] - 2026-12-19

### Fixed
- **Canonical probe singleflight key & wave timeout (`control`):**
  - Keyed `handleProbeTerminals` singleflight by canonical resolved `TerminalID`(s) (or `"*"` for all) via `probeFlightKey`, preventing case-sensitive TermProto address collisions (`"A@"` vs `"a@"`) and coalescing different aliases for the same terminal.
  - Added `probeWaveTimeout` (`25s`, canceled on `s.stopCh`) so `> 32`-terminal probe batches are not starved by `terminalProbeTimeout` (`5s`), unified leader/follower waiting on the panic-safe flight goroutine, and added `TestProbeTerminalsCoalescingAndCaseSensitiveAddr`.

## [0.5.8] - 2026-12-19

### Fixed
- **Probe coalescing, panic safety, single-trip SQL check & capture limits (`control`, `termproto`, `influx`, `adapters/timeaccess`, `pcapverify`, `cmd/sekictl`):**
  - Added singleflight coalescing (`probeFlights`, detached via `context.WithoutCancel` + `terminalProbeTimeout`), per-goroutine panic recovery, and bounded concurrency (`maxProbeConcurrency = 32`) in `control.Server.handleProbeTerminals`.
  - Surfaced live hardware `ObservedProgram` from `SV` replies on `termproto.TerminalHealth` and preferred it in `TerminalInfoFromConfig` and terminal probe results.
  - Verified InfluxDB v2 bucket existence by decoding `/api/v2/buckets` JSON in `influx.CheckHealth` (preventing false positives on empty bucket lists) and deduplicated client construction via `buildInfluxClient`.
  - Consolidated `MSSQLStore.VerifySchema` from 18 sequential SQL queries into a single `VALUES` round-trip, added a 512 MiB safety cap (`maxCaptureFileBytes`) in `pcapverify`, and extracted named status constants in `cmd/sekictl/commands_check.go`.

## [0.5.7] - 2026-12-19

### Added
- **Readiness & diagnostic checks (`seki`, `control`, `adapters/timeaccess`, `influx`, `pcapverify`, `cmd/sekictl`):**
  - Added active non-destructive TermProto `T8` terminal reachability probing (`Daemon.ProbeTerminal`, `POST /v1/terminals/probe`, `sekictl check terminal [id]`) with passive fallback in read-only mode.
  - Added read-only SQL Server schema & permission verification (`MSSQLStore.VerifySchema` via `OBJECT_ID` + `HAS_PERMS_BY_NAME`, `sekictl check db`), InfluxDB v2 `/health` + bucket auth verification (`influx.CheckHealth`, `sekictl check influx`), all-in-one `sekictl check preflight`, and `pcapverify.DecodeFile`/`DecodeBytes` for `debug pcap decode` and `debug pcap encode`.

### Changed
- **Restructured `sekictl` CLI into `config`, `check`, and `debug` command trees (`cmd/sekictl`, `deploy/systemd/sekid.service`, `README.md`):**
  - Replaced flat commands (`init-config`, `import-ini`, `validate-config`, `verify-pcap`, `sim-terminal`) with structured groups: `config {init, import, validate, convert}`, `check {preflight, terminal, db, influx}`, and `debug {pcap {decode, encode, re-encode}, terminal simulate}`.

### Fixed
- **YAML parser hardening (`config`):** Merged AST validation and conversion into a single-pass `convertYAMLNode` enforcing depth (`32`) and node-budget (`50,000`) DoS limits, rejecting non-scalar YAML mapping keys, and unifying `DisallowUnknownFields()` across both JSON and YAML configs.

## [0.5.6] - 2026-12-19

### Added
- **YAML 1.2 configuration support with strict quoting validation (`config`, `adapters/timeaccess`, `cmd/sekid`, `cmd/sekictl`):**
  - Added `gopkg.in/yaml.v3` and `config.UnmarshalConfig` / `config.MarshalYAML` so `seki.json` / `seki.yaml` / `seki.yml` and `timeaccess.json` / `bridge.yaml` / `timeaccess.yml` are all supported transparently (including `#` comments).
  - Enforced AST-level quoting checks on YAML load rejecting unquoted scalars for notorious fields (`program_number`, `nightly_backup_time`, `sync_times`, `ip`, `host_ip`, `client_name`, `stream_name`, `streams`, `encoding`, `wire_encoding`, `line_separator`, `shutdown_operating_mode`, `blacklist`), duplicate YAML keys, and unknown fields.
  - Added `--format json|yaml` and `--out` auto-detection to `sekictl init-config` and `sekictl import-ini`, automatically double-quoting all notorious string fields in emitted YAML.

## [0.5.5] - 2026-12-19

### Fixed
- **Minor polish & resource cleanup (`adapters/timeaccess`, `cmd/sekictl`, `termproto`, `sim`):**
  - Combined `bookings_*.dat` audit line + CRLF into a single `WriteString` call with named `auditFileDateLayout`, and made `safePrefix` zero-allocation via `utf8.DecodeRuneInString`.
  - Closed IPC client transports (`defer cl.Close()`) and reused a single client instance across all mutating/streaming `sekictl` subcommands (`ping`, `db sync`, `monitor`, `record`, `audit`), and reused `defaultConfigFile` in `validate-config`.
  - Clarified `termproto.Engine.SyncDST` doc comment on `T8` / `IsDSTExtended` and logged UDP ACK write errors in `sim.Terminal`.

## [0.5.4] - 2026-12-19

### Fixed
- **Resilience, zero-reflection recording, symlink safety & lifecycle cleanup (`logging`, `recorder`, `audit`, `seki`, `config`, `control`, `apppush`, `adapters/timeaccess`, `cmd/sekid`, `cmd/sekictl`):**
  - Added a 5s reconnect cooldown (`syslogReconnectCooldown`) and shared connection state in `logging.SyslogHandler` so an unreachable TCP syslog sink cannot stall logging callers, plus named defaults.
  - Replaced per-packet `json.Marshal`/`hex.EncodeToString` in `recorder.Recorder.Record` with pooled (`recordLinePool`) direct byte formatting, and rejected symlinks in both `recorder` and `audit` file listing and single-file reads.
  - Added `Config.RecordingDir()`, `Config.AuditDir()`, `Config.OrdersPath()`, and `timeaccess.DefaultBufferFileName` to deduplicate daemon/CLI path resolution, replaced repeated cleanup in `seki.New` with a `defer` rollback guard, and added a defensive `len(line) == 0` guard in `BufferedStore.readNextBufferedLine`.
  - Added `control.Client.Close()`, direct single-terminal lookup in `control.Server.handleGetTerminal`, a 10s default SQL ping timeout in `sekid`'s `timeaccessDBProvider.DBHealth`, and drop accounting in `apppush.Client.HandleBooking`.

## [0.5.3] - 2026-12-19

### Fixed
- **Security, panic recovery, allocation & scalability hardening (`influx`, `recorder`, `audit`, `control`, `adapters/timeaccess`, `termproto`, `helperxml`, `cmd/sekictl`):**
  - Escaped backslashes (`\` → `\\`) in InfluxDB v2 Line Protocol tag values and measurement prefixes, precomputed static tags/prefix in `NewSender`, pooled payload buffers (`sync.Pool`), and replaced `fmt.Fprintf` with `strconv.AppendInt`/`AppendUint`.
  - Made `recorder.Recorder.Status()` and `audit.Trail.Status()` O(1) via incremental size/file-count tracking, logged file `Close()` errors on disable/rotate/write failures, deduplicated audit stream toggle logic, and added read-only directory inspection helpers (`ListFilesInDir`, `ReadEntriesFromDir`, `ReadConfigEntriesFromDir`, `ReadTerminalEntriesFromDir`, and `timeaccess.ReadBufferStats`).
  - Added structured `slog` panic-recovery middleware on `control.Server`, exported `control.TerminalInfoFromConfig`/`MatchTerminal` to deduplicate offline mapping, cached `seki.json` via `sync.Once` in `offlineReader`, added a 10s default SQL ping timeout in offline `db health`, and wired `root.Version` so `sekictl --version` works.
  - Bounded `termproto.Engine.Stop` per-terminal operating-mode shutdown fan-out (`maxShutdownConcurrency = 32`) and pooled `helperxml.Server.writeResponse` byte buffers.

## [0.5.2] - 2026-12-19

### Added
- **Offline inspection mode in `sekictl` (`cmd/sekictl`):**
  - Added global `--offline`, `-c`/`--config`, and `--bridge-config` flags with a shared `stateReader` interface so `terminals list|show`, `orders`, `record status|list|show`, `audit status|list|show|changes|bookings`, and `db config|health` work directly from disk/SQL when `sekid` is stopped.
  - Added automatic offline fallback (with stderr notice) when `--config` or `--bridge-config` is supplied and the `sekid` IPC socket is unreachable.
- **Optional InfluxDB v2 Line Protocol telemetry (`influx/`, `config`, `seki`, `deploy/systemd/sekid.service`):**
  - Added pure-Go `influx.Sender` pushing periodic `_terminal` and `_daemon` measurements to `<url>/api/v2/write` (with `SEKI_INFLUX_TOKEN` env override, `InsecureSkipVerify` warning, and cloned `http.DefaultTransport`), disabled by default unless `influx.url` is configured.

### Removed
- **Built-in HTTP observability listener (`observability/`):** Removed the `:9100` HTTP `/healthz` and `/metrics` listener so `sekid` exposes only UDP `:30464` and its local IPC socket/pipe (plus optional legacy TCP `:3001`).

## [0.5.1] - 2026-12-19

### Fixed
- **Recorder & audit hot-path performance, safety & error handling (`recorder`, `audit`, `termproto`, `seki`, `control`, `cmd/sekictl`):**
  - Moved retention scans in `recorder.Recorder` and `audit.Trail` from every packet/write to rotation boundaries and `SetMaxBytes` (eliminating O(N) directory scans on the hot path).
  - Protected actively open daily audit files from unlinking during `audit.Trail.SetMaxBytes`, checked `bufio.Scanner.Err()` in recording and audit readers, and extracted generic `readAuditEntries[T]` to deduplicate config/terminal audit reads.
  - Wrapped `termproto.Engine` `RawIOHook` and `ConfigAuditHook` calls in `recover()` helpers (`invokeRawIOHook`/`invokeConfigAuditHook`) and deduplicated 4-byte TermProto header parsing.
  - Validated `?limit=` query parameters on IPC entry endpoints, added `int64` overflow protection in `parseByteSize`, and propagated `rec.Close()`/`auditTrail.Close()` errors in `Daemon.Stop`.

## [0.5.0] - 2026-12-19

### Added
- **Rotating raw UDP I/O recorder (`recorder/`, `termproto`, `seki`, `control`, `cmd/sekictl`):**
  - Added `recorder.Recorder` capturing byte-for-byte inbound (`rx`) and outbound (`tx`) TermProto UDP datagrams in size-rotated NDJSON segment files (`rawio-YYYYMMDD-HHMMSSZ-NNNN.ndjson`) for post-mortem debugging and offline protocol replay, with automatic oldest-segment retirement when exceeding configurable `max_bytes`.
  - Added runtime IPC control (`/v1/recording/{status,config,files,entries}`) and `sekictl record status|enable|disable|set-max-size|list|show` with `tblx` tables and CSV/JSON/XLSX export.
- **Persistent authorization/config & terminal-event audit trails (`audit/`, `termproto`, `seki`, `control`, `cmd/sekictl`):**
  - Added `audit.Trail` maintaining two separate daily UTC NDJSON audit streams: `config-YYYY-MM-DD.ndjson` (badge authorizations `Y0`, revocations `Y1`, access rules `>3p`, clock/DST/mode/commit commands with terminal, badge, change type, ACK status, and UTC timestamp) and `terminal-YYYY-MM-DD.ndjson` (swipes, timelogs, and status events originating from terminals).
  - Added runtime IPC toggles & retention (`/v1/audit/{status,config,files,config-entries,terminal-entries}`) and `sekictl audit status|enable|disable|set-max-size|list|show|changes|bookings` with filtering and `tblx` exports.

### Fixed
- **Monitor & IPC hardening (`control/`, `cmd/sekictl`):** Switched `EventHub` to an O(1) circular ring buffer, guarded `Server.SetEventHub`/`EventHub()` under `s.mu`, used per-UID `$TMPDIR/seki-<uid>/sekid.sock` fallback to avoid shared `/tmp` collisions, propagated NDJSON decode errors in `Client.StreamEvents`, emitted a fallback JSON error event on marshal failure, and reused the key slice in `formatMonitorEvent`.

## [0.4.2] - 2026-12-19

### Added
- **Standalone foreground mode (`cmd/sekid`, `control/ipc_unix.go`):** Added `--foreground` / `-f` on `sekid` to run interactively without `systemd` or Windows Service hooks (defaulting to human-readable text logs on stderr), and added automatic non-root Unix socket resolution (`SEKI_CONTROL_SOCKET` → `/run/seki/sekid.sock` → `$XDG_RUNTIME_DIR/sekid.sock` → `$TMPDIR/sekid.sock`) so `sekid` and `sekictl` work out of the box during local tests.
- **Live event monitoring (`control/events.go`, `cmd/sekictl`):** Added `EventHub` (256-event history ring buffer, non-blocking fan-out, `slog.Handler` integration via `logging.Setup(..., extraHandlers...)`), `GET /v1/events` NDJSON streaming endpoint on the local IPC server, and `sekictl monitor` (`mon`/`events`) with `--history`, `--level`, `--component`, and `--json` flags.

## [0.4.1] - 2026-12-19

### Added
- **Direct native TimeAccess ↔ Terminal path (`termproto`, `seki`, `adapters/timeaccess`):** Added controller-parallel `SendBatches`, `BroadcastCommit`, `SyncDateTime`, `SyncDST`, `Addresses`, and `WithAppPush(bool)` on `termproto.Engine` / `seki.Daemon`, plus `DirectProvisioner` and native struct builders (`BuildMasterRecordBatches`, `BuildAccessRuleBatches`) so `sekid` drives terminals directly in memory with zero LegacyBridge staging-file, UTF-16LE, `orders.json`, or TCP `:3001`/`:3005` serdes (while retaining full legacy LegacyBridge protocol support in the library).

### Changed
- **Binary consolidation & cleanup (`Makefile`, `README.md`, `adapters/timeaccess`):** Removed the superseded `adapters/timeaccess/cmd/timeaccess-seki` binary and `deploy/systemd/timeaccess-seki.service` (keeping `sekid` + `sekictl` as the sole binary pair), deduplicated `fsutil.AtomicWriteFile` and `record.go` builders (`BuildSendRec` / `BuildZutrittFiles`), updated `MSSQLStore.refreshBadgeCache` to incrementally refresh/warm instead of clearing on every sync, and updated `README.md`.

### Fixed
- **Concurrency, logging, DST & safety hardening (`adapters/timeaccess`, `logging`, `termproto`, `cmd/sekid`, `control`):**
  - Split `BufferedStore` `fileMu` from `replayMu` so slow SQL replays never block live booking appends, re-stated before spool compaction, kept `appendFile` open across appends, and made `StartReplay`/`StopReplay` idempotent.
  - Sanitized CR/LF in RFC 5424 syslog output, added recursive `slog.KindGroup` formatting, shared `appendFormattedAttrs` across `syslog` and Windows Event Log, and logged a warning when OS logging falls back.
  - Ensured `termproto.Engine.SyncDST` sends `T8` before evaluating `IsDSTExtended(addr)`, propagated `--read-only-terminals` into `sekid`'s embedded `InMemoryTransport`, set `slog.SetDefault` for `systemd` watchdog logs, and added nil-daemon and pre-header JSON marshal guards in `control.Server`.

## [0.4.0] - 2026-12-18

### Added
- **Split daemon & CLI binaries (`cmd/sekid`, `cmd/sekictl`, `deploy/systemd/sekid.service`):**
  - Added `sekid`, a dedicated service daemon supporting Linux `systemd` (`Type=notify` + watchdog) and native Windows Service Control Manager (`golang.org/x/sys/windows/svc`), with optional integrated TimeAccess SQL bridge (`--bridge-config`).
  - Added `sekictl`, a Cobra management CLI using `github.com/otuschhoff/tblx` for table rendering, view filtering/sorting (`--sort`, `--hide-col`, `--order-col`), and `--output-csv`, `--output-json`, `--output-xlsx`, `--output-jsonl`, and `--output-html` exports (`ping`, `terminals [list|show]`, `orders`, `db [config|health|sync]`, plus config/pcap/sim tools).
- **Local management IPC (`control/`):** Added HTTP+JSON IPC over Unix domain sockets (default `/run/seki/sekid.sock`, `0660`) on Linux/macOS and Windows Named Pipes (`\\.\pipe\sekid` via `github.com/Microsoft/go-winio`, ACL-restricted) on Windows, configurable via `control_socket` or `SEKI_CONTROL_SOCKET`.
- **OS logging + separate syslog (`logging/`, `config`):** Added native OS logging (Windows Event Log / systemd journald) alongside an independent cross-platform RFC 5424 syslog `slog.Handler` (`udp`, `tcp`, `unix`) with automatic reconnect.
- **TimeAccess SQL catch-up buffer & DB inspection (`adapters/timeaccess/buffer.go`, `store_mssql.go`):** Added `BufferedStore` (crash-safe JSONL booking spool + atomic `.offset` cursor + background FIFO replay worker) so swipes are never lost during SQL Server outages, `OpenMSSQLStoreLazy`, `Pinger`/`Ping`, and password-redacting `SanitizeDSN`.

### Changed
- **Unified Go module & build targets (`go.mod`, `Makefile`):** Folded `adapters/timeaccess` into the root `seki` module (preserving import path `seki/adapters/timeaccess`), replaced `cmd/seki` and `deploy/systemd/seki.service` with `cmd/sekid`, `cmd/sekictl`, and `deploy/systemd/sekid.service`, and added `Daemon.Config()`, `Daemon.ListOrders()`, and `Daemon.DroppedPackets()`.

## [0.3.5] - 2026-12-18

### Fixed
- **Propagate transient SQL badge-lookup errors (`adapters/timeaccess/store_mssql.go`):** Updated `MSSQLStore.lookupEmployeeByBadge` to fall back to `(companyID, 0)` only on `sql.ErrNoRows` (unmapped badge), while propagating transient SQL errors and invalid `PENR` bounds from `InsertBooking` so `seki` withholds `<ACK>`/`DataEightAck` and retries instead of writing orphaned zero-`PENR` bookings.

## [0.3.4] - 2026-12-18

### Changed
- **TCP `:3001` connection reuse & badge-queue deduplication (`adapters/timeaccess`):** Reused a mutex-guarded TCP `:3001` Helper connection (plus cached client/stream discovery) across `NetworkTransport.ExecuteOrder` calls with automatic single redial on peer idle close, and deduplicated repeated `(CompanyID, EmployeeNo)` entries in `Bridge.checkBadgeQueue`.
- **TermProto & protocol cleanup (`termproto`, `apppush`, `helperxml`, `adapters/timeaccess`):** Extracted `terminalActor.sendReply`, eliminated `[]rune` allocation in read-only prefix logging, named protocol constants (`svProgramOffset`, `recordTypeIdx`, `handshakeMarker`, `disconnectMarker`, `statusKeepaliveMarker`), and rate-limited max-connection rejection warnings in `helperxml.Server` and `NetworkTransport`.

### Fixed
- **Error handling & duplicate event fix (`adapters/timeaccess`, `orders`):** Removed a duplicate `WriteEvent` call at the end of `Bridge.SyncNow`, propagated `RowsAffected()` and numeric `ParseFloat` errors in `MSSQLStore`, logged non-EOF read and `<ACK>`/`<NAK>` write errors in `NetworkTransport.handleBookingConn`, and logged invalid `backup_time` in `orders.Manager.backupLoop`.

## [0.3.3] - 2026-12-18

### Added
- **UDP dropped-packet metric & env DSN override (`termproto`, `observability`, `adapters/timeaccess`):** Exported `Engine.DroppedPackets()` (`seki_udp_dropped_packets_total` in `/metrics`), added `TIMEACCESS_SQL_DSN` environment variable override in `timeaccess.LoadConfig`, and added a 5-minute TTL badge-lookup cache (`maxBadgeCacheEntries = 10000`, invalidated on `LoadActiveEmployees`) in `MSSQLStore`.

### Changed
- **UTF-16 consolidation & allocation trims (`charset`, `orders`, `apppush`, `helperxml`, `adapters/timeaccess`):**
  - Consolidated `DecodeUTF16LE`, `EncodeUTF16LEWithBOM`, and bounded `ReadUTF16BELine` (with scratch-buffer reuse and stack `[128]uint16` decode fast-path) into `charset`, removing duplicate implementations from `orders/splitter.go`, `apppush/client.go`, `adapters/timeaccess/record.go`, and `adapters/timeaccess/transport_network.go`.
  - Kept the daily `bookings_YYYYMMDD.dat` audit file handle open on `timeaccess.Bridge` (auto-rotating daily and closing in `Stop`), replaced `leftPadZero`/`fmt.Fprintf` with direct `writeZeroPadded` writes into `strings.Builder`, returned `string` directly from `helperxml.readHelperLine`, and coalesced simultaneous `FLAGS` `5555` + `5556` triggers into one sync.
  - Replaced magic numbers with named constants (`actorInQueueCap`/`actorSendQueueCap`/`actorAutoReplyCap`, `AllTerminals`, `logPrefixRunes`, `termprotoFileHeader`, `badgePadWidth`, `groupPadWidth`).

### Fixed
- **Security, error visibility & cancellation (`helperxml`, `orders`, `adapters/timeaccess`):**
  - Explicitly disabled XML internal entity expansion (`dec.Entity = map[string]string{}`) in `helperxml` and `NetworkTransport.sendHelperCmd`.
  - Wrote `timeaccess-seki init-config` atomically with `0600` permissions, added a warning on group/world-readable config files, bounded `sync-now` shutdown with `seki.DefaultShutdownTimeout`, added `safeFloatToInt` bounds checks for SQL `PENR`/`AWPENR`, logged previously ignored audit/`WriteEvent`/`Fehler.dat` errors at `Warn`, and added explicit `ctx.Err()` checks inside `orders.dispatchBatches`.

## [0.3.2] - 2026-12-18

### Fixed
- **TimeAccess SQL schema & atomic badge queue (`adapters/timeaccess/store_mssql.go`):** Fixed `dbo.PERSONAL` column names to live-verified `PEAUSWEIS` (`CAST(PEAUSWEIS AS bigint)`) and `PEZUTRITT`, chunked `LoadActiveEmployees` badge-queue filters in batches of 500 to stay within SQL Server's 2,100-parameter limit, and replaced `SELECT` + `DELETE` in `PopBadgeQueue` with atomic `DELETE FROM dbo.AUSWEISWARTESCHLANGE OUTPUT DELETED.AWFINR, DELETED.AWPENR`.
- **ACK-after-persist & XML/network hardening (`adapters/timeaccess/transport_network.go`):** Deferred TCP `:3005` `<ACK>` until `onBook` succeeds (returning UTF-16BE `<NAK>` on persistence failure so Seki retains the swipe in its spool), replaced `fmt.Sprintf(..., %q)` XML formatting with `encoding/xml.Marshal` so Windows paths are not corrupted, added `maxBookingConns = 16` semaphore, read deadlines, `context.AfterFunc` cancellation, panic recovery, bounded `readUTF16BELine` (`64 KiB` / `maxLeadingNULs = 4`), and atomic temp-file writes for staged files and `Fehler.dat`.
- **TermProto commit records & timezone/PII safety (`adapters/timeaccess/record.go`, `config.go`, `bridge.go`):** Added `<addr> Y9` and `<addr> >9` commit lines to `BuildSendRec` and `BuildZutrittFiles`, added validated `Timezone` config (default `Europe/Berlin`), redacted raw booking payloads and employee badge IDs from logs, and added per-tick panic recovery in background poll loops.

## [0.3.1] - 2026-12-18

### Added
- **Multi-module build & test coverage (`Makefile`, `adapters/timeaccess`):** Extended `make vet`, `make test`, `make build-linux`, and `make build-windows` to cover both `seki` and `adapters/timeaccess` (`timeaccess-seki`), added `adapters/timeaccess/cmd/timeaccess-seki/cli_test.go`, and added `deploy/systemd/timeaccess-seki.service`.

### Changed
- **Adapter transport split & workspace hygiene (`adapters/timeaccess`, `.gitignore`):** Split `adapters/timeaccess/transport.go` into `transport.go`, `transport_inmem.go` (forwarding `Subcommand`), and `transport_network.go`, synced `timeaccess-seki` default version with `seki`, and untracked/gitignored local `go.work` and `go.work.sum`.

## [0.3.0] - 2026-12-18

### Added
- **Wire protocol specification (`PROTOCOL.md`):** Documented TermProto 2-byte addressing, all `UDP :30464` binary `DataBlock` layouts and ASCII commands, `TCP :3001` UTF-16BE Helper XML requests/responses, `TCP :3005` UTF-16BE handshake/booking/ACK framing, and staging/audit file encodings; expanded package and function doc comments across the library.
- **Full Daylight Saving Time & operating-mode support (`termproto/dst.go`, `orders`, `config`):**
  - Implemented `termproto.NextDSTTransition` and `termproto.FormatDSTRecord` supporting both 14-char legacy (`[660]` `AccessCtrl-9290`) and 23-char extended (`[666]`/`[751]` `AccessCtrl-AC3`/`HR1`) `>3E01` DST records, executed as the 3-step `T8` → `>3E01...` → `>9` sequence.
  - Added `Config.Timezone` (default `"Europe/Berlin"`), `TerminalConfig.ProgramNumber` / `DSTExtended`, `OperatingModeWrite` (`Online`/`T0`, `Offline`/`T1`, `Autonomous`/`T2`), and `OrderRequest.Data` for in-memory staging payloads.
- **TimeAccess adapter module (`adapters/timeaccess`, `go.work`):** Added composable TimeAccess `TimeAccess` bridge supporting both embedded in-memory (`InMemoryTransport`) and standalone TCP/file (`NetworkTransport`) modes.

### Fixed
- **TermProto wire & staging protocol parity (`apppush`, `termproto`, `orders`, `config`):**
  - Fixed inbound `DataEight` blacklist filtering in `apppush.IsBlacklisted` to inspect index `3` (`record.substring(3, 4)`), properly filtering real hardware status frames (`@@0SV1...`, `@@0>9`, `@@0U8`) while forwarding bookings (`AN0A01...`, `CC0B11...`).
  - Added `<-c <Client> -s <Stream>>` TCP `:3005` connect handshake (awaiting `<ACK>`) and corrected graceful disconnect frame to `<-e>`.
  - Fixed graceful shutdown operating-mode command from `" >0"` to `" T1"` (`Offline`) and sent it across all configured RS-485 sub-terminals as well as master controllers.
  - Added automatic `U8` → `U1YYMMDDHHMMSS` terminal clock-request handling inside `termproto.terminalActor` (without forwarding `U8` as a booking) and dynamic `observedProgram` capture from `SV` status replies.
  - Appended `<subAddr> Y9` master-record commits to RS-485 sub-terminals during stream-wide `MasterRecordDownload`, and continued sending remaining batch records (including trailing `>9` commits) after a mid-batch `0x0004` NACK while still marking the order `FinishedError`.
  - Updated `config.ImportStreamINI` to preserve `ProgramNumber`, `SubterminalsRange`, and `DIN66003` while skipping `BaseTerminal` sub-terminal duplicate sections.

## [0.2.2] - 2026-12-18

### Fixed
- **Order manager stop guard (`orders`):** Exported `ErrManagerStopped` and rejected `SubmitOrder` calls after `Manager.Stop()` so stopped managers cannot persist orphaned `Pending` orders.
- **CLI shutdown logging & atomic config write (`cmd/seki`):** Logged `"seki stopped with errors"` when `Daemon.Stop()` fails (instead of unconditionally logging `"stopped cleanly"`), standardized log prefixes to `seki`, and switched `init-config --out` to `fsutil.AtomicWriteFile`.
- **Buffer capacity retention (`helperxml`):** Passed `*[]byte` to `readHelperLine` so grown UTF-16BE line buffers are reused across subsequent lines on the same connection.

## [0.2.1] - 2026-12-18

### Changed
- **UTF-16BE deduplication & allocation trims (`charset`, `orders`, `apppush`, `helperxml`):**
  - Reused `charset.DecodeUTF16BE` and `charset.AppendUTF16BE` in `orders/splitter.go` and added a pure 7-bit ASCII fast-path in `charset.DecodeUTF16BE`.
  - Cached `utf16be`/`lineSep` once in `apppush.NewClient`, used a stack `[64]byte` buffer in `readReplyLine`, reused a per-connection `lineRaw` buffer in `helperxml.readHelperLine`, and removed string concatenation in `helperxml.Server.writeResponse`.

### Fixed
- **Bounds & input safety (`apppush`, `internal/sdnotify`):** Capped leading UTF-16BE NUL padding in `apppush.readReplyLine` (`maxLeadingNULs = 4`), added `maxWatchdogUSec` overflow guard in `sdnotify.WatchdogInterval`, and stripped `\r` as well as `\n` in `sdnotify.Ready`.

## [0.2.0] - 2026-12-18

### Added
- **Native `systemd` service support (`internal/sdnotify`, `cmd/seki`, `deploy/systemd/seki.service`):** Added pure-Go `sd_notify(3)` readiness (`READY=1`, `STATUS=...`), watchdog (`WATCHDOG=1` at `WATCHDOG_USEC/2`), and `STOPPING=1` notifications over `NOTIFY_SOCKET`, wired into `seki run`, along with a hardened `Type=notify` `seki.service` unit file and installation docs in `README.md`.
- **LegacyBridge UTF-16BE TCP framing (`charset`, `helperxml`, `apppush`, `config`):** Added UTF-16BE wire encoding support (`AppPushConfig.WireEncoding`, `charset.AppendUTF16BE`/`EncodeUTF16BE`/`DecodeUTF16BE`), 16-byte `bridgeACK` handling, graceful `<-e` session-end frame on close, automatic UTF-16BE detection on TCP `:3001`, and strict 23-character `ORDER_YYYYMMDDHHMMSSmmm` order IDs.
- **Complete package test coverage (`sim/terminal_test.go`, `orders/manager_test.go`, `helperxml/server_test.go`):** Added dedicated unit tests for `sim` and separated manager/server test suites so all 13 packages have unit tests.

### Changed
- **Module layout standardization:** Standardized root Go module layout, imports, and documentation.
- **File structure & separation of concerns:** Split `orders/manager.go` into `manager.go` + `executor.go`, split `apppush/client.go` into `client.go` + `spool.go`, renamed `termproto/terminal_fsm.go` → `termproto/actor.go`, and exported `seki.DefaultShutdownTimeout`.

## [0.1.1] - 2026-12-18

### Fixed
- **Daemon lifecycle & sink safety (`package seki`):**
  - Synchronized `Daemon.Start()` and `Daemon.Stop()` state transitions under `d.mu`, marked `stopped` on startup rollback, and exported `ErrDaemonStarted` / `ErrDaemonStopped` sentinel errors.
  - Invoked custom `WithBookingSink` callbacks before `apppush.Client.HandleBooking` with panic recovery (`callBookingSinkSafely`) so failing or panicking host sinks withhold `DataEightAck` without writing duplicate spool records.
  - Added fail-fast validation when `WithHelperServer(true)` or `WithObservability(true)` is paired with an empty listen address.
- **Cleanup & tests (`seki.go`, `seki_test.go`, `Makefile`):** Removed unused `Daemon.store` field, promoted `defaultOrdersFile`, updated `Makefile` fallback version, and added `TestDaemonLifecycleAndSinkSafety`.

## [0.1.0] - 2026-12-18

### Added
- **Composable root library (`package seki`, `seki.go`):** Added `seki.Daemon` with functional options (`WithLogger`, `WithReadOnly`, `WithBookingSink`, `WithHelperServer`, `WithObservability`, `WithShutdownTimeout`), automatic startup rollback, idempotent ordered shutdown, direct Go API (`SubmitOrder`, `ReadOrderStatus`, `SendRecord`, `Health`, `HTTPHandler`, `UDPAddr`, `HelperAddr`), and zero external dependencies (stdlib only).
- **Mountable observability handler (`observability`):** Added `observability.Server.Handler() http.Handler` so embedding applications can mount `GET /healthz` and `GET /metrics` onto an existing HTTP router.
- **Embedded composition tests (`seki_test.go`):** Added `TestDaemonEndToEndFlow` and `TestDaemonEmbeddedComposition`.

### Changed
- **Library + thin CLI split:** Promoted reusable packages (`termproto`, `orders`, `helperxml`, `apppush`, `observability`, `config`, `charset`, `pcapverify`, `sim`) out of `internal/` (keeping `internal/fsutil` private) and refactored `cmd/seki` into a thin Cobra CLI consuming `package seki`. Updated `README.md` with library embedding instructions.

### Fixed
- **Immediate TCP `:3001` idle-connection drain on shutdown (`helperxml`):** Added `context.AfterFunc` read-deadline cancellation in `Server.handleConn` so idle clients do not stall `Daemon.Stop()` for up to 30 seconds.

## [0.0.8] - 2026-12-18

### Changed
- **Allocation reduction (`internal/orders`, `internal/helperxml`):** Replaced 4-allocation `WriteAuditFiles` UTF-16 BE conversion with single-allocation `encodeLinesUTF16BEWithBOM`, and eliminated extra string concatenation in `helperxml.Server.writeResponse`.

### Fixed
- **Non-blocking shutdown & spool rotation (`internal/termproto`, `internal/apppush`, `internal/helperxml`, `internal/orders`):**
  - Added `doneCh` + `ErrEngineStopped` in `terminalActor.SendRecord` so concurrent callers cannot block after `Engine.Stop()`.
  - Fixed external spool file rotation in `apppush.drainSpool` to reset and persist `offset = 0` on both `!os.SameFile` rotation and truncation (`saveOffset` now accepts `off >= 0`).
  - Made `Stop()` idempotent via `atomic.Bool` across `apppush.Client`, `helperxml.Server`, and `orders.Manager`.
- **Simulator panic resilience & UTF-8 safety (`internal/sim`, `internal/termproto`):** Scoped panic recovery per datagram in `sim.Terminal`, switched history caps to in-place `copy` shifting to avoid retaining evicted strings, and made `readOnly` log prefix truncation UTF-8 rune-safe.

## [0.0.7] - 2026-12-18

### Changed
- **Zero-alloc UDP TX & persistent spool tailer (`internal/termproto`, `internal/apppush`):**
  - Added `termproto.EncodeTo(dst, pkt)` and dedicated non-aliasing `txBuf`/`cmdBuf` arrays on `terminalActor` for zero-allocation UDP transmissions.
  - Kept a persistent `*os.File` + `*bufio.Reader` (`spoolTailer`) open in `apppush.spoolPushLoop` with external rotation/truncation detection and partial-line rewind, and reused `pushBuf` in `sendOne`.
- **Security & tests (`internal/helperxml`, `internal/fsutil`, `internal/config`):** Added a non-loopback bind warning on `helperxml.Server`, unit tests for `fsutil.AtomicWriteFile`, and expanded config validation tests.

### Fixed
- **Deterministic ordering & strict config validation (`internal/config`, `internal/orders`):**
  - Added `net.SplitHostPort` validation for `udp_listen`, `helper_listen`, `metrics_addr`, and `app_push.target_addr`, plus `DeviceRangeStart <= DeviceRangeEnd <= MaxTermProtoID` and overlapping sub-terminal range checks; exported `config.BackupTimeLayout`.
  - Made `ImportStreamINI` deterministic (sorted sections and terminals by `(GID, DID, Name)`), broadened secret stripping (`password`, `passwd`, `pwd`, `secret`, `token`), and validated imported configs.
  - Sorted per-controller `[]termBatch` slices by TermProto address before dispatch and isolated per-tick panic recovery in `backupLoop`.
- **Bounds & context safety (`internal/termproto`, `cmd/seki`):** Enforced `MaxPacketLen` on `BlockDataAck` encoding, named `ConfigRequestVerLen` and `DataAckHdr`, and made `sim-terminal` startup delay context-aware.

## [0.0.6] - 2026-12-18

### Changed
- **Concurrency, batching & allocations (`internal/orders`, `internal/apppush`, `internal/charset`, `internal/helperxml`, `internal/observability`, `internal/fsutil`):**
  - Grouped order batches per physical controller IP to eliminate sub-terminal `sendCh` contention, avoided full-file `orders.json` fsync on transient `Running` state (`PutMemoryOnly`), batched `.offset` persistence (`offsetFlushBatch = 32`), and added `context.AfterFunc` deadline cancellation on in-flight `:3005` sends.
  - Added ASCII fast-paths in `charset.Decode`/`Encode`, switched `helperxml.Server` framing to `bytes.Buffer`, wired `BaseContext` + pre-sized metrics buffer + `time.RFC3339` in `observability.Server`, and extracted shared `internal/fsutil` (`AtomicWriteFile`, `DirPerm`, `FilePerm`).
  - Ignored `captures/` in `.gitignore` to prevent committing raw production badge/employee captures.

### Fixed
- **Live TermProto hardware protocol alignment (`internal/termproto`, `internal/orders`, `internal/helperxml`, `internal/sim`):**
  - Updated `DataAck` (`0x0013`) status handling to accept real hardware ACK `0x0003` (`AckStatusOK`) and reject `0x0004` (`AckStatusNACK`), verified against a 7,470-packet live production capture (`100%` byte-for-byte round-trip).
  - Added auto-detection for UTF-16 LE (`PARA.rec`, `ZUTRITT.*`), UTF-16 BE, UTF-8 BOM, and ISO-8859-1 (`SEND.REC`) staging files, recorded `000-00` reset headers, and emitted UTF-16 BE with BOM audit split files per standard UTF-16 BE audit layout.
  - Added RS-485 sub-terminal (`DeviceRangeStart..DeviceRangeEnd`) address routing (`@A`–`@H`, `AA`–`AP`) onto master controller actors (`Engine.Addresses`, `Engine.ControllerKey`).
  - Implemented fileless/broadcast orders (`DateTimeWrite` → `U1YYMMDDHHMMSS`, `DaylightSavingTime` → `T8`, `TransparentDataDownload` `000-00` + `>9` broadcast, `ShutdownStream`) and graceful `FinishedOK` skipping for unconfigured `ParameterDownload` targets (`GID 4/5/6`).
  - Matched real `Helper` XML request/response schema (`<?xml version="1.0" encoding="iso-8859-1"?>`, nested `<Order Command="..." .../>`, `<Client ClientName="..."/>`, `<Stream StreamName="..."/>`, `<Order SectionName="..." Status="..."/>`, `Section` attribute on `ReadOrderStatus`) and fixed multi-line framing when nested `<Order .../>` elements are present.
- **Panic resilience & bounds safety (`internal/termproto`, `internal/orders`, `internal/apppush`, `internal/pcapverify`):**
  - Added panic recovery to parallel offline shutdown and per-controller order workers, converted loop-level recoveries to per-event/per-iteration recoveries so actors/workers never exit into a zombie state, and replaced `uint32`→`int` capture length casts with overflow-safe `uint64` bounds checks.

### Security
- **Kernel-enforced staging containment (`internal/orders`):** Replaced `filepath.EvalSymlinks` validation with Go `os.OpenRoot(cfg.StagingDir)` to eliminate symlink traversal and TOCTOU races.
- **PII log redaction (`internal/termproto`):** Redacted full master records in `readOnly` mode logs to 4-byte command prefix + length.

## [0.0.5] - 2026-12-18

### Fixed
- **Single-source-of-truth spool tailer (`internal/apppush`):** Replaced the dual spool + in-memory channel queue with a sequential spool tailer (`spoolPushLoop` / `drainSpool`) and atomic `<spool>.offset` persistence (temp file + `Sync` + `Rename`), eliminating skipped bookings after channel overflow, removing non-portable `O_APPEND` `Seek` calls on Windows, and handling arbitrary `LegacyBridge` outage backlogs and external spool truncation.
- **TCP write deadlines & pipelined frame boundaries (`internal/helperxml`):** Added `SetWriteDeadline` + write-error handling in `writeResponse` so stalled clients cannot pin connection semaphore slots, tightened the `lr.N == 0` oversized-frame check, and accounted for `reader.Buffered()` when resetting `io.LimitedReader` between pipelined frames.
- **Shutdown log & bounded simulator memory (`cmd/seki`, `internal/sim`):** Restored final `"seki stopped cleanly"` log after all service defers unwind and capped `sim.Terminal` history slices to `maxSimHistory = 1000`.

## [0.0.4] - 2026-12-18

### Added
- **Cobra CLI & centralized `log/slog` (`cmd/seki`):** Migrated CLI argument parsing to `github.com/spf13/cobra` (`v1.10.2`) with persistent `--log-level` (`debug`/`info`/`warn`/`error`) and `--log-format` (`json`/`text`) flags, shell completion, and grouped help sections placing `completion`, `help`, and `version` in a dedicated `Utility Commands:` section.
- **Spool restart replay (`internal/apppush`):** Persisted byte-offset cursor (`<spool>.offset`) and replayed un-ACKed booking lines from disk on `Start()` so swipes are not stranded if `seki` restarts while `LegacyBridge` (`:3005`) is unreachable.
- **Regression tests:** Added `cmd/seki/cli_test.go`, `TestServerRejectsOversizedSingleLineFrame`, and `TestReplayPendingSpoolOnRestart`.

### Fixed
- **Partial-startup cleanup (`cmd/seki`):** Registered `defer` unwind hooks after starting each daemon component so partial startup errors cleanly close already-started services, logged `Stop()` errors at `Warn` level, and removed global `slog.SetDefault` mutation from `PersistentPreRunE`.
- **Zero-alloc spooling & cleanup:** Reused `spoolBuf []byte` with `time.AppendFormat` in `apppush.appendSpool`, switched `observability.handleMetrics` to `io.WriteString`, deduplicated NUL-terminator payload trimming (`copyTrimNUL`) in `internal/termproto/datablock.go`, logged queue-full rollback errors in `internal/orders/manager.go`, and added panic recovery + structured `slog` attributes to `internal/sim/terminal.go`.

### Security
- **Strict single-line frame cap (`internal/helperxml`):** Wrapped TCP connections in a per-frame `io.LimitedReader` (`64 KiB + 1`) so an attacker sending a single giant line without `\n` cannot bypass `maxFrameBytes`.
- **HTTP server hardening (`internal/observability`):** Scoped endpoints to `GET /healthz` and `GET /metrics`, configured `ReadTimeout` (`5s`), `WriteTimeout` (`10s`), and `IdleTimeout` (`60s`), and added panic recovery.

## [0.0.3] - 2026-12-18

### Changed
- **Performance & scalability:** Fanned out multi-terminal order pushes concurrently across terminal actors, kept `apppush` spool `*os.File` open persistently, pruned `orders.json` beyond 500 retained orders, converted hot-path `terminalActor` counters to `atomic.Uint64`, and used `strings.Builder` in `WriteAuditFiles`.
- **Deduplication & cleanup:** Centralized `termproto.FormatAddress` / `termproto.ParseAddress`, replaced 4 `*Duration()` wrappers with `config.Duration` JSON type, promoted magic numbers/strings to named constants across `config`, `termproto`, `orders`, `helperxml`, `apppush`, and `pcapverify`, and removed unused `SendReset`, `ServerIPAddr`, and `marshalAnswer`.

### Fixed
- **Graceful `Offline` shutdown (`internal/termproto`):** Derived `Engine` lifecycle context via `context.WithoutCancel` and made `Stop()` idempotent so parallel `Offline` (`>0`) commands actually reach all terminals after `SIGINT`/`SIGTERM`.
- **Caller context propagation (`internal/termproto`):** Propagated caller `ctx` into `terminalActor` send requests so canceled callers abort retries immediately; reused a single `time.Timer` across retry attempts.
- **Panic safety & error handling:** Replaced per-packet `netip.MustParseAddr` with pre-parsed `netip.Addr`, added `defer recover()` with stack trace logging to all long-lived goroutines, logged `orders.Store.Put` errors, rolled back orphaned `Pending` orders on queue-full, validated durations in `apppush.NewClient`, and checked `strconv.Atoi` errors in `ImportStreamINI`.

### Security
- **Staging-directory path containment (`internal/orders`):** `WriteOrderDirect` now resolves symlinks and enforces that `File` stays within `cfg.StagingDir`, preventing arbitrary host file reads over TCP `:3001`.
- **Bounded TCP `:3001` server (`internal/helperxml`):** Enforced `64 KiB` max frame size and `16` max concurrent connections semaphore to mitigate memory/goroutine DoS.
- **Strict `GID`/`DID` validation (`internal/helperxml`, `internal/termproto`):** Rejected non-integer or out-of-range (`0..63`) `GID`/`DID` values with `NACK` instead of wrapping `byte(...)`.

## [0.0.2] - 2026-12-18

### Added
- **Unit tests:** Added dedicated tests for `internal/config` (`config_test.go`), `internal/helperxml` (`protocol_test.go`), `internal/apppush` (`client_test.go`), and `internal/observability` (`server_test.go`).
- **Project tooling & documentation:** Added `Makefile` (`vet`, `test`, `fmt`, `lint`, `build-linux`, `build-windows`) and `README.md`.

### Changed
- **Consumer-side interfaces (`internal/orders`, `internal/helperxml`, `internal/observability`):**
  - Removed the 9-method provider-side `orders.ControlPlane` interface (which exceeded `interfacebloat: max 5`).
  - Introduced focused 4-method `helperxml.StreamController` and `helperxml.OrderController` interfaces and renamed `HelperCommand`/`HelperAnswer` to `helperxml.Command`/`helperxml.Answer`.
  - Decoupled `observability.Server` from concrete `orders.Manager` and `apppush.Client` types using three 1-method interfaces (`HealthSource`, `OrderMetrics`, `PushMetrics`).
- **Package separation of concerns:**
  - Split `internal/helperxml` into `protocol.go` (XML codec, `Handler`, command dispatch) and `server.go` (TCP listener and framing).
  - Split `internal/config` into `config.go` (schema, load, validation), `defaults.go` (`DefaultConfig`), and `stream_ini.go` (`ImportStreamINI`).

## [0.0.1] - 2026-12-18

### Added
- **Unified Go daemon (`cmd/seki`):** Single static, zero-dependency (`CGO_ENABLED=0`) Go 1.27.1 binary for managing TermProto-compatible door access and time-attendance terminals with built-in Helper XML and booking stream support.
- **TermProto UDP wire codec & actor engine (`internal/termproto`):**
  - Exact big-endian `DataBlock` encode/decode for `LivePulse` (`0x0000`), `ConfigRequest` (`0x0001`), `ConfigData` (`0x0002`, 56 B), `Reset` (`0x0003`), `Status`/`DataEight` (`0x0008`), `DataEightAck` (`0x0009`), `DataEleven` (`0x0011`), `DataTwelve` (`0x0012`), and `DataAck` (`0x0013`), plus `65535 -> 1` sequence wrapping.
  - Per-terminal goroutine FSM with retry timers, crash-safe `BookingSink` before `DataEightAck`, `--read-only-terminals` safety lock, and graceful `Offline`-mode shutdown.
- **In-process ControlPlane & order engine (`internal/orders`):**
  - In-process `ControlPlane` Go interface connecting Helper XML and the order/terminal engine.
  - Staging file splitter for `SEND.REC`, `ZUTRITT.*`, and `PARA.rec` by 2-byte TermProto address (`@@`, `A@`, `CA`–`CC`), audit split file writer, atomic JSON order persistence (`orders.json`), and nightly `04:00` backup scheduler.
- **Helper XML TCP server (`internal/helperxml`):** `:3001` server implementing `<HelperCommand>` / `<HelperAnswer>` commands used by TimeAccess `LegacyBridge` (`ReadClients`, `ReadStreams`, `StartStream`, `WriteOrderDirect`/`WriteOrder`, `ReadOrderStatus`, `ReadOrders*`, `DeleteOrderFile`, `SendDataRecord`).
- **Live booking push client (`internal/apppush`):** Outbound `:3005` client with blacklist filtering (`X;S;s;O;>;Y;G;i;f;`), fsync'd local spool (`stream01.booking`), `<ACK>` verification, and reconnect backoff.
- **Character encoding & configuration (`internal/charset`, `internal/config`):** Bidirectional `ISO-8859-1` and `DIN66003` (DIN 66003) codec, Example Corp `STREAM01` defaults (`init-config`, `validate-config`), and `import-ini` (strips plaintext `*Password*` keys).
- **Verification & observability (`internal/pcapverify`, `internal/sim`, `internal/observability`):** Pure-Go `.pcap`/`.pcapng` round-trip verifier (`verify-pcap`), UDP TermProto terminal simulator (`sim-terminal`), `/healthz` JSON, and Prometheus `/metrics`.
- **Linting configuration:** Customized `golangci-lint` v2 configs (`.golangci.yml`, `.golangci-report.yml`, `.custom-gcl.yml`) scoped to module `seki`.
- **Tests:** Race-checked unit and full end-to-end integration tests (`TCP :3001 XML -> orders.Manager -> UDP termproto.Engine <-> sim.Terminal -> apppush -> mock TCP :3005 <ACK>`).

[Unreleased]: https://github.com/otuschhoff/seki/compare/v0.7.0...HEAD
[0.7.0]: https://github.com/otuschhoff/seki/compare/v0.6.1...v0.7.0
[0.6.1]: https://github.com/otuschhoff/seki/compare/v0.6.0...v0.6.1
[0.6.0]: https://github.com/otuschhoff/seki/compare/v0.5.25...v0.6.0
[0.5.25]: https://github.com/otuschhoff/seki/compare/v0.5.24...v0.5.25
[0.5.24]: https://github.com/otuschhoff/seki/compare/v0.5.23...v0.5.24
[0.5.23]: https://github.com/otuschhoff/seki/compare/v0.5.22...v0.5.23
[0.5.22]: https://github.com/otuschhoff/seki/compare/v0.5.21...v0.5.22
[0.5.21]: https://github.com/otuschhoff/seki/compare/v0.5.20...v0.5.21
[0.5.20]: https://github.com/otuschhoff/seki/compare/v0.5.19...v0.5.20
[0.5.19]: https://github.com/otuschhoff/seki/compare/v0.5.18...v0.5.19
[0.5.18]: https://github.com/otuschhoff/seki/compare/v0.5.17...v0.5.18
[0.5.17]: https://github.com/otuschhoff/seki/compare/v0.5.16...v0.5.17
[0.5.16]: https://github.com/otuschhoff/seki/compare/v0.5.15...v0.5.16
[0.5.15]: https://github.com/otuschhoff/seki/compare/v0.5.14...v0.5.15
[0.5.14]: https://github.com/otuschhoff/seki/compare/v0.5.13...v0.5.14
[0.5.13]: https://github.com/otuschhoff/seki/compare/v0.5.12...v0.5.13
[0.5.12]: https://github.com/otuschhoff/seki/compare/v0.5.11...v0.5.12
[0.5.11]: https://github.com/otuschhoff/seki/compare/v0.5.10...v0.5.11
[0.5.10]: https://github.com/otuschhoff/seki/compare/v0.5.9...v0.5.10
[0.5.9]: https://github.com/otuschhoff/seki/compare/v0.5.8...v0.5.9
[0.5.8]: https://github.com/otuschhoff/seki/compare/v0.5.7...v0.5.8
[0.5.7]: https://github.com/otuschhoff/seki/compare/v0.5.6...v0.5.7
[0.5.6]: https://github.com/otuschhoff/seki/compare/v0.5.5...v0.5.6
[0.5.5]: https://github.com/otuschhoff/seki/compare/v0.5.4...v0.5.5
[0.5.4]: https://github.com/otuschhoff/seki/compare/v0.5.3...v0.5.4
[0.5.3]: https://github.com/otuschhoff/seki/compare/v0.5.2...v0.5.3
[0.5.2]: https://github.com/otuschhoff/seki/compare/v0.5.1...v0.5.2
[0.5.1]: https://github.com/otuschhoff/seki/compare/v0.5.0...v0.5.1
[0.5.0]: https://github.com/otuschhoff/seki/compare/v0.4.2...v0.5.0
[0.4.2]: https://github.com/otuschhoff/seki/compare/v0.4.1...v0.4.2
[0.4.1]: https://github.com/otuschhoff/seki/compare/v0.4.0...v0.4.1
[0.4.0]: https://github.com/otuschhoff/seki/compare/v0.3.5...v0.4.0
[0.3.5]: https://github.com/otuschhoff/seki/compare/v0.3.4...v0.3.5
[0.3.4]: https://github.com/otuschhoff/seki/compare/v0.3.3...v0.3.4
[0.3.3]: https://github.com/otuschhoff/seki/compare/v0.3.2...v0.3.3
[0.3.2]: https://github.com/otuschhoff/seki/compare/v0.3.1...v0.3.2
[0.3.1]: https://github.com/otuschhoff/seki/compare/v0.3.0...v0.3.1
[0.3.0]: https://github.com/otuschhoff/seki/compare/v0.2.2...v0.3.0
[0.2.2]: https://github.com/otuschhoff/seki/compare/v0.2.1...v0.2.2
[0.2.1]: https://github.com/otuschhoff/seki/compare/v0.2.0...v0.2.1
[0.2.0]: https://github.com/otuschhoff/seki/compare/v0.1.1...v0.2.0
[0.1.1]: https://github.com/otuschhoff/seki/compare/v0.1.0...v0.1.1
[0.1.0]: https://github.com/otuschhoff/seki/compare/v0.0.8...v0.1.0
[0.0.8]: https://github.com/otuschhoff/seki/compare/v0.0.7...v0.0.8
[0.0.7]: https://github.com/otuschhoff/seki/compare/v0.0.6...v0.0.7
[0.0.6]: https://github.com/otuschhoff/seki/compare/v0.0.5...v0.0.6
[0.0.5]: https://github.com/otuschhoff/seki/compare/v0.0.4...v0.0.5
[0.0.4]: https://github.com/otuschhoff/seki/compare/v0.0.3...v0.0.4
[0.0.3]: https://github.com/otuschhoff/seki/compare/v0.0.2...v0.0.3
[0.0.2]: https://github.com/otuschhoff/seki/compare/v0.0.1...v0.0.2
[0.0.1]: https://github.com/otuschhoff/seki/releases/tag/v0.0.1
