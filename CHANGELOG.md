# Changelog

All notable changes to `seki` are documented in this file.
Format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/) and Semantic Versioning.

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
