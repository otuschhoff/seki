# Differential Fuzzing & Reference Oracle Guide

`seki` supports both standalone native Go fuzzing (`make fuzz`) and
**differential fuzzing** against any external TermProto reference implementation
via a persistent `stdin`/`stdout` sidecar oracle.

Keep any harness that loads proprietary third-party binaries strictly outside
tracked git history (for example inside gitignored `local/difffuzz/`).

## Persistent Oracle Wire Protocol

To avoid per-iteration process startup overhead, launch one long-lived oracle
process per fuzz worker and exchange newline-delimited commands over
`stdin`/`stdout`:

| Command | Request Format | Response Format |
| --- | --- | --- |
| Sequence increment | `NEXT_SEQ <uint16>` | `OK <next_uint16>` |
| `ConfigData` encode | `ENCODE_CONFIG <ip4_hex> <gid> <start> <end> <bps> <mode> <type> <flags> <poll_ms>` | `OK <56B_hex>` |
| `DataEleven`/`DataTwelve` encode | `ENCODE_DATA11 <seq> <last_recv> <dev_id> <as12:0\|1> <payload_hex\|->` | `OK <wire_hex>` or `ERR <reason>` |
| Wire packet decode | `DECODE <raw_hex>` | `OK <seq> <block_type> [key=val ...]` or `ERR <reason>` |

When running a JVM-based oracle across multiple parallel Go fuzz workers, pass
`-XX:-UsePerfData -Xms32m -Xmx64m` to prevent JVM `hsperfdata` lock warnings on
`stdout`.

## Recommended Verification Workflow

1. **Deterministic corpus replay first:** Replay all frames from a local
   `.pcap`/`.pcapng` capture through both `TermProto.DecodeTo` and the reference
   oracle before starting random mutation.
2. **Exhaustive boundary sweeps:** Verify all 65,536 `NextSeq` transitions, all
   `(bps, mode)` `ConfigData` combinations, and `DataEleven` payload sizes
   across `0..505` bytes.
3. **Live mutation fuzzing:** Run `go test -run='^$' -parallel=4 -fuzz=...`
   with `testing.F` seeded from real capture frames to discover edge cases not
   seen in a single day's traffic.

## Documented Intentional Divergences in `seki`

When comparing `seki` against legacy reference implementations, the following
differences are **intentional safety and correctness improvements** enforced by
unit and conformity tests. In sustained differential fuzz sweeps, **assert the
intended `seki` invariant explicitly and return** (for example, asserting
`errors.Is(goErr, TermProto.ErrPayloadTooLarge)` when `len(payload) == 502`)
instead of stopping the sweep on the first known hit (which wastes the remaining
fuzz budget minimizing an already-documented case) or silently skipping without
verifying the invariant:

| Area | Legacy / Unhardened Behavior | `seki` Behavior |
| --- | --- | --- |
| 5-byte `ConfigRequest` (`0x0001`) | Reads zero-padded `raw[4:6]` past packet end, producing a corrupted `ConfigVersion` | Rejects truncated 5-byte frames with `TermProto.ErrInvalidLength` (only 4 bytes or `>= 6` bytes accepted) |
| `DataEleven` (`0x0011`) length `>= 502` | Silently omits trailing NUL at 502 bytes and throws out-of-bounds at 503 | Rejects `> 501` payload bytes with `TermProto.ErrPayloadTooLarge` so every frame is NUL-terminated within 512 bytes |
| `DataTwelve` (`0x0012`) trailing padding | Leaves 2 stale trailing `0x00` bytes after shifting header left and crashes at `len >= 496` | Encodes clean `6 + len(payload) + 1` bytes with exact round-trip through `DecodeTo` |
| `DataAck` (`0x0013`) `DialogAnswer` bytes `>= 0x80` | Decodes using host default charset (corrupting high bytes to `'?'` on UTF-8 Linux) | Preserves exact raw bytes in `Packet.DialogAnswer` and decodes using the terminal's configured encoding |
| `DataEight` (`0x0008`) without trailing NUL | Unconditionally trims `len - 1`, dropping the final data character | Trims only trailing `0x00` bytes via `copyTrimNULTo`, preserving non-NUL-terminated payloads |
| Post-reboot `BlockConfigRequest` | Retains pre-reboot `lastRecvSeq`, risking a dropped first `Seq=1` booking | Resets `lastRecvSeq = 0` on inbound `BlockConfigRequest` |
| File & XML security boundaries | Unbounded line/frame reads and path-string staging lookups | Enforces `os.OpenRoot` containment, 64 KiB XML/buffer caps, 16 KiB spool line cap, CR/LF sanitization, and XML trailing-token rejection |
