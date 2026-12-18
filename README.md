# `seki`

Pure-Go (`CGO_ENABLED=0`) service and library for managing door access-control and time-attendance terminals over a TermProto-compatible UDP DataBlock protocol (`UDP 30464`), with interoperability adapters for adjacent services such as TimeAccess (`TCP :3001` XML + `TCP :3005` booking push).

See [PROTOCOL.md](PROTOCOL.md) for the complete wire-level specification (`UDP :30464` TermProto-compatible DataBlocks & commands, `TCP :3001` Helper XML, `TCP :3005` UTF-16BE booking push, and staging/audit file encodings).

## Architecture (Library + Thin CLI)

- Runs Helper XML and terminal management in a single static process wired via small consumer-side Go interfaces.
- **Root library (`package seki`):** Composable `seki.Daemon` with functional options (`WithLogger`, `WithReadOnly`, `WithBookingSink`, `WithHelperServer`, `WithObservability`, `WithShutdownTimeout`), in-process `SubmitOrder`/`SendRecord`/`Health`, and mountable `HTTPHandler()`.
- **Thin CLI (`cmd/seki`):** Cobra CLI delegating directly to `package seki` and library subpackages (only `cmd/seki` imports Cobra).
- **Reusable subpackages:**
  - `TermProto` — Exact big-endian TermProto-compatible UDP `DataBlock` codec (`Decode`/`Encode`/`EncodeTo`) and per-terminal actor goroutines (`ConfigRequest`/`ConfigData`, `LivePulse`, `Reset`, `DataEight`/`ACK`, `DataEleven`/`Twelve`/`ACK`, graceful `Offline`-mode shutdown).
  - `orders` — UTF-16/ISO-8859-1 staging file splitter (`SEND.REC`, `ZUTRITT.*`, `PARA.rec`), UTF-16 BE audit writer, `os.OpenRoot`-contained order manager, and atomic JSON store.
  - `helperxml` — `TCP :3001` `<HelperCommand>` / `<HelperAnswer>` XML server.
  - `apppush` — `TCP :3005` live booking push client with blacklist filtering and crash-safe local spooling before `DataEightAck`.
  - `observability` — `/healthz` (JSON) and `/metrics` (Prometheus text format), usable standalone or mounted via `Handler()`.
  - `config`, `charset`, `pcapverify`, `sim` — Configuration/INI import, ISO-8859-1/DIN 66003 encoding, pure-Go `.pcap`/`.pcapng` verifier, and UDP terminal simulator.
  - `internal/fsutil` — Private atomic file persistence helper.

## Embedding as a Go Library

```go
cfg, err := config.Load("seki.json")
// ...
daemon, err := seki.New(cfg,
    seki.WithLogger(logger),
    seki.WithHelperServer(false),  // drive orders directly via Go API
    seki.WithObservability(false), // mount daemon.HTTPHandler() on your own mux
    seki.WithBookingSink(func(ctx context.Context, ev TermProto.BookingEvent) error {
        // Persist or forward live terminal swipes in-process before DataEightAck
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

## Running as a `systemd` Service (Linux)

`seki run` natively supports the `systemd` `Type=notify` readiness and watchdog protocol (`READY=1`, `WATCHDOG=1`, `STOPPING=1` via `NOTIFY_SOCKET`) with zero external dependencies, and handles `SIGTERM`/`SIGINT` with graceful `Offline`-mode terminal shutdown.

```bash
# 1. Create dedicated system user and directories
sudo useradd --system --no-create-home --shell /usr/sbin/nologin seki
sudo install -m 0755 bin/seki /usr/local/bin/seki
sudo install -d -o seki -g seki -m 0750 /etc/seki /var/lib/seki

# 2. Generate and customize /etc/seki/seki.json (set data_dir="/var/lib/seki")
sudo /usr/local/bin/seki init-config --out /etc/seki/seki.json
sudo chown seki:seki /etc/seki/seki.json
sudo chmod 0640 /etc/seki/seki.json

# 3. Install and enable the hardened unit file
sudo install -m 0644 deploy/systemd/seki.service /etc/systemd/system/seki.service
sudo systemctl daemon-reload
sudo systemctl enable --now seki.service

# 4. Inspect status and structured JSON logs
sudo systemctl status seki.service
sudo journalctl -u seki.service -f
```
