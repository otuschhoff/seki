# Changelog

All notable changes to `seki` are documented in this file.
Format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/) and Semantic Versioning.

## [Unreleased]

### Fixed
- **TermProto `ConfigData` (`0x0002`) wire encoding (`TermProto`, `config`):** Added `TermProto.EncodeConfigBPS` / `DecodeConfigBPS` mapping standard baud rates (`38400..300` → wire enum `0..7`, e.g. `9600 → 2`) and `TermProto.EncodeConfigMode` enforcing mandatory `ModeBase = 0x03` (`Mode7E1 = 123 / 0x7B`), verified byte-for-byte against captured 56-byte `ConfigData` reconnect frames. Extended `config.ImportStreamINI` to parse `Databits`/`Parity`/`Stopbits`, `SerialInterfaceType`, and `SubterminalSupportEnabled`.
- **`DataAck` `0x0004` NACK retries & legacy 4-step DST sync (`TermProto`, `orders`):** Retried `DataEleven` frames up to `max_retries` times on `AckStatusNACK` (`0x0004`) while preserving batch continuation to trailing `>9` commits, and added `<addr> >8E01` DST readback step for legacy 14-char `[660]` controllers in `Engine.SyncDST` and `orders.Manager`.
- **TimeAccess booking parsing & archive replay (`adapters/timeaccess`, `cmd/sekictl`):** Fixed off-by-one `DefaultBookingLayout().BadgePos` (`27` → `26`, len `5`) so 5-digit badges (`>= 10000`) are never truncated on 30-byte live frames; mapped non-`'0'` `ErrorByte` on `A0` access swipes to `ZDB = 0` (denied); classified wildcard adapter status lines (`A* sa`/`A* sb`) and `b0` door-contact feedback as `BookingKindStatus`; and added `TimeAccess.NormalizeArchivedBooking` for `bookings_*.dat` archived hour-tens normalization (`X/Y/Z`, `A/B/C` → `0/1/2`) in `sekictl debug diff-sync --bookings`.
- **TimeAccess `SEND.REC` (`Y0`/`Y1`) & `ZUTRITT.*` (`>3p`/`>3lk`/`>3L`) wire parity (`adapters/timeaccess`):** Joined `dbo.ZUTRITTSGRUPPEN.ZGBEZGR` (profile code) instead of `ZGLNR`, padded master-record badges to 7 digits, restricted master/access batches to active network master controllers (`TESTAMM`/`TECOM='Netz'`), added `PETERMINAL` group routing (`Y0` vs `Y1`) and per-controller `Y0` templates (`9290`, `9340BN`, `9340`, `WIDE-TERM`), and implemented 134-char hex-encoded `>3p` records (`EncodeWeekdayHolidayHex`, `EncodeSpecialFlagsHex`, `EncodeDoorBitmaskHex`), profile `99` clear sentinel, 16-slot `>3lk` labels (`1..8,A..H`), and `>3L01..04` lists — achieving 100% line-for-line parity on `ZUTRITT.0`, `ZUTRITT.256`, `ZUTRITT.1290`, and `ZUTRITT.1536`.

### Added
- **Badge directory CLI filtering & table deduplication (`cmd/sekictl`):** Fixed `--badge` and numeric `--group` matching for whitespace- and zero-padded SQL values via shared `canonicalNumericID` (including `--group 0` matching `"00"` without false-matching empty strings), enforced assigned+active filtering for `--active-only` even with `--all`, restricted `ToneWarning` highlighting to active *assigned* badges missing an AD `sAMAccountName`, added multi-word full-name search and zero-alloc `EmployeeNo` matching, unified the 3× duplicated badge/user table schemas and row builders across `badge list`, `door show --show-users`, and `group show`, and added `cmd/sekictl/cmd_badge_test.go` (100% coverage across `cmd_badge.go`).
- **CLI deduplication, conformity & 100% repo-wide zero-lint milestone (`cmd/sekictl`):** Unified the 10× duplicated CRUD save/reload/print flow into `saveAndReloadConfig`, unified `audit status` / `debug record status` into generic `newStatusCmd[T]`, eliminated `nilnil` returns in `maybeReloadLive` and `parseDSTExtendedFlag`, removed global candidate slices in `offline.go`, decomposed `newCheckPreflightCmd`, `newDebugDiffSyncCmd`, `replayBookingFiles`, `comparePCAPSync`, `newAuditConfigCmd`, `newBadgesListCmd`, `newDoors*`, `newGroups*`, `newGroupRule*`, and `newTerminalsModifyCmd` below cognitive complexity 20, fixed CLI help strings (`0..63` TermProto IDs and `123` / `0x7B` default 7E1 mode), added `cmd/sekictl/cli_conformity_test.go`, and achieved **0 `golangci-lint` issues across all 19 repository packages**.
- **TimeAccess SQL/Kerberos/AD & buffer hardening (`adapters/timeaccess`):** Replaced unbounded `ReadBytes('\n')` in `BufferedStore.readNextBufferedBatch` with bounded `readBoundedBufferLine` (`bufferScannerMaxBytes = 64 KiB`) so corrupt oversized buffer lines are skipped cleanly without OOM while preserving partial-EOF waits (`TestBufferedStoreSkipsOversizedCorruptLineAndPreservesPartialEOF`); upgraded `NetworkTransport.handleBookingConn` shutdown cancellation to `conn.SetDeadline(time.Now())` and converted `LegacyBridgeACK16`/`LegacyBridgeNAK16` and `requiredTimeAccessTables` to constants/functions (0 globals); decomposed `buildADUserIndex`, `adUserIndex.Match`, `buildKrb5V9Client`, `Bridge.SyncNow`, `BufferedStore.DrainOnce`, `NetworkTransport.handleBookingConn`/`executeOrderLocked`, and `Config.Validate` below cognitive complexity 20; named all `DefaultBookingLayout` field-position constants; and cleared all 147 linter findings in `adapters/timeaccess/` (bringing 18 of 19 repository packages to 0 lint issues).
- **Config & Control IPC hardening (`config`, `control`):** Fixed `config.ParseDayMask` rejecting comma-only specs and replaced its per-call map allocation with a zero-alloc switch; caught dangling YAML aliases and empty YAML documents cleanly (`nilnil`) and removed the global `quotedRequiredKeys` map; normalized terminal IPs via `netip.Addr.Unmap()` for duplicate detection in `Config.Validate`; decomposed `ImportStreamINI`, `Validate`, `ApplyDefaults`, `BuildDoorMappings`, `BuildAccessGroups`, `coalesceDBRead`, `executeProbeWave`, and `eventLogHandler.Handle` below cognitive complexity 20; replaced 34 `map[string]string{"error": ...}` error responses in `control` with zero-map-alloc `writeErrorJSON`; added `config/conformity_test.go` and `control/conformity_test.go`; and resolved all linter findings across `config/` and `control/` (bringing 17 of 19 repository packages to 0 lint issues).
- **Core daemon security, containment & quality hardening (`audit`, `recorder`, `influx`, `apppush`, `charset`, `logging`, `orders`, `seki`, `cmd/sekid`, `sim`, `adapters/timeaccess`, `config`):** Upgraded `audit` and `recorder` file reading/rotation to kernel-enforced `os.OpenRoot` (eliminating TOCTOU symlink races and `gosec G304`) with symlink/traversal conformity tests; replaced global `strings.NewReplacer` escapers in `influx` with zero-allocation `appendEscapedInflux` and moved all `sync.Pool` instances onto owning structs (`Trail`, `Recorder`, `Sender`); deduplicated `seki.Daemon` reload diffing into generic `diffConfigSlice[K, V]` and shared `closeStorage`; replaced global `syslogFacilities` and `din66003` maps with named-constant switches; eliminated remaining `errcheck`, `godoclint`, `contextcheck`, `gocognit`, `nestif`, `nonamedreturns`, `modernize`, `sloglint`, and `wrapcheck` findings across all 10 core daemon packages (bringing 15 of 19 repository packages to 0 lint issues).
- **TermProto `UDP :30464` actor & engine hardening (`TermProto`):** Reset `lastRecvSeq = 0` on inbound `BlockConfigRequest` so a terminal's first post-reboot `Seq=1` `DataEight` booking is never falsely dropped as a duplicate; eliminated `containedctx` (`sendRequest` uses `Done`/`Err` accessors and `Engine` drops stored `runCtx`); short-circuited already-canceled queued `SendRecord` requests before allocating sequence numbers or sending UDP packets; synchronized `Engine.conn` with `atomic.Pointer[net.UDPConn]` and added `ErrEngineStarted`/`ErrEngineStopped`/`ErrEngineNotStarted` lifecycle guards; normalized reloaded terminal IPs via `netip.Addr.Unmap()` and fixed `SyncDST` abort handling on concurrently removed terminals; moved `rxPayloadPool` onto `Engine` (zero package globals); eliminated 2-byte string allocation in `Packet.GroupAndDeviceID`; refactored `handleDataEight`, `Engine.Stop`, and `ReloadTerminals` below cognitive-complexity limits; resolved all 37 linter issues across `TermProto/`; and added `TermProto/actor_conformity_test.go`.
- **Helper XML protocol & TCP server hardening (`helperxml`):** Added ISO-8859-1/Windows-1252/UTF-16 XML declaration support, UTF-8 BOM stripping, trailing-token smuggling rejection, raw Latin-1 high-byte normalization, and `xml:",chardata"` entity unescaping in `Handler.HandleXML`; enforced strict TermProto `[0..63]` `GID`/`DID` validation (`parseTermProtoID`) and `<Order>` > `<HelperCommand>` > INI body precedence in `parseOrderRequest` (preventing malformed attributes from silently degrading to wildcard broadcasts); wired inline `<Order Data="..."/>` payloads; filtered `ReadOrdersExecuted` to terminal order states; sanitized CR/LF in outbound `Answer.Message` to guarantee single-line TCP responses; added canceled-context short-circuiting, nil-controller/zero-value `Handler` guards, and panic recovery; eliminated intermediate XML marshaling copies via `strings.Builder` + `xml.NewEncoder`; fixed XML 1.0 quote-aware `>` framing and multi-occurrence prefix-collision skipping in `isCompleteHelperFrame`; fixed `flushFrame` buffer aliasing across `buf.Reset()`; hardened UTF-16BE BOM/whitespace detection and oversized NACK framing (with `xmlHeader`); synchronized `Server` lifecycle (`ErrServerStarted`, `ErrServerStopped`) with `RWMutex` and per-server `respPool`; and added `helperxml/conformity_test.go`.
- **Spool injection/OOM hardening, context propagation & CLI deduplication (`apppush`, `adapters/timeaccess`, `seki`, `cmd/sekid`, `cmd/sekictl`, `config`, `control`, `helperxml`, `logging`, `internal/sdnotify`):** Sanitized CR/LF/TAB characters in `apppush.appendSpool` to prevent spool-line injection, replaced unbounded `ReadString('\n')` with `readBoundedSpoolLine` (`maxSpoolLineBytes = 16 KiB`) to safely skip corrupt oversized lines without OOM, persisted `.offset` resets on truncated startup reopens, reused a per-client `replyBuf` scratch slice for UTF-16BE ACKs, added `apppush/spool_conformity_test.go`, propagated shutdown contexts via `context.WithoutCancel(ctx)`, bounds-checked Kerberos GSSAPI HMAC length (`gosec G115`), checked remaining SQL `rows.Close()` handles, deduplicated `sekictl audit` subcommands and table renderers, and resolved remaining `godoclint` stdlib links, `sloglint`, `perfsprint`, `intrange`, and `modernize` items.
- **Repo-wide audit parser conformity, safety & lint hardening (`audit`, `TermProto`, `charset`, `config`, `control`, `helperxml`, `logging`, `apppush`, `recorder`, `influx`, `adapters/timeaccess`, `cmd/sekictl`, `internal/sdnotify`, `sim`):** Updated `audit.ParseOutboundCommand` for 7-digit `Y0` records and `>3lk`/`>3L`/`>8E01`/`-00` commands, fixed `audit.ParseInboundRecord` 5-digit badge slicing on 30/31-byte bookings (`[25:30]`) plus `b0` and `A* sa`/`sb` handling, bounded `int→uint16`/`uint32`/`byte` conversions (`gosec G115`), used `binary.AppendUint16` in `charset`, switched `control`/`helperxml` listeners to context-aware `net.ListenConfig.Listen` (`noctx`), deduplicated audit readers and IPC handlers (`dupl`), added `nilaway` nil guards across `logging/syslog`, `apppush/spool`, `audit`, `recorder`, `config/stream_ini`, and `sekictl/render`, completed exhaustive enum switches, and checked all deferred `Close()` handles.
- **Order executor hardening, coalescing & conformity (`orders`, `TermProto`):** Enforced kernel-level `os.OpenRoot` audit path containment inside `DataDir` (blocking client-name traversal and symlink escapes), fixed partial-wildcard `(GID, DID)` filtering in `targetAddresses`, replaced substring `isMaster` checks with explicit `orderTypeMasterRecord`, shared `TermProto.BuildDSTFollowupRecords` between `TermProto.Engine` and `orders.Manager` with dynamic `RecordsTotal` tracking, added per-order execution timeouts (`Manager.SetOrderTimeout`), capped NACK storm error accumulation (`maxBatchSampleErrors = 5`), coalesced redundant pending `DateTimeWrite`/`DaylightSavingTime` orders, added zero-copy `orders.SplitBytes`, and widened panic recovery across the full `executeOrder` lifecycle (`orders/executor_conformity_test.go`).
- **Protocol conformity test suites (`TermProto/conformity_test.go`, `adapters/timeaccess/conformity_test.go`):** Added extensive golden/conformity tests for `ConfigData` baud/mode wire encoding, `0x0004` NACK retry & recovery, 4-step vs 3-step DST sync, 30-byte booking parsing (`BadgePos`, `ErrorByte`, `b0`, `A* sa`/`sb`), `bookings_*.dat` archive normalization, `>3p` weekday/flags/door bitmasks, `>3lk`/`>3L` formatting, and `SEND.REC` per-controller templates.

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

### Fixed
- **Serialized daemon config reloads (`cmd/sekid`):** Guarded `reloadAll` with a `sync.Mutex` so concurrent `/v1/{terminals,doors,groups}/reload` requests cannot interleave different config snapshots, and replaced its 11-value return signature with a typed `reloadSummary` struct.
- **Context-aware DNS & network I/O (`adapters/timeaccess`, `logging`):** Bounded Kerberos SPN CNAME lookup with a 3-second context timeout (`net.DefaultResolver.LookupCNAME`), switched TCP booking listener creation to `net.ListenConfig.Listen(ctx, ...)`, and threaded `ctx` into `SyslogHandler.dialLocked` via `net.Dialer.DialContext`.
- **Explicit cleanup error handling (`logging`):** Explicitly discarded `closeAll(closers)` on the syslog init unwind path.

### Changed
- **Deduplicated control reload handlers (`control`):** Consolidated `handleReloadTerminals`, `handleReloadDoors`, and `handleReloadGroups` into a shared `handleReload` helper.

## [0.5.20] - 2026-12-20

### Fixed
- **Generation-guarded DB read cache invalidation (`control`):** Added monotonic `dbReadCacheGen` on `control.Server` so `invalidateDBReadCache()` clears both cached entries and in-flight maps, preventing pre-reload/pre-sync SQL flights from repopulating stale snapshots into `dbReadCache`.
- **Actor RX pool drain on shutdown (`TermProto`):** Drained unread `inboundDatagram` items from `terminalActor.inCh` on exit so pooled `rxPayloadPool` buffers are returned immediately.

### Changed
- **Test loop-variable modernization (`TermProto`, `charset`, `config`, `control`, `helperxml`):** Removed obsolete pre-Go-1.22 `tc := tc` / `i := i` loop copies (`copyloopvar` = 0 issues).

## [0.5.19] - 2026-12-20

### Changed
- **Go 1.27.5 & tooling upgrade (`go.mod`, `.custom-gcl.yml`):**
  - Upgraded `go.mod` toolchain to `go 1.27.5` and `.custom-gcl.yml` to `golangci-lint` `v2.16.0` (with `nilaway` rebuilt for Go 1.27.5).
- **Short-TTL DB read cache & zero-alloc TermProto RX path (`control`, `TermProto`):**
  - Added a 5-second TTL read cache inside `coalesceDBRead` for `GET /v1/db/{badges,doors,groups}`, invalidated on `POST /v1/db/sync` and `POST /v1/{terminals,doors,groups}/reload`.
  - Added `TermProto.DecodeTo` and pooled `[MaxPacketLen]byte` RX buffers (`rxPayloadPool`) released cleanly on both inbound handling and ACK delivery paths.

### Fixed
- **Static analysis & correctness hardening (`cmd/sekictl`, `control`, `adapters/timeaccess`, `audit`, `helperxml`, `influx`, `recorder`, `pcapverify`, `config`, `seki.go`):**
  - Fixed `exitAfterDefer` in `cmd/sekictl/main.go` (`os.Exit(run())`) so `defer opts.close()` runs on error exits.
  - Replaced `context.Background()` with `context.WithoutCancel(r.Context())` in terminal probe waves (`G118`), checked all `sync.Pool.Get()` type assertions, wrapped errors with `%w`, placed `ctx` first in `callBookingSinkSafely` / `coalesceDBRead`, removed an ineffectual assignment in `adapters/timeaccess/record.go`, and resolved all `errorlint`, `forcetypeassert`, `gocritic`, `ineffassign`, `staticcheck`, and `nilaway` findings (0 issues).

## [0.5.18] - 2026-12-20

### Fixed
- **Panic safety, type-safe DB coalescing & uniform SQL query guards (`control`, `adapters/timeaccess`, `sim`, `cmd/sekictl`):**
  - Made `coalesceDBRead[T any]` generic (eliminating unchecked type assertions), added panic-safe `runSafeDBRead` around all parallel SQL goroutines in `handleDBGroups` and `offlineReader.ListGroups`, coalesced `GET /v1/db/doors` via shared `dbFlightSQLTerminals`, and added outer panic recovery to `sim.Terminal.loop`.
  - Unified `s.db == nil` checks and default `sqlPingTimeout` deadlines via `MSSQLStore.queryCtx(ctx)` across all read and write SQL methods.

### Changed
- **Audit buffer pooling & CRUD deduplication (`audit`, `control`, `cmd/sekictl`):**
  - Pooled JSON encoder buffers (`auditBufPool`, 8 KiB cap) in `audit.Trail.RecordConfigChange` and `RecordTerminalEvent`.
  - Unified `control.ReloadResponse` (aliasing `TerminalReloadResponse`, `DoorReloadResponse`, `GroupReloadResponse`), removed trivial `maybeReloadLive*` wrappers, extracted `printCRUDResult` across all 13 `sekictl` CRUD handlers, and exported `control.DayMaskNoneLabel`.

## [0.5.17] - 2026-12-20

### Fixed
- **Concurrency, panic recovery & query safety (`TermProto`, `orders`, `adapters/timeaccess`, `cmd/sekictl`, `cmd/sekid`):**
  - Synchronized `TermProto.Engine.Stop` with `actorsMu.Lock()` to prevent any concurrent `ReloadTerminals` from racing `e.wg.Add(1)` against `e.wg.Wait()`.
  - Added outer panic recovery to `orders.Manager` worker and backup scheduler goroutines, and propagated `cmd.Context()` into `sekictl debug simulate`.
  - Added consistent `s.db == nil` checks and `sqlPingTimeout` query bounds to `MSSQLStore.LoadActiveTerminals`, `LoadAccessRules`, `PopBadgeQueue`, and `PollAndClearFlag`.
  - Unified `sekid` reload callbacks (`reloadAll`) so terminal/door/group reloads always synchronize all config sections atomically, and preserved stricter existing config file permissions in `sekictl` `writeConfigOutput`.

### Changed
- **Performance, coalescing & code deduplication (`control`, `cmd/sekictl`, `config`, `audit`):**
  - Cached the opened SQL store and `dbo.TERMINALS` lookup across queries in `sekictl`'s `offlineReader` (closed via `PersistentPostRun` + `defer opts.close()`) and parallelized the 4 SQL reads in `offlineReader.ListGroups`.
  - Added panic-safe singleflight coalescing (`coalesceDBRead`) for concurrent `GET /v1/db/badges` and `GET /v1/db/groups` and parallelized the 4 SQL queries in `control.Server.handleDBGroups`.
  - Deduplicated CRUD save/reload/matching/formatting helpers (`saveEditedConfig`, generic `newReloadCmd`, `control.FindAccessGroup`, `accessGroupStateCell`, `companyLabel`) and promoted magic literals (`TEIndexStride`, `DayMask*`, `DefaultRuleFrom/To`, `DateLayoutISO`, `doorGroupBadgesColIdx`, `defaultReadLimit`/`maxReadLimit`).

## [0.5.16] - 2026-12-20

### Changed
- **Structural refactoring & separation of concerns (`config`, `control`, `TermProto`, `audit`, `adapters/timeaccess`, `cmd/sekictl`):**
  - Split `config/config.go` into `config.go`, `access.go`, and `validate.go`.
  - Split `control/server.go` into `server.go`, `server_terminals.go`, and `server_db.go` (matching `server_record_audit.go`).
  - Split `TermProto/engine.go` into `engine.go`, `engine_reload.go`, and `engine_batch.go`, and split `audit/audit.go` into `audit.go` and `reader.go`.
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
- **Terminal CRUD & live hot-reload (`TermProto`, `seki.go`, `control`, `cmd/sekid`, `cmd/sekictl`):**
  - Added `TermProto.Engine.ReloadTerminals` and `seki.Daemon.ReloadTerminals` to hot-reload terminal actors without restarting the UDP listener or interrupting unchanged terminals.
  - Added `POST /v1/terminals/reload` (`control.TerminalReloadResponse`, `Server.SetTerminalReloader`, `Client.ReloadTerminals`) wired in `sekid` to reload terminals from the active config file.
  - Added `sekictl terminal add`, `terminal modify <id|name|addr|ip>`, `terminal delete <id|name|addr|ip>`, and `terminal reload` with atomic YAML/JSON config persistence, full validation, and automatic live `sekid` hot-reload (with `--no-reload` and offline fallback).
- **Config auto-discovery & visual status styling (`cmd/sekictl`, `control`):**
  - Auto-discover `seki.{yaml,yml,json}` and sibling `TimeAccess.{yaml,yml,json}` (CWD → `./local/` → `/etc/seki/`) when `sekid` is unreachable, including config-only fallback for `sekictl doors`.
  - Enabled TTY-aware `tblx` color output (`NO_COLOR` / `TERM=dumb` compliant): green/red `ACCESS` badges in `doors` and muted grey rows for inactive doors (`!Active` / disabled controller) and disabled terminals in `terminal list`.

### Changed
- **CLI command group rename (`cmd/sekictl`):** Renamed `terminals` to `terminal` (aliases `term`, `t`) with subcommands `list`, `show`, `add`, `modify`, `delete`, and `reload`.
- **Config defaults (`config`):** Exported `(*Config).ApplyDefaults()` and defaulted omitted `device_range_start`/`device_range_end` to `did` when `did > 0`.

## [0.5.12] - 2026-12-20

### Changed
- **Native `gokrb5/v9` credential acquisition with keytab preference (`adapters/timeaccess`, `deploy/systemd`, `README.md`):**
  - Updated `adapters/timeaccess/krb5_auth.go` to use native `github.com/otuschhoff/gokrb5/v9` resolvers (`krbconfig.Load`/`LoadDefault`, `keytab.ResolveName`/`Load`/`LoadDefaultClient`/`LoadDefault`, `credentials.LoadCCache`, `client.NewFromDefaultCCache`), supporting keytab, credential cache, and username/password methods while preferring keytab and inferring principal/realm from keytab entries when omitted.
  - Updated default `TimeAccess.Config.SQLDSN` and `deploy/systemd/sekid.service` to use the dedicated least-privilege `CORP\svc_seki` keytab (`/etc/seki/svc_seki.keytab`, `KRB5_CLIENT_KTNAME`/`KRB5_KTNAME`), added `*.keytab` to `.gitignore`, and documented least-privilege T-SQL grants in `README.md`.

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
- **Probe coalescing, panic safety, single-trip SQL check & capture limits (`control`, `TermProto`, `influx`, `adapters/timeaccess`, `pcapverify`, `cmd/sekictl`):**
  - Added singleflight coalescing (`probeFlights`, detached via `context.WithoutCancel` + `terminalProbeTimeout`), per-goroutine panic recovery, and bounded concurrency (`maxProbeConcurrency = 32`) in `control.Server.handleProbeTerminals`.
  - Surfaced live hardware `ObservedProgram` from `SV` replies on `TermProto.TerminalHealth` and preferred it in `TerminalInfoFromConfig` and terminal probe results.
  - Verified InfluxDB v2 bucket existence by decoding `/api/v2/buckets` JSON in `influx.CheckHealth` (preventing false positives on empty bucket lists) and deduplicated client construction via `buildInfluxClient`.
  - Consolidated `MSSQLStore.VerifySchema` from 18 sequential SQL queries into a single `VALUES` round-trip, added a 512 MiB safety cap (`maxCaptureFileBytes`) in `pcapverify`, and extracted named status constants in `cmd/sekictl/commands_check.go`.

## [0.5.7] - 2026-12-19

### Changed
- **Restructured `sekictl` CLI into `config`, `check`, and `debug` command trees (`cmd/sekictl`, `deploy/systemd/sekid.service`, `README.md`):**
  - Replaced flat commands (`init-config`, `import-ini`, `validate-config`, `verify-pcap`, `sim-terminal`) with structured groups: `config {init, import, validate, convert}`, `check {preflight, terminal, db, influx}`, and `debug {pcap {decode, encode, re-encode}, terminal simulate}`.

### Added
- **Readiness & diagnostic checks (`seki`, `control`, `adapters/timeaccess`, `influx`, `pcapverify`, `cmd/sekictl`):**
  - Added active non-destructive TermProto `T8` terminal reachability probing (`Daemon.ProbeTerminal`, `POST /v1/terminals/probe`, `sekictl check terminal [id]`) with passive fallback in read-only mode.
  - Added read-only SQL Server schema & permission verification (`MSSQLStore.VerifySchema` via `OBJECT_ID` + `HAS_PERMS_BY_NAME`, `sekictl check db`), InfluxDB v2 `/health` + bucket auth verification (`influx.CheckHealth`, `sekictl check influx`), all-in-one `sekictl check preflight`, and `pcapverify.DecodeFile`/`DecodeBytes` for `debug pcap decode` and `debug pcap encode`.

### Fixed
- **YAML parser hardening (`config`):** Merged AST validation and conversion into a single-pass `convertYAMLNode` enforcing depth (`32`) and node-budget (`50,000`) DoS limits, rejecting non-scalar YAML mapping keys, and unifying `DisallowUnknownFields()` across both JSON and YAML configs.

## [0.5.6] - 2026-12-19

### Added
- **YAML 1.2 configuration support with strict quoting validation (`config`, `adapters/timeaccess`, `cmd/sekid`, `cmd/sekictl`):**
  - Added `gopkg.in/yaml.v3` and `config.UnmarshalConfig` / `config.MarshalYAML` so `seki.json` / `seki.yaml` / `seki.yml` and `TimeAccess.json` / `bridge.yaml` / `TimeAccess.yml` are all supported transparently (including `#` comments).
  - Enforced AST-level quoting checks on YAML load rejecting unquoted scalars for notorious fields (`program_number`, `nightly_backup_time`, `sync_times`, `ip`, `host_ip`, `client_name`, `stream_name`, `streams`, `encoding`, `wire_encoding`, `line_separator`, `shutdown_operating_mode`, `blacklist`), duplicate YAML keys, and unknown fields.
  - Added `--format json|yaml` and `--out` auto-detection to `sekictl init-config` and `sekictl import-ini`, automatically double-quoting all notorious string fields in emitted YAML.

## [0.5.5] - 2026-12-19

### Fixed
- **Minor polish & resource cleanup (`adapters/timeaccess`, `cmd/sekictl`, `TermProto`, `sim`):**
  - Combined `bookings_*.dat` audit line + CRLF into a single `WriteString` call with named `bookingAuditDateLayout`, and made `safePrefix` zero-allocation via `utf8.DecodeRuneInString`.
  - Closed IPC client transports (`defer cl.Close()`) and reused a single client instance across all mutating/streaming `sekictl` subcommands (`ping`, `db sync`, `monitor`, `record`, `audit`), and reused `defaultConfigFile` in `validate-config`.
  - Clarified `TermProto.Engine.SyncDST` doc comment on `T8` / `IsDSTExtended` and logged UDP ACK write errors in `sim.Terminal`.

## [0.5.4] - 2026-12-19

### Fixed
- **Resilience, zero-reflection recording, symlink safety & lifecycle cleanup (`logging`, `recorder`, `audit`, `seki`, `config`, `control`, `apppush`, `adapters/timeaccess`, `cmd/sekid`, `cmd/sekictl`):**
  - Added a 5s reconnect cooldown (`syslogReconnectCooldown`) and shared connection state in `logging.SyslogHandler` so an unreachable TCP syslog sink cannot stall logging callers, plus named defaults.
  - Replaced per-packet `json.Marshal`/`hex.EncodeToString` in `recorder.Recorder.Record` with pooled (`recordLinePool`) direct byte formatting, and rejected symlinks in both `recorder` and `audit` file listing and single-file reads.
  - Added `Config.RecordingDir()`, `Config.AuditDir()`, `Config.OrdersPath()`, and `TimeAccess.DefaultBufferFileName` to deduplicate daemon/CLI path resolution, replaced repeated cleanup in `seki.New` with a `defer` rollback guard, and added a defensive `len(line) == 0` guard in `BufferedStore.readNextBufferedLine`.
  - Added `control.Client.Close()`, direct single-terminal lookup in `control.Server.handleGetTerminal`, a 10s default SQL ping timeout in `sekid`'s `TimeAccessDBProvider.DBHealth`, and drop accounting in `apppush.Client.HandleBooking`.

## [0.5.3] - 2026-12-19

### Fixed
- **Security, panic recovery, allocation & scalability hardening (`influx`, `recorder`, `audit`, `control`, `adapters/timeaccess`, `TermProto`, `helperxml`, `cmd/sekictl`):**
  - Escaped backslashes (`\` → `\\`) in InfluxDB v2 Line Protocol tag values and measurement prefixes, precomputed static tags/prefix in `NewSender`, pooled payload buffers (`sync.Pool`), and replaced `fmt.Fprintf` with `strconv.AppendInt`/`AppendUint`.
  - Made `recorder.Recorder.Status()` and `audit.Trail.Status()` O(1) via incremental size/file-count tracking, logged file `Close()` errors on disable/rotate/write failures, deduplicated audit stream toggle logic, and added read-only directory inspection helpers (`ListFilesInDir`, `ReadEntriesFromDir`, `ReadConfigEntriesFromDir`, `ReadTerminalEntriesFromDir`, and `TimeAccess.ReadBufferStats`).
  - Added structured `slog` panic-recovery middleware on `control.Server`, exported `control.TerminalInfoFromConfig`/`MatchTerminal` to deduplicate offline mapping, cached `seki.json` via `sync.Once` in `offlineReader`, added a 10s default SQL ping timeout in offline `db health`, and wired `root.Version` so `sekictl --version` works.
  - Bounded `TermProto.Engine.Stop` per-terminal operating-mode shutdown fan-out (`maxShutdownConcurrency = 32`) and pooled `helperxml.Server.writeResponse` byte buffers.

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
- **Recorder & audit hot-path performance, safety & error handling (`recorder`, `audit`, `TermProto`, `seki`, `control`, `cmd/sekictl`):**
  - Moved retention scans in `recorder.Recorder` and `audit.Trail` from every packet/write to rotation boundaries and `SetMaxBytes` (eliminating O(N) directory scans on the hot path).
  - Protected actively open daily audit files from unlinking during `audit.Trail.SetMaxBytes`, checked `bufio.Scanner.Err()` in recording and audit readers, and extracted generic `readAuditEntries[T]` to deduplicate config/terminal audit reads.
  - Wrapped `TermProto.Engine` `RawIOHook` and `ConfigAuditHook` calls in `recover()` helpers (`invokeRawIOHook`/`invokeConfigAuditHook`) and deduplicated 4-byte TermProto header parsing.
  - Validated `?limit=` query parameters on IPC entry endpoints, added `int64` overflow protection in `parseByteSize`, and propagated `rec.Close()`/`auditTrail.Close()` errors in `Daemon.Stop`.

## [0.5.0] - 2026-12-19

### Added
- **Rotating raw UDP I/O recorder (`recorder/`, `TermProto`, `seki`, `control`, `cmd/sekictl`):**
  - Added `recorder.Recorder` capturing byte-for-byte inbound (`rx`) and outbound (`tx`) TermProto UDP datagrams in size-rotated NDJSON segment files (`rawio-YYYYMMDD-HHMMSSZ-NNNN.ndjson`) for post-mortem debugging and offline protocol replay, with automatic oldest-segment retirement when exceeding configurable `max_bytes`.
  - Added runtime IPC control (`/v1/recording/{status,config,files,entries}`) and `sekictl record status|enable|disable|set-max-size|list|show` with `tblx` tables and CSV/JSON/XLSX export.
- **Persistent authorization/config & terminal-event audit trails (`audit/`, `TermProto`, `seki`, `control`, `cmd/sekictl`):**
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
- **Direct native TimeAccess ↔ Terminal path (`TermProto`, `seki`, `adapters/timeaccess`):** Added controller-parallel `SendBatches`, `BroadcastCommit`, `SyncDateTime`, `SyncDST`, `Addresses`, and `WithAppPush(bool)` on `TermProto.Engine` / `seki.Daemon`, plus `DirectProvisioner` and native struct builders (`BuildMasterRecordBatches`, `BuildAccessRuleBatches`) so `sekid` drives terminals directly in memory with zero LegacyBridge staging-file, UTF-16LE, `orders.json`, or TCP `:3001`/`:3005` serdes (while retaining full legacy LegacyBridge protocol support in the library).

### Changed
- **Binary consolidation & cleanup (`Makefile`, `README.md`, `adapters/timeaccess`):** Removed the superseded `adapters/timeaccess/cmd/TimeAccess-seki` binary and `deploy/systemd/TimeAccess-seki.service` (keeping `sekid` + `sekictl` as the sole binary pair), deduplicated `fsutil.AtomicWriteFile` and `record.go` builders (`BuildSendRec` / `BuildZutrittFiles`), updated `MSSQLStore.refreshBadgeCache` to incrementally refresh/warm instead of clearing on every sync, and updated `README.md`.

### Fixed
- **Concurrency, logging, DST & safety hardening (`adapters/timeaccess`, `logging`, `TermProto`, `cmd/sekid`, `control`):**
  - Split `BufferedStore` `fileMu` from `replayMu` so slow SQL replays never block live booking appends, re-stated before spool compaction, kept `appendFile` open across appends, and made `StartReplay`/`StopReplay` idempotent.
  - Sanitized CR/LF in RFC 5424 syslog output, added recursive `slog.KindGroup` formatting, shared `appendFormattedAttrs` across `syslog` and Windows Event Log, and logged a warning when OS logging falls back.
  - Ensured `TermProto.Engine.SyncDST` sends `T8` before evaluating `IsDSTExtended(addr)`, propagated `--read-only-terminals` into `sekid`'s embedded `InMemoryTransport`, set `slog.SetDefault` for `systemd` watchdog logs, and added nil-daemon and pre-header JSON marshal guards in `control.Server`.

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
- **TermProto & protocol cleanup (`TermProto`, `apppush`, `helperxml`, `adapters/timeaccess`):** Extracted `terminalActor.sendReply`, eliminated `[]rune` allocation in read-only prefix logging, named protocol constants (`svProgramOffset`, `recordTypeIdx`, `handshakeMarker`, `disconnectMarker`, `statusKeepaliveMarker`), and rate-limited max-connection rejection warnings in `helperxml.Server` and `NetworkTransport`.

### Fixed
- **Error handling & duplicate event fix (`adapters/timeaccess`, `orders`):** Removed a duplicate `WriteEvent` call at the end of `Bridge.SyncNow`, propagated `RowsAffected()` and numeric `ParseFloat` errors in `MSSQLStore`, logged non-EOF read and `<ACK>`/`<NAK>` write errors in `NetworkTransport.handleBookingConn`, and logged invalid `backup_time` in `orders.Manager.backupLoop`.

## [0.3.3] - 2026-12-18

### Added
- **UDP dropped-packet metric & env DSN override (`TermProto`, `observability`, `adapters/timeaccess`):** Exported `Engine.DroppedPackets()` (`seki_udp_dropped_packets_total` in `/metrics`), added `TIMEACCESS_SQL_DSN` environment variable override in `TimeAccess.LoadConfig`, and added a 5-minute TTL badge-lookup cache (`maxBadgeCacheEntries = 10000`, invalidated on `LoadActiveEmployees`) in `MSSQLStore`.

### Changed
- **UTF-16 consolidation & allocation trims (`charset`, `orders`, `apppush`, `helperxml`, `adapters/timeaccess`):**
  - Consolidated `DecodeUTF16LE`, `EncodeUTF16LEWithBOM`, and bounded `ReadUTF16BELine` (with scratch-buffer reuse and stack `[128]uint16` decode fast-path) into `charset`, removing duplicate implementations from `orders/splitter.go`, `apppush/client.go`, `adapters/timeaccess/record.go`, and `adapters/timeaccess/transport_network.go`.
  - Kept the daily `bookings_YYYYMMDD.dat` audit file handle open on `TimeAccess.Bridge` (auto-rotating daily and closing in `Stop`), replaced `leftPadZero`/`fmt.Fprintf` with direct `writeZeroPadded` writes into `strings.Builder`, returned `string` directly from `helperxml.readHelperLine`, and coalesced simultaneous `FLAGS` `5555` + `5556` triggers into one sync.
  - Replaced magic numbers with named constants (`actorInQueueCap`/`actorSendQueueCap`/`actorAutoReplyCap`, `AllTerminals`, `logPrefixRunes`, `TermProtoFileHeader`, `badgePadWidth`, `groupPadWidth`).

### Fixed
- **Security, error visibility & cancellation (`helperxml`, `orders`, `adapters/timeaccess`):**
  - Explicitly disabled XML internal entity expansion (`dec.Entity = map[string]string{}`) in `helperxml` and `NetworkTransport.sendHelperCmd`.
  - Wrote `TimeAccess-seki init-config` atomically with `0600` permissions, added a warning on group/world-readable config files, bounded `sync-now` shutdown with `seki.DefaultShutdownTimeout`, added `safeFloatToInt` bounds checks for SQL `PENR`/`AWPENR`, logged previously ignored audit/`WriteEvent`/`Fehler.dat` errors at `Warn`, and added explicit `ctx.Err()` checks inside `orders.dispatchBatches`.

## [0.3.2] - 2026-12-18

### Fixed
- **TimeAccess SQL schema & atomic badge queue (`adapters/timeaccess/store_mssql.go`):** Fixed `dbo.PERSONAL` column names to live-verified `PEAUSWEIS` (`CAST(PEAUSWEIS AS bigint)`) and `PEZUTRITT`, chunked `LoadActiveEmployees` badge-queue filters in batches of 500 to stay within SQL Server's 2,100-parameter limit, and replaced `SELECT` + `DELETE` in `PopBadgeQueue` with atomic `DELETE FROM dbo.AUSWEISWARTESCHLANGE OUTPUT DELETED.AWFINR, DELETED.AWPENR`.
- **ACK-after-persist & XML/network hardening (`adapters/timeaccess/transport_network.go`):** Deferred TCP `:3005` `<ACK>` until `onBook` succeeds (returning UTF-16BE `<NAK>` on persistence failure so Seki retains the swipe in its spool), replaced `fmt.Sprintf(..., %q)` XML formatting with `encoding/xml.Marshal` so Windows paths are not corrupted, added `maxBookingConns = 16` semaphore, read deadlines, `context.AfterFunc` cancellation, panic recovery, bounded `readUTF16BELine` (`64 KiB` / `maxLeadingNULs = 4`), and atomic temp-file writes for staged files and `Fehler.dat`.
- **TermProto commit records & timezone/PII safety (`adapters/timeaccess/record.go`, `config.go`, `bridge.go`):** Added `<addr> Y9` and `<addr> >9` commit lines to `BuildSendRec` and `BuildZutrittFiles`, added validated `Timezone` config (default `Europe/Berlin`), redacted raw booking payloads and employee badge IDs from logs, and added per-tick panic recovery in background poll loops.

## [0.3.1] - 2026-12-18

### Added
- **Multi-module build & test coverage (`Makefile`, `adapters/timeaccess`):** Extended `make vet`, `make test`, `make build-linux`, and `make build-windows` to cover both `seki` and `adapters/timeaccess` (`TimeAccess-seki`), added `adapters/timeaccess/cmd/TimeAccess-seki/cli_test.go`, and added `deploy/systemd/TimeAccess-seki.service`.

### Changed
- **Adapter transport split & workspace hygiene (`adapters/timeaccess`, `.gitignore`):** Split `adapters/timeaccess/transport.go` into `transport.go`, `transport_inmem.go` (forwarding `Subcommand`), and `transport_network.go`, synced `TimeAccess-seki` default version with `seki`, and untracked/gitignored local `go.work` and `go.work.sum`.

## [0.3.0] - 2026-12-18

### Added
- **Wire protocol specification (`PROTOCOL.md`):** Documented TermProto 2-byte addressing, all `UDP :30464` binary `DataBlock` layouts and ASCII commands, `TCP :3001` UTF-16BE Helper XML requests/responses, `TCP :3005` UTF-16BE handshake/booking/ACK framing, and staging/audit file encodings; expanded package and function doc comments across the library.
- **Full Daylight Saving Time & operating-mode support (`TermProto/dst.go`, `orders`, `config`):**
  - Implemented `TermProto.NextDSTTransition` and `TermProto.FormatDSTRecord` supporting both 14-char legacy (`[660]` `AccessCtrl-9290`) and 23-char extended (`[666]`/`[751]` `AccessCtrl-AC3`/`HR1`) `>3E01` DST records, executed as the 3-step `T8` → `>3E01...` → `>9` sequence.
  - Added `Config.Timezone` (default `"Europe/Berlin"`), `TerminalConfig.ProgramNumber` / `DSTExtended`, `OperatingModeWrite` (`Online`/`T0`, `Offline`/`T1`, `Autonomous`/`T2`), and `OrderRequest.Data` for in-memory staging payloads.
- **TimeAccess adapter module (`adapters/timeaccess`, `go.work`):** Added composable TimeAccess `TimeAccess` bridge supporting both embedded in-memory (`InMemoryTransport`) and standalone TCP/file (`NetworkTransport`) modes.

### Fixed
- **TermProto wire & staging protocol parity (`apppush`, `TermProto`, `orders`, `config`):**
  - Fixed inbound `DataEight` blacklist filtering in `apppush.IsBlacklisted` to inspect index `3` (`record.substring(3, 4)`), properly filtering real hardware status frames (`@@0SV1...`, `@@0>9`, `@@0U8`) while forwarding bookings (`AN0A01...`, `CC0B11...`).
  - Added `<-c <Client> -s <Stream>>` TCP `:3005` connect handshake (awaiting `<ACK>`) and corrected graceful disconnect frame to `<-e>`.
  - Fixed graceful shutdown operating-mode command from `" >0"` to `" T1"` (`Offline`) and sent it across all configured RS-485 sub-terminals as well as master controllers.
  - Added automatic `U8` → `U1YYMMDDHHMMSS` terminal clock-request handling inside `TermProto.terminalActor` (without forwarding `U8` as a booking) and dynamic `observedProgram` capture from `SV` status replies.
  - Appended `<subAddr> Y9` master-record commits to RS-485 sub-terminals during stream-wide `MasterRecordDownload`, and continued sending remaining batch records (including trailing `>9` commits) after a mid-batch `0x0004` NACK while still marking the order `FinishedError`.
  - Updated `config.ImportStreamINI` to preserve `ProgramNumber`, `SubterminalsRange`, and `DIN66003` while skipping `BaseTerminal` sub-terminal duplicate sections.

## [0.2.2] - 2026-12-18

### Fixed
- **Order manager stop guard (`orders`):** Exported `ErrManagerStopped` and rejected `SubmitOrder` calls after `Manager.Stop()` so stopped managers cannot persist orphaned `Pending` orders.
- **CLI shutdown logging & atomic config write (`cmd/seki`):** Logged `"seki stopped with errors"` when `Daemon.Stop()` fails (instead of unconditionally logging `"stopped cleanly"`), updated log prefixes from `seki` to `seki`, and switched `init-config --out` to `fsutil.AtomicWriteFile`.
- **Buffer capacity retention (`helperxml`):** Passed `*[]byte` to `readHelperLine` so grown UTF-16BE line buffers are reused across subsequent lines on the same connection.

## [0.2.1] - 2026-12-18

### Fixed
- **Bounds & input safety (`apppush`, `internal/sdnotify`):** Capped leading UTF-16BE NUL padding in `apppush.readReplyLine` (`maxLeadingNULs = 4`), added `maxWatchdogUSec` overflow guard in `sdnotify.WatchdogInterval`, and stripped `\r` as well as `\n` in `sdnotify.Ready`.

### Changed
- **UTF-16BE deduplication & allocation trims (`charset`, `orders`, `apppush`, `helperxml`):**
  - Reused `charset.DecodeUTF16BE` and `charset.AppendUTF16BE` in `orders/splitter.go` and added a pure 7-bit ASCII fast-path in `charset.DecodeUTF16BE`.
  - Cached `utf16be`/`lineSep` once in `apppush.NewClient`, used a stack `[64]byte` buffer in `readReplyLine`, reused a per-connection `lineRaw` buffer in `helperxml.readHelperLine`, and removed string concatenation in `helperxml.Server.writeResponse`.

## [0.2.0] - 2026-12-18

### Added
- **Native `systemd` service support (`internal/sdnotify`, `cmd/seki`, `deploy/systemd/seki.service`):** Added pure-Go `sd_notify(3)` readiness (`READY=1`, `STATUS=...`), watchdog (`WATCHDOG=1` at `WATCHDOG_USEC/2`), and `STOPPING=1` notifications over `NOTIFY_SOCKET`, wired into `seki run`, along with a hardened `Type=notify` `seki.service` unit file and installation docs in `README.md`.
- **LegacyBridge UTF-16BE TCP framing (`charset`, `helperxml`, `apppush`, `config`):** Added UTF-16BE wire encoding support (`AppPushConfig.WireEncoding`, `charset.AppendUTF16BE`/`EncodeUTF16BE`/`DecodeUTF16BE`), 16-byte `LegacyBridgeACK` handling, graceful `<-e` session-end frame on close, automatic UTF-16BE detection on TCP `:3001`, and strict 23-character `ORDER_YYYYMMDDHHMMSSmmm` order IDs.
- **Complete package test coverage (`sim/terminal_test.go`, `orders/manager_test.go`, `helperxml/server_test.go`):** Added dedicated unit tests for `sim` and separated manager/server test suites so all 13 packages have unit tests.

### Changed
- **Module layout standardization:** Standardized root Go module layout, imports, and documentation.
- **File structure & separation of concerns:** Split `orders/manager.go` into `manager.go` + `executor.go`, split `apppush/client.go` into `client.go` + `spool.go`, renamed `TermProto/terminal_fsm.go` → `TermProto/actor.go`, and exported `seki.DefaultShutdownTimeout`.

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
- **Library + thin CLI split:** Promoted reusable packages (`TermProto`, `orders`, `helperxml`, `apppush`, `observability`, `config`, `charset`, `pcapverify`, `sim`) out of `internal/` (keeping `internal/fsutil` private) and refactored `cmd/seki` into a thin Cobra CLI consuming `package seki`. Updated `README.md` with library embedding instructions.

### Fixed
- **Immediate TCP `:3001` idle-connection drain on shutdown (`helperxml`):** Added `context.AfterFunc` read-deadline cancellation in `Server.handleConn` so idle clients do not stall `Daemon.Stop()` for up to 30 seconds.

## [0.0.8] - 2026-12-18

### Fixed
- **Non-blocking shutdown & spool rotation (`internal/TermProto`, `internal/apppush`, `internal/helperxml`, `internal/orders`):**
  - Added `doneCh` + `ErrEngineStopped` in `terminalActor.SendRecord` so concurrent callers cannot block after `Engine.Stop()`.
  - Fixed external spool file rotation in `apppush.drainSpool` to reset and persist `offset = 0` on both `!os.SameFile` rotation and truncation (`saveOffset` now accepts `off >= 0`).
  - Made `Stop()` idempotent via `atomic.Bool` across `apppush.Client`, `helperxml.Server`, and `orders.Manager`.
- **Simulator panic resilience & UTF-8 safety (`internal/sim`, `internal/TermProto`):** Scoped panic recovery per datagram in `sim.Terminal`, switched history caps to in-place `copy` shifting to avoid retaining evicted strings, and made `readOnly` log prefix truncation UTF-8 rune-safe.

### Changed
- **Allocation reduction (`internal/orders`, `internal/helperxml`):** Replaced 4-allocation `WriteAuditFiles` UTF-16 BE conversion with single-allocation `encodeLinesUTF16BEWithBOM`, and eliminated extra string concatenation in `helperxml.Server.writeResponse`.

## [0.0.7] - 2026-12-18

### Fixed
- **Deterministic ordering & strict config validation (`internal/config`, `internal/orders`):**
  - Added `net.SplitHostPort` validation for `udp_listen`, `helper_listen`, `metrics_addr`, and `app_push.target_addr`, plus `DeviceRangeStart <= DeviceRangeEnd <= MaxTermProtoID` and overlapping sub-terminal range checks; exported `config.BackupTimeLayout`.
  - Made `ImportStreamINI` deterministic (sorted sections and terminals by `(GID, DID, Name)`), broadened secret stripping (`password`, `passwd`, `pwd`, `secret`, `token`), and validated imported configs.
  - Sorted per-controller `[]termBatch` slices by TermProto address before dispatch and isolated per-tick panic recovery in `backupLoop`.
- **Bounds & context safety (`internal/TermProto`, `cmd/seki`):** Enforced `MaxPacketLen` on `BlockDataAck` encoding, named `ConfigRequestVerLen` and `DataAckHdr`, and made `sim-terminal` startup delay context-aware.

### Changed
- **Zero-alloc UDP TX & persistent spool tailer (`internal/TermProto`, `internal/apppush`):**
  - Added `TermProto.EncodeTo(dst, pkt)` and dedicated non-aliasing `txBuf`/`cmdBuf` arrays on `terminalActor` for zero-allocation UDP transmissions.
  - Kept a persistent `*os.File` + `*bufio.Reader` (`spoolTailer`) open in `apppush.spoolPushLoop` with external rotation/truncation detection and partial-line rewind, and reused `pushBuf` in `sendOne`.
- **Security & tests (`internal/helperxml`, `internal/fsutil`, `internal/config`):** Added a non-loopback bind warning on `helperxml.Server`, unit tests for `fsutil.AtomicWriteFile`, and expanded config validation tests.

## [0.0.6] - 2026-12-18

### Fixed
- **Live TermProto hardware protocol alignment (`internal/TermProto`, `internal/orders`, `internal/helperxml`, `internal/sim`):**
  - Updated `DataAck` (`0x0013`) status handling to accept real hardware ACK `0x0003` (`AckStatusOK`) and reject `0x0004` (`AckStatusNACK`), verified against a 7,470-packet live production capture (`100%` byte-for-byte round-trip).
  - Added auto-detection for UTF-16 LE (`PARA.rec`, `ZUTRITT.*`), UTF-16 BE, UTF-8 BOM, and ISO-8859-1 (`SEND.REC`) staging files, recorded `000-00` reset headers, and emitted UTF-16 BE with BOM audit split files per standard UTF-16 BE audit layout.
  - Added RS-485 sub-terminal (`DeviceRangeStart..DeviceRangeEnd`) address routing (`@A`–`@H`, `AA`–`AP`) onto master controller actors (`Engine.Addresses`, `Engine.ControllerKey`).
  - Implemented fileless/broadcast orders (`DateTimeWrite` → `U1YYMMDDHHMMSS`, `DaylightSavingTime` → `T8`, `TransparentDataDownload` `000-00` + `>9` broadcast, `ShutdownStream`) and graceful `FinishedOK` skipping for unconfigured `ParameterDownload` targets (`GID 4/5/6`).
  - Matched real `Helper` XML request/response schema (`<?xml version="1.0" encoding="iso-8859-1"?>`, nested `<Order Command="..." .../>`, `<Client ClientName="..."/>`, `<Stream StreamName="..."/>`, `<Order SectionName="..." Status="..."/>`, `Section` attribute on `ReadOrderStatus`) and fixed multi-line framing when nested `<Order .../>` elements are present.
- **Panic resilience & bounds safety (`internal/TermProto`, `internal/orders`, `internal/apppush`, `internal/pcapverify`):**
  - Added panic recovery to parallel offline shutdown and per-controller order workers, converted loop-level recoveries to per-event/per-iteration recoveries so actors/workers never exit into a zombie state, and replaced `uint32`→`int` capture length casts with overflow-safe `uint64` bounds checks.

### Security
- **Kernel-enforced staging containment (`internal/orders`):** Replaced `filepath.EvalSymlinks` validation with Go `os.OpenRoot(cfg.StagingDir)` to eliminate symlink traversal and TOCTOU races.
- **PII log redaction (`internal/TermProto`):** Redacted full master records in `readOnly` mode logs to 4-byte command prefix + length.

### Changed
- **Concurrency, batching & allocations (`internal/orders`, `internal/apppush`, `internal/charset`, `internal/helperxml`, `internal/observability`, `internal/fsutil`):**
  - Grouped order batches per physical controller IP to eliminate sub-terminal `sendCh` contention, avoided full-file `orders.json` fsync on transient `Running` state (`PutMemoryOnly`), batched `.offset` persistence (`offsetFlushBatch = 32`), and added `context.AfterFunc` deadline cancellation on in-flight `:3005` sends.
  - Added ASCII fast-paths in `charset.Decode`/`Encode`, switched `helperxml.Server` framing to `bytes.Buffer`, wired `BaseContext` + pre-sized metrics buffer + `time.RFC3339` in `observability.Server`, and extracted shared `internal/fsutil` (`AtomicWriteFile`, `DirPerm`, `FilePerm`).
  - Ignored `captures/` in `.gitignore` to prevent committing raw production badge/employee captures.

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

### Security
- **Strict single-line frame cap (`internal/helperxml`):** Wrapped TCP connections in a per-frame `io.LimitedReader` (`64 KiB + 1`) so an attacker sending a single giant line without `\n` cannot bypass `maxFrameBytes`.
- **HTTP server hardening (`internal/observability`):** Scoped endpoints to `GET /healthz` and `GET /metrics`, configured `ReadTimeout` (`5s`), `WriteTimeout` (`10s`), and `IdleTimeout` (`60s`), and added panic recovery.

### Fixed
- **Partial-startup cleanup (`cmd/seki`):** Registered `defer` unwind hooks after starting each daemon component so partial startup errors cleanly close already-started services, logged `Stop()` errors at `Warn` level, and removed global `slog.SetDefault` mutation from `PersistentPreRunE`.
- **Zero-alloc spooling & cleanup:** Reused `spoolBuf []byte` with `time.AppendFormat` in `apppush.appendSpool`, switched `observability.handleMetrics` to `io.WriteString`, deduplicated NUL-terminator payload trimming (`copyTrimNUL`) in `internal/TermProto/datablock.go`, logged queue-full rollback errors in `internal/orders/manager.go`, and added panic recovery + structured `slog` attributes to `internal/sim/terminal.go`.

## [0.0.3] - 2026-12-18

### Security
- **Staging-directory path containment (`internal/orders`):** `WriteOrderDirect` now resolves symlinks and enforces that `File` stays within `cfg.StagingDir`, preventing arbitrary host file reads over TCP `:3001`.
- **Bounded TCP `:3001` server (`internal/helperxml`):** Enforced `64 KiB` max frame size and `16` max concurrent connections semaphore to mitigate memory/goroutine DoS.
- **Strict `GID`/`DID` validation (`internal/helperxml`, `internal/TermProto`):** Rejected non-integer or out-of-range (`0..63`) `GID`/`DID` values with `NACK` instead of wrapping `byte(...)`.

### Fixed
- **Graceful `Offline` shutdown (`internal/TermProto`):** Derived `Engine` lifecycle context via `context.WithoutCancel` and made `Stop()` idempotent so parallel `Offline` (`>0`) commands actually reach all terminals after `SIGINT`/`SIGTERM`.
- **Caller context propagation (`internal/TermProto`):** Propagated caller `ctx` into `terminalActor` send requests so canceled callers abort retries immediately; reused a single `time.Timer` across retry attempts.
- **Panic safety & error handling:** Replaced per-packet `netip.MustParseAddr` with pre-parsed `netip.Addr`, added `defer recover()` with stack trace logging to all long-lived goroutines, logged `orders.Store.Put` errors, rolled back orphaned `Pending` orders on queue-full, validated durations in `apppush.NewClient`, and checked `strconv.Atoi` errors in `ImportStreamINI`.

### Changed
- **Performance & scalability:** Fanned out multi-terminal order pushes concurrently across terminal actors, kept `apppush` spool `*os.File` open persistently, pruned `orders.json` beyond 500 retained orders, converted hot-path `terminalActor` counters to `atomic.Uint64`, and used `strings.Builder` in `WriteAuditFiles`.
- **Deduplication & cleanup:** Centralized `TermProto.FormatAddress` / `TermProto.ParseAddress`, replaced 4 `*Duration()` wrappers with `config.Duration` JSON type, promoted magic numbers/strings to named constants across `config`, `TermProto`, `orders`, `helperxml`, `apppush`, and `pcapverify`, and removed unused `SendReset`, `ServerIPAddr`, and `marshalAnswer`.

## [0.0.2] - 2026-12-18

### Changed
- **Consumer-side interfaces (`internal/orders`, `internal/helperxml`, `internal/observability`):**
  - Removed the 9-method provider-side `orders.ControlPlane` interface (which exceeded `interfacebloat: max 5`).
  - Introduced focused 4-method `helperxml.StreamController` and `helperxml.OrderController` interfaces and renamed `HelperCommand`/`HelperAnswer` to `helperxml.Command`/`helperxml.Answer`.
  - Decoupled `observability.Server` from concrete `orders.Manager` and `apppush.Client` types using three 1-method interfaces (`HealthSource`, `OrderMetrics`, `PushMetrics`).
- **Package separation of concerns:**
  - Split `internal/helperxml` into `protocol.go` (XML codec, `Handler`, command dispatch) and `server.go` (TCP listener and framing).
  - Split `internal/config` into `config.go` (schema, load, validation), `defaults.go` (`DefaultConfig`), and `stream_ini.go` (`ImportStreamINI`).

### Added
- **Unit tests:** Added dedicated tests for `internal/config` (`config_test.go`), `internal/helperxml` (`protocol_test.go`), `internal/apppush` (`client_test.go`), and `internal/observability` (`server_test.go`).
- **Project tooling & documentation:** Added `Makefile` (`vet`, `test`, `fmt`, `lint`, `build-linux`, `build-windows`) and `README.md`.

## [0.0.1] - 2026-12-18

### Added
- **Unified Go daemon (`cmd/seki`):** Single static, zero-dependency (`CGO_ENABLED=0`) Go 1.27.1 binary for managing TermProto-compatible door access and time-attendance terminals with built-in Helper XML and booking stream support.
- **TermProto UDP wire codec & actor engine (`internal/TermProto`):**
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
- **Tests:** Race-checked unit and full end-to-end integration tests (`TCP :3001 XML -> orders.Manager -> UDP TermProto.Engine <-> sim.Terminal -> apppush -> mock TCP :3005 <ACK>`).
