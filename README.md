# `seki`

Pure-Go (`CGO_ENABLED=0`) service and library for managing door access-control and time-attendance terminals over a TermProto-compatible UDP DataBlock protocol (`UDP 30464`), with interoperability adapters for adjacent services such as TimeAccess (`TCP :3001` XML + `TCP :3005` booking push).

## Architecture

- Runs Helper XML and terminal management in a single static process wired via small consumer-side Go interfaces.
- `internal/TermProto` — Exact big-endian UDP `DataBlock` codec and per-terminal actor goroutines (`ConfigRequest`/`ConfigData`, `LivePulse`, `Reset`, `DataEight`/`ACK`, `DataEleven`/`Twelve`/`ACK`, graceful `Offline`-mode shutdown).
- `internal/orders` — `SEND.REC` / `ZUTRITT.*` / `PARA.rec` 2-byte TermProto address splitter, audit file writer, atomic JSON order store, and nightly `04:00` backup scheduler.
- `internal/helperxml` — `TCP :3001` `<HelperCommand>` / `<HelperAnswer>` XML server.
- `internal/apppush` — `TCP :3005` live booking push client with blacklist filtering and fsync'd local spooling before `DataEightAck`.
- `internal/observability` — `/healthz` (JSON) and `/metrics` (Prometheus text format).
- `internal/pcapverify` & `internal/sim` — Pure-Go `.pcap`/`.pcapng` round-trip verifier and UDP TermProto terminal simulator.

## Quick Start

```bash
# Run tests with race detector
make test

# Build static Linux & Windows binaries
make build

# Generate & validate default STREAM01 config
./bin/seki init-config --out seki.json
./bin/seki validate-config --config seki.json

# Verify captured UDP 30464 traffic byte-for-byte
./bin/seki verify-pcap --file capture.pcapng --port 30464

# Run daemon in safe read-only mode (no outbound writes to door controllers)
./bin/seki run --config seki.json --read-only-terminals --log-level info --log-format json
```
