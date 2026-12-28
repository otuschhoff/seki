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
| `0x0001` | `ConfigRequest` | Terminal → Server | `4 B` or `6 B` | `[0..1] 0x0000`, `[2..3] 0x0001`, optional `[4..5] ConfigVersion` (marks a fresh controller session/reboot; server resets `lastRecvSeq = 0` before replying with `ConfigData` so the first post-reboot `Seq = 1` booking is never dropped as a duplicate) |
| `0x0002` | `ConfigData` | Server → Terminal | `56 B` | `[0..1] 0x0000`, `[2..3] 0x0002`, `[4..7] ServerIPv4`, plus twelve `uint32` fields (`GroupID`, `DeviceRangeStart`, `DeviceRangeEnd`, `BPS`, `Mode`, `InterfaceType`, `Flags`, `PollTimeoutMS`, `Reserve1..4`). When `Flags` includes `FlagSubtermSupport` (`0x10`), `DeviceRangeStart` and `DeviceRangeEnd` carry the master controller's own DID (`DID..DID`) while `device_range_start..device_range_end` in config governs server-side sub-terminal address routing |
| `0x0003` | `Reset` | Server → Terminal | `4 B` | `[0..1] 0x0000`, `[2..3] 0x0003` (sent by server via `Engine.ResetTerminal` to force an immediate `ConfigRequest` → `ConfigData` re-handshake and session sequence reset to `Seq = 1`) |
| `0x0008` | `Status` / `DataEight` | Terminal → Server | `68 B` or `>68 B` | `[0..1] Seq`, `[2..3] 0x0008`, `[4..67] StatusHeader[64]`. If `len == 68`: heartbeat (server replies `LivePulse`). If `len > 68`: `[68..len-2]` TermProto record (`ISO-8859-1` or `DIN66003`) + `[len-1] 0x00` NUL (server replies `DataEightAck` **only after** durable spooling) |
| `0x0009` | `DataEightAck` | Server → Terminal | `4 B` | `[0..1] Seq` (echoes `DataEight.Seq`), `[2..3] 0x0009` |
| `0x0011` | `DataEleven` | Server → Terminal | `11..512 B` | `[0..1] Seq`, `[2..3] 0x0011`, `[4..5] LastRecvSeq`, `[6..7] 0x0000`, `[8..9] ControllerDID` (`0` for RS-485 master controllers even when payload addresses `@A..@H` / `AA..AP`), `[10..len-2]` TermProto command (max `501 B`; `>= 502 B` is rejected with `ErrPayloadTooLarge` rather than omitting the NUL terminator) + `[len-1] 0x00` NUL |
| `0x0012` | `DataTwelve` | Server → Terminal | `7..512 B` | `[0..1] Seq`, `[2..3] 0x0012`, `[4..5] ControllerDID`, `[6..len-2]` TermProto command (max `505 B`) + `[len-1] 0x00` NUL |
| `0x0013` | `DataAck` | Terminal → Server | `≥ 6 B` | `[0..1] Seq` (echoes `DataEleven.Seq`), `[2..3] 0x0013`, `[4..5] AckStatus` (`0x0003` = **ACK OK**, `0x0004` = **NACK**), optional `[6..]` `DialogAnswer` (often `0x00`). On `0x0004` NACK, `TermProto` retries the same `Seq` up to `max_retries` times before returning `AckStatusNACK` so subsequent batch records (such as trailing `>9` commits) still execute. |

#### `ConfigData` (`0x0002`) Wire Field Encodings
- **`BPS` (`uint32`, bytes `[20..23]`):** Wire baud-rate enum code (`0..7`), **not** literal bits-per-second:
  `0 = 38400`, `1 = 19200`, `2 = 9600`, `3 = 4800`, `4 = 2400`, `5 = 1200`, `6 = 600`, `7 = 300` (`TermProto.EncodeConfigBPS` / `DecodeConfigBPS`; pre-encoded `0..7` values pass through unchanged).
- **`Mode` (`uint32`, bytes `[24..27]`):** Bitmask with mandatory base bits `0x03` (`ModeBase = 3`) OR'd with data bits (`7 → 8`, `8 → 12`), parity (`None → 0`, `Odd → 16`, `Even → 48`), and stop bits (`1 → 64`, `2 → 192`). For `7E1`, wire value is `3 | 8 | 48 | 64 = 123` (`0x7B`; `TermProto.EncodeConfigMode` upgrades legacy `120` configs transparently).
- **`InterfaceType` (`[28..31]`):** `0 = RS-232`, `1 = RS-485 4-wire`, `3 = RS-485 2-wire`.
- **`Flags` (`[32..35]`):** `2 = IgnoreURecord`, `4 = ContentionMode`, `8 = DisableStatus`, `16 = SubterminalSupport`.

### 2.2 TermProto Record & Command Grammar

- **Server → Terminal (`DataEleven` payload):** `<2-byte Addr> <Command...>` (space at index `2`):
  - `<addr> T0` / `<addr> T1` / `<addr> T2` — Switch operating mode to **Online** (`T0`), **Offline** (`T1`, sent on graceful daemon shutdown when `shutdown_operating_mode="Offline"`), or **Autonomous** (`T2`).
  - `<addr> T8` — Request firmware program number; terminal responds asynchronously via `DataEight` with `<addr>0SV1YYMMDDHHMM<ProgramNumber>...` (e.g. `660-00-X-001`, `666-00-X-001`, `751-00-X-001`).
  - `<addr> U1YYMMDDHHMMSS` — Set terminal local clock (`DateTimeWrite` / `SystemSeconds` or automatic reply to `U8`).
  - `<addr> >8E01` — Read current DST schedule (sent after `T8` and before `>3E01` on legacy `[660]` 14-char DST controllers; terminal replies `<addr>0>3E01MMDD00`).
  - `<addr> >3E01MMDD00` — Legacy 14-byte EU Daylight Saving Time transition (`[660]` `AccessCtrl-9290`, `DSTExtendedEnabled=N`).
  - `<addr> >3E01MMDD00HHMM±HHMM` — Extended 23-byte DST transition (`[666]` / `[751]`, `DSTExtendedEnabled=Y`, e.g. `A@ >3E010328000200+0100` in spring, `...1025000300-0100` in autumn, or `>3E01----------+0000` if zone has no DST).
  - `<addr> -00` — Reset parameter buffer (generated from staging file `000-00` header during `TransparentDataDownload`).
  - `<addr> >3p<group:2><from:4><to:4><weekdayHex:2><flagsHex:4><doorMaskHex:4><108x'0'>` — 134-char access-control profile (`ZUTRITT.*`):
    - `weekdayHex`: bits `7..1` = Mon..Sun (`ZU1..ZU7`), bit `0` = holiday (`ZUS1`) — e.g. `FF` (all days + holiday), `FE` (Mon–Sun no holiday), `F8` (Mon–Fri).
    - `flagsHex`: first byte bits `7..0` = `ZUS2..ZUS9`, second byte `00` — e.g. `8000` (`ZUS2=1`), `0000`.
    - `doorMaskHex`: 16-bit LSB-first door bitmask (`ZUL01` = `0x0001` .. `ZUL16` = `0x8000`) — e.g. `004F`, `322C`, `7FFF`.
    - Multi-reader controllers append a cleared profile `99` sentinel (`<addr> >3p99` + `126` zeros) after profile rules.
  - `<addr> >3lk<slot:1><readerNum:2>000000000000<label:20>` — 42-char sub-reader label for 16 slots (`'1'..'8','A'..'H'`, skipping `'9'`; unused slots emit `00` + `Raumnummer-------XXX`). *Hardware note:* 7-bit (`7E1`) `[660]` controllers may NACK (`0x0004`) ISO-8859-1 high-bit characters (e.g. `ü` = `0xFC`) in labels; retries complete and the batch still commits `<addr> >9`.
  - `<addr> >3L01..04` — Four 56-char reader-list records (`00000-` × 8) emitted before `<addr> >9`.
  - `<addr> >9` — Commit downloaded parameter records.
  - `<addr> Y0<badge:7>...` / `<addr> Y1<badge:7>` — Employee badge master records (`SEND.REC`, 7-digit zero-padded badge ID, `ZGBEZGR` profile code on access controllers, per-controller authorization via `PETERMINAL` group membership, and `Y1` revokes for inactive or out-of-group badges).
  - `<addr> Y9` — Commit master record download (also sent to all RS-485 sub-terminals of any updated master controller).

- **Terminal → Server (`DataEight` payload):** `<2-byte Addr><StatusDigit><RecordType><Body...>` (`'0'` at index `2`, **record type at index `3`**):
  - `<addr>0A0...` / `<addr>0B1...` / `<addr>0B2...` — Live 30-byte door access (`A0`/`a0`) and time-attendance (`B0..B6`, `BA`, `BB`) badge swipes (`YYMMDDHHMM` at 1-based pos `7..16`, `ErrorByte` at pos `17` where `'0'` = granted and non-`'0'` such as `'9'`/`'2'`/`'A'` = denied, 5-digit `BadgeID` at pos `26..30`); durably spooled and pushed to `LegacyBridge` `:3005`.
  - `<addr>0b0...` — Lowercase `b0` door-contact / release feedback emitted after a granted `A0` access event; classified as non-booking status (`BookingKindStatus`).
  - `<addr>0U8` — Terminal clock-loss time request; intercepted internally by `TermProto` (ACKed via `DataEightAck` and answered with `<addr> U1YYMMDDHHMMSS`, never forwarded as a booking).
  - `<addr>0SV1...`, `<addr>0>3E...`, `<addr>0>9`, `<addr>0X...`, and wildcard adapter status lines (`A* sa...` / `A* sb...`) — Terminal/controller status and diagnostic responses; classified as `BookingKindStatus` and filtered at index `3` against `Blacklist` (`X;S;s;O;>;Y;G;i;f`).
  - *Archive note (`bookings_*.dat`):* When `LegacyBridge` archives processed bookings to `bookings_*.dat`, it shifts the hour-tens digit at index `12` (`'0'/'1'/'2'` → `'X'/'Y'/'Z'` for uppercase booking codes, `'A'/'B'/'C'` for lowercase/status codes). `TimeAccess.NormalizeArchivedBooking` reverses this shift for offline replay (`sekictl debug diff-sync --bookings`), while live UDP/TCP frames always use plain digits.

---

## 3. `TCP :3001` — Helper XML Protocol (`package helperxml`)

TimeAccess `LegacyBridge` (`legacy-xml-client`) connects to `TCP :3001` using **UTF-16 Big-Endian without BOM** (`.NET Encoding.BigEndianUnicode`; `helperxml.Server` auto-detects UTF-16BE — with or without a `0xFE 0xFF` BOM, including leading UTF-16BE whitespace — vs single-byte UTF-8/ISO-8859-1 on the first 2 bytes of each connection and replies in the same encoding).

### Wire Framing, Encoding & Validation Rules
- **Frame termination:** Each request is framed by `</HelperCommand>` or a self-closing `<HelperCommand .../>` start tag. Nested self-closing child elements (such as `<Order .../>`) do not terminate the frame early, and literal `>` characters inside quoted XML 1.0 attribute values (e.g. `Record="@@ >9"`) are scanned quote-aware.
- **Frame size & concurrency bounds:** Frames are capped at `64 KiB` (decoded; `128 KiB` wire bytes in UTF-16BE). Oversized frames receive an XML-declared `<HelperAnswer Status="NACK">frame too large</HelperAnswer>` before the connection closes. Concurrent TCP clients are bounded to `16`.
- **XML declarations & entity safety:** Inbound XML declarations specifying `utf-8` (with optional UTF-8 BOM `\uFEFF`), `iso-8859-1`/`latin1`, `windows-1252`, `us-ascii`, or `utf-16`/`utf-16be` are accepted (with raw non-UTF-8 Latin-1 bytes normalized to UTF-8 automatically); custom DTD entity expansion is disabled, trailing non-whitespace tokens after `</HelperCommand>` are rejected, and outbound `HelperAnswer` messages sanitize `\r`/`\n` so every TCP response remains strictly single-line.
- **Supported commands:**
  - `ReadClients`, `ReadStreams`, `StartStream`, `SendDataRecord` (requires `GID`/`DID ∈ [0..63]` and non-empty `Record` attribute or element body).
  - `WriteOrderDirect`, `WriteOrder`, `WriteOrderOverwriteDirect`, `WriteOrderOverwrite` — extract `OrderType`, `Subcommand`, `File`, `Data`, `GID`, and `DID` in strict precedence `<Order>` attributes > `<HelperCommand>` attributes > legacy INI `key=value` body lines. `GID`/`DID` accept `""` or `"*"` (wildcard all terminals) or integers in `[0..63]`; malformed or out-of-range values return `Status="NACK"` rather than silently broadcasting.
  - `ReadOrderStatus`, `ReadRecentOrderStatus` (lookup by `Section`, falling back to `OrderID`, or most recent order when omitted).
  - `ReadOrders`, `ReadOrdersComplete` (all retained orders) and `ReadOrdersExecuted` (terminal `FinishedOK`/`FinishedError` orders only).
  - `DeleteOrderFile`.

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
