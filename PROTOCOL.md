# TermProto-Compatible & TimeAccess Wire Protocol Specification

This document specifies the TermProto-compatible wire and integration protocols spoken by `seki`, verified against:
1. Live production packet captures (`7,470` frames across `5` controllers / `29` RS-485 sub-terminals),
2. Staging, booking, and order stream traces (`SEND.REC`, `PARA.rec`, `ZUTRITT.*`, `stream01.booking`, `stream01.order`, `terminals.ini`), and
3. Interoperability testing with adjacent `LegacyBridge` services (`TCP :3001` Helper XML & `TCP :3005` booking push).

---

## 1. TermProto 2-Byte Terminal Addressing

Every wired TermProto controller or RS-485 sub-terminal is addressed by `(GID, DID)` where `GID ∈ [0..63]` and `DID ∈ [0..63]`:

$$\text{Addr}[0] = \text{ASCII}(64 + \text{GID}), \qquad \text{Addr}[1] = \text{ASCII}(64 + \text{DID})$$

| `GID/DID` | 4-Digit ID | 2-Byte Address | Production Role (`STREAM01`) |
|---:|---:|---|---|
| `0 / 0` | `0000` | `@@` | SiteA master controller (`AccessCtrl-9290`, `660-00-X-001`) |
| `0 / 1..8` | `0001..0008` | `@A..@H` | RS-485 sub-terminals multiplexed behind `0000`'s UDP IP |
| `1 / 0` | `0100` | `A@` | SiteA master controller (`AccessCtrl-AC3`, `666-00-X-001`) |
| `1 / 1..16` | `0101..0116` | `AA..AP` | RS-485 sub-terminals multiplexed behind `0100`'s UDP IP |
| `3 / 1..3` | `0301..0303` | `CA..CC` | SiteB standalone time terminals (`TimeTerm-9320`, `751-00-X-001`) |

---

## 2. `UDP :30464` — TermProto `DataBlock` Transport (`package TermProto`)

All multi-byte integers are **big-endian** (`network byte order`). Sequence numbers are unsigned 16-bit integers that increment per packet and wrap **`65535 → 1`** (`0xFFFF → 0x0001`; `0` is used only for stateless `ConfigRequest`/`ConfigData`). Maximum datagram length is **512 bytes**.

### 2.1 Binary `DataBlock` Types

| `BlockType` | Name | Direction | Total Size | Byte Layout |
|---:|---|---|---:|---|
| `0x0000` | `LivePulse` | Server → Terminal | `4 B` | `[0..1] Seq` (echoes `Status.Seq`), `[2..3] 0x0000` |
| `0x0001` | `ConfigRequest` | Terminal → Server | `4 B` or `6 B` | `[0..1] 0x0000`, `[2..3] 0x0001`, optional `[4..5] ConfigVersion` |
| `0x0002` | `ConfigData` | Server → Terminal | `56 B` | `[0..1] 0x0000`, `[2..3] 0x0002`, `[4..7] ServerIPv4`, plus twelve `uint32` fields (`GroupID`, `DeviceRangeStart`, `DeviceRangeEnd`, `BPS`, `Mode`, `InterfaceType`, `Flags`, `PollTimeoutMS`, `Reserve1..4`) |
| `0x0003` | `Reset` | Server → Terminal | `4 B` | `[0..1] Seq`, `[2..3] 0x0003` |
| `0x0008` | `Status` / `DataEight` | Terminal → Server | `68 B` or `>68 B` | `[0..1] Seq`, `[2..3] 0x0008`, `[4..67] StatusHeader[64]`. If `len == 68`: heartbeat (server replies `LivePulse`). If `len > 68`: `[68..len-2]` TermProto record (`ISO-8859-1` or `DIN66003`) + `[len-1] 0x00` NUL (server replies `DataEightAck` **only after** durable spooling) |
| `0x0009` | `DataEightAck` | Server → Terminal | `4 B` | `[0..1] Seq` (echoes `DataEight.Seq`), `[2..3] 0x0009` |
| `0x0011` | `DataEleven` | Server → Terminal | `11..512 B` | `[0..1] Seq`, `[2..3] 0x0011`, `[4..5] LastRecvSeq`, `[6..7] 0x0000`, `[8..9] ControllerDID` (`0` for RS-485 master controllers even when payload addresses `@A..@H` / `AA..AP`), `[10..len-2]` TermProto command + `[len-1] 0x00` NUL |
| `0x0012` | `DataTwelve` | Server → Terminal | `7..512 B` | `[0..1] Seq`, `[2..3] 0x0012`, `[4..5] ControllerDID`, `[6..len-2]` TermProto command + `[len-1] 0x00` NUL |
| `0x0013` | `DataAck` | Terminal → Server | `≥ 6 B` | `[0..1] Seq` (echoes `DataEleven.Seq`), `[2..3] 0x0013`, `[4..5] AckStatus` (`0x0003` = **ACK OK**, `0x0004` = **NACK**), optional `[6..]` `DialogAnswer` (often `0x00`) |

### 2.2 TermProto Record & Command Grammar

- **Server → Terminal (`DataEleven` payload):** `<2-byte Addr> <Command...>` (space at index `2`):
  - `<addr> T0` / `<addr> T1` / `<addr> T2` — Switch operating mode to **Online** (`T0`), **Offline** (`T1`, sent on graceful daemon shutdown when `shutdown_operating_mode="Offline"`), or **Autonomous** (`T2`).
  - `<addr> T8` — Request firmware program number; terminal responds asynchronously via `DataEight` with `<addr>0SV1YYMMDDHHMM<ProgramNumber>...` (e.g. `660-00-X-001`, `666-00-X-001`, `751-00-X-001`).
  - `<addr> U1YYMMDDHHMMSS` — Set terminal local clock (`DateTimeWrite` / `SystemSeconds` or automatic reply to `U8`).
  - `<addr> >3E01MMDD00` — Legacy 14-byte EU Daylight Saving Time transition (`[660]` `AccessCtrl-9290`, `DSTExtendedEnabled=N`).
  - `<addr> >3E01MMDD00HHMM±HHMM` — Extended 23-byte DST transition (`[666]` / `[751]`, `DSTExtendedEnabled=Y`, e.g. `A@ >3E010328000200+0100` in spring, `...1025000300-0100` in autumn, or `>3E01----------+0000` if zone has no DST).
  - `<addr> -00` — Reset parameter buffer (generated from staging file `000-00` header during `TransparentDataDownload`).
  - `<addr> >3p...` / `<addr> >3L...` / `<addr> >3lk...` — Access-control time profiles, door profiles, and reader labels (`ZUTRITT.*`).
  - `<addr> >9` — Commit downloaded parameter records.
  - `<addr> Y0...` / `<addr> Y1...` — Employee badge master records (`SEND.REC`).
  - `<addr> Y9` — Commit master record download (also sent to all RS-485 sub-terminals of any updated master controller).

- **Terminal → Server (`DataEight` payload):** `<2-byte Addr><StatusDigit><RecordType><Body...>` (`'0'` at index `2`, **record type at index `3`**):
  - `<addr>0A0...` / `<addr>0B1...` / `<addr>0B2...` — Live door access (`A0`) and time-attendance (`B0..B6`, `BA`, `BB`) badge swipes (30–31 bytes); durably spooled and pushed to `LegacyBridge` `:3005`.
  - `<addr>0U8` — Terminal clock-loss time request; intercepted internally by `TermProto` (ACKed via `DataEightAck` and answered with `<addr> U1YYMMDDHHMMSS`, never forwarded as a booking).
  - `<addr>0SV1...`, `<addr>0>9`, `<addr>0X...` — Terminal status/diagnostic responses; filtered at index `3` against `Blacklist` (`X;S;s;O;>;Y;G;i;f`).

---

## 3. `TCP :3001` — Helper XML Protocol (`package helperxml`)

TimeAccess `LegacyBridge` (`legacy-xml-client`) connects to `TCP :3001` using **UTF-16 Big-Endian without BOM** (`.NET Encoding.BigEndianUnicode`; `helperxml.Server` auto-detects UTF-16BE vs UTF-8/ISO-8859-1 on the first 2 bytes of each connection and replies in the same encoding).

### Request Examples (`LegacyBridge → seki`)
```xml
<?xml version="1.0"?>
<HelperCommand Command="ReadClients"/>

<?xml version="1.0"?>
<HelperCommand Command="ReadStreams" Client="EXAMPLE"/>

<?xml version="1.0"?>
<HelperCommand Command="WriteOrderDirect" Client="EXAMPLE" Stream="STREAM01">
  <Order Command="ParameterDownload" Subcommand="" Extension="IgnoreProgramNumber,RemoveHostSection"
         Status="" AlternativeID="*" GID="1" DID="0" File="C:\Terminaldaten\ZUTRITT.256"
         Data="" Priority="2" SchedulerActivated="N" FTPEnabled="N"/>
</HelperCommand>

<?xml version="1.0"?>
<HelperCommand Command="ReadOrderStatus" Client="EXAMPLE" Stream="STREAM01" Section="ORDER_20261218172213254"/>
```

### Response Schema (`seki → LegacyBridge`)
- `SectionName` **must be strictly 23 characters** (`ORDER_` + 17-digit `YYYYMMDDHHMMSSmmm`) because `LegacyBridge` truncates `SectionName` to 23 chars before polling `ReadOrderStatus`.
```xml
<?xml version="1.0" encoding="iso-8859-1"?>
<HelperAnswer Command="WriteOrderDirect" Client="EXAMPLE" Stream="STREAM01" Status="ACK">
  <Order SectionName="ORDER_20261218172213254"/>
</HelperAnswer>

<?xml version="1.0" encoding="iso-8859-1"?>
<HelperAnswer Command="ReadOrderStatus" Client="EXAMPLE" Stream="STREAM01" Status="ACK">
  <Order SectionName="ORDER_20261218172213254" Status="FinishedOK"/>
</HelperAnswer>
```

---

## 4. `TCP :3005` — Live Booking Push Protocol (`package apppush`)

`seki` connects as a TCP client to `LegacyBridge` (`legacy-booking-client`, port `3005`) using **UTF-16 Big-Endian without BOM** (`UnicodeBigUnmarked`) and `\r\n` line terminators:

1. **Connect Handshake:** Immediately after TCP connect, `seki` sends:
   ```text
   <-c EXAMPLE -s STREAM01>\r\n
   ```
   and awaits `<ACK>` before streaming spooled bookings.
2. **Booking Delivery:** Each non-blacklisted booking line from the durable spool (`stream01.booking`) is sent as `<30-char TermProto record>\r\n`. `LegacyBridge` replies with its 16-byte UTF-16BE `LegacyBridgeACK` (`"<ACK>\r\n\0"` = `00 3C 00 41 00 43 00 4B 00 3E 00 0D 00 0A 00 00`). Only after `<ACK>` does `seki` advance `<spool>.offset`.
3. **Graceful Disconnect:** Before closing the socket on shutdown, `seki` sends:
   ```text
   <-e>\r\n
   ```

---

## 5. Staging & Audit File Encodings (`package orders`)

| File | Producer | Encoding | Header / Notes |
|---|---|---|---|
| `SEND.REC` | `LegacyBridge` | `ISO-8859-1` (no BOM) | `<addr> Y0...`, `<addr> Y1...`, `<addr> Y9` per controller |
| `PARA.rec` | `LegacyBridge` | `UTF-16 LE` with BOM (`FF FE`) | `000-00\r\n@@ >9\r\n` (broadcast as `<addr> -00` + `<addr> >9`) |
| `ZUTRITT.<TEINDEX>` | `LegacyBridge` | `UTF-16 LE` with BOM (`FF FE`) | `TEINDEX = GID*256 + DID` (`0` → `@@`, `256` → `A@`); starts with `000-00`, ends with `<addr> >9` |
| `terminalXXXX.masterRecordDown` / `.parameterDown` | `seki` | `UTF-16 BE` with BOM (`FE FF`) | Per-terminal UTF-16 BE audit split copies |
