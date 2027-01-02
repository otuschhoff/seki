# `sekiweb` Admin Web UI — Design Specification

> **Status:** Design Specification (ready for phased implementation)  
> **Target Binary:** `cmd/sekiweb` (`sekiweb` / `sekiweb.exe`)  
> **Stack:** Go 1.27+ HTTP/TLS BFF + embedded Svelte 5 / TypeScript / Tailwind CSS v4 / Vite 6 SPA  
> **Auth:** Microsoft Entra ID OIDC (Authorization Code + PKCE, App Roles) and/or Active Directory Kerberos HTTP Negotiate (SPNEGO) via `github.com/otuschhoff/adkit`

---

## 1. Objective

Build a dedicated, standalone web administration binary (`sekiweb`) providing an
authenticated browser UI for operators and administrators to inspect and manage
all `seki` objects, health telemetry, audit trails, raw UDP recordings, and SQL
synchronization — while keeping the core physical access-control daemon
(`sekid`) completely isolated from HTTP/TLS, browser sessions, OIDC, and
Node.js build tooling.

### Design Goals

1. **Process & failure isolation:** `sekiweb` runs as a separate OS service
   (`systemd` on Linux, Windows Service SCM on Windows) and communicates with
   `sekid` exclusively over the existing local IPC transport (Unix domain socket
   `/run/seki/sekid.sock` or Windows Named Pipe `\\.\pipe\sekid`). Restarting,
   upgrading, or hardening `sekiweb` never interrupts TermProto UDP door traffic.
2. **Single self-contained binary:** Production Svelte assets are compiled into
   `web/frontend/dist` and embedded into `sekiweb` via Go `//go:embed`. Core
   `sekid` and `sekictl` builds and `go test ./...` remain 100% Node-free.
3. **Enterprise authentication & RBAC:** Support Microsoft Entra ID OIDC
   (primary, with MFA and Conditional Access) and/or on-prem Active Directory
   Kerberos HTTP Negotiate (`SPNEGO` via `adkit` for WAN-outage / domain-joined
   SSO), enforcing two roles (`viewer` and `admin`) with full actor attribution
   in `seki`'s `audit/` trail.
4. **High-density operator UX inspired by `opsctl`:** Dark slate palette,
   resizable collapsible left sidebar with object tree, `Ctrl/Cmd+K` command
   palette, sortable/filterable data tables, master-detail inspectors, live SSE
   event drawer, and explicit safety confirmations for hardware-writing actions.

### Non-Goals

- Do **not** embed a web server inside `sekid`.
- Do **not** expose `sekid`'s unauthenticated local IPC socket over TCP.
- Do **not** require Wails or a native desktop WebView (pure browser SPA using
  `fetch()` + `EventSource`).
- Do **not** introduce direct `gokrb5`, `go-ldap`, or `sspi` imports into
  `seki` — use `github.com/otuschhoff/adkit` for all AD/Kerberos operations.
- Do **not** implement AD/Entra-driven physical room-group compilation in this
  spec (tracked separately in [ad-entra-room-access.md](./ad-entra-room-access.md)).

---

## 2. Repository & Architecture Context

Any agent implementing phases of this specification must observe these existing
repository facts and invariants:

### 2.1 Existing `seki` Control IPC Surface (`control/`)

`sekid` already serves 25 HTTP+JSON endpoints over local IPC
([control/server.go](../control/server.go), [control/types.go](../control/types.go),
[control/client.go](../control/client.go)):

| Category | Existing Endpoints | DTOs |
| --- | --- | --- |
| Health / Ping | `GET /v1/ping` | `PingResponse` |
| Terminals | `GET /v1/terminals`, `GET /v1/terminals/{id}`, `POST /v1/terminals/probe`, `POST /v1/terminals/{id}/reset`, `POST /v1/terminals/reload` | `TerminalsResponse`, `TerminalInfo`, `TerminalProbeResponse`, `TerminalResetResponse`, `ReloadResponse` |
| Doors | `GET /v1/db/doors`, `POST /v1/doors/reload` | `DoorsResponse`, `DoorInfo`, `ReloadResponse` |
| Access Groups & Rules | `GET /v1/db/groups`, `POST /v1/groups/reload` | `GroupsResponse`, `AccessGroupInfo`, `AccessGroupDoorRule`, `ReloadResponse` |
| Badges | `GET /v1/db/badges` | `BadgesResponse`, `timeaccess.BadgeDirectoryEntry` |
| SQL / Sync | `GET /v1/db/config`, `GET /v1/db/health`, `POST /v1/db/sync` | `DBConfigResponse`, `DBHealthResponse` |
| Orders | `GET /v1/orders` | `OrdersResponse`, `orders.Order` |
| Live Events | `GET /v1/events?history=N&level=L&component=C` (NDJSON stream) | `Event` |
| Raw I/O Recorder | `GET /v1/recording/status`, `POST /v1/recording/config`, `GET /v1/recording/files`, `GET /v1/recording/entries` | `recorder.Status`, `RecordingConfigRequest`, `RecordingFilesResponse`, `RecordingEntriesResponse` |
| Audit Trail | `GET /v1/audit/status`, `POST /v1/audit/config`, `GET /v1/audit/files`, `GET /v1/audit/config-entries`, `GET /v1/audit/terminal-entries` | `audit.Status`, `AuditConfigRequest`, `AuditFilesResponse`, `AuditConfigEntriesResponse`, `AuditTerminalEntriesResponse` |

### 2.2 Repository Linter, Security & Hygiene Invariants

- **Go toolchain:** Go `1.27.5`, static builds (`CGO_ENABLED=0`), Linux + Windows
  CI (`make all`, `GOOS=windows GOARCH=amd64 go vet ./...`,
  `golangci-lint-report run ./...`, `govulncheck ./...`).
- **Strict `.golangci.yml` rules to follow on first write:**
  - `gofumpt` + `gci` (sections: standard, default, `prefix(github.com/otuschhoff/seki)`).
  - `gocognit <= 20`, `nestif < 4`, `gochecknoglobals`, `gochecknoinits`,
    `nonamedreturns`, `containedctx`, `contextcheck`, `noctx`, `wrapcheck`,
    `nilaway`, `exhaustive`, `gosec`, `godoclint`, `godot`, `nolintlint`
    (every `//nolint:<linter>` must name a specific linter and include an
    explanation).
- **Clean-room / zero-internal-data invariant:** Never embed site-specific
  hostnames, IPs, domains, or proprietary vendor/product trademarks anywhere in
  tracked code, fixtures, or docs. Use RFC 5737 (`192.0.2.x`) and RFC 2606
  (`corp.example.com`) examples only.

### 2.3 Existing `adkit` Building Blocks (`github.com/otuschhoff/adkit v0.9.0`)

- Server-side Kerberos ticket decryption & replay cache: `kerberos.NewAcceptor`
  (`kerberos/acceptor.go`) and `kerberos/gssapi.Acceptor`.
- Transitive AD group membership checks: `adclient.NewAD` / `adcli.ClientConfig.Open`
  with `directory.ReadTokenGroups` and `ldap.MatchingRuleInChain`
  (`1.2.840.113556.1.4.1941`).
- Never import `gokrb5/v9`, `ldap/v3`, or `sspi` directly in `seki`; add thin
  HTTP Negotiate / SPNEGO helpers upstream in `adkit` if needed.

---

## 3. Target Repository Structure

```text
seki/
├── cmd/
│   ├── sekid/                      # Existing daemon (Phase 2: config CRUD + actor audit)
│   ├── sekictl/                    # Existing CLI (Phase 2: optionally shares control CRUD)
│   └── sekiweb/                    # NEW dedicated Web UI binary
│       ├── main.go                 # Cobra CLI, flags, config loading, signal handling
│       ├── service_unix.go         # systemd sd_notify READY/STOPPING/WATCHDOG integration
│       ├── service_windows.go      # Windows Service SCM lifecycle ("sekiweb")
│       └── main_test.go
├── web/                            # NEW Go BFF package + embedded Svelte frontend
│   ├── config.go                   # WebConfig (JSON/YAML via config.UnmarshalConfig) + Validate()
│   ├── config_test.go
│   ├── assets.go                   # //go:embed all:frontend/dist + AssetsBuilt() + SPA fallback
│   ├── assets_test.go
│   ├── server.go                   # HTTP/TLS server, security headers, CSRF, routing, middleware
│   ├── server_test.go
│   ├── api_proxy.go                # /api/v1/* handlers delegating to *control.Client
│   ├── api_crud.go                 # Phase 2: /api/v1/config/* mutations + actor header forwarding
│   ├── api_sse.go                  # GET /api/v1/events SSE bridge over control.Client.StreamEvents
│   ├── api_bundle.go               # Phase 4: POST /api/v1/debug/bundle streaming tar.gz download
│   ├── auth/                       # Authentication, RBAC, and server-side sessions
│   │   ├── auth.go                 # Identity, Role (RoleViewer/RoleAdmin), Authenticator interface
│   │   ├── session.go              # Bounded server-side session store + HttpOnly cookie signing
│   │   ├── session_test.go
│   │   ├── oidc.go                 # Entra ID OIDC Auth Code + PKCE + JWKS + App Role mapping
│   │   ├── oidc_test.go
│   │   ├── spnego.go               # Optional AD Kerberos Negotiate + adkit group RBAC
│   │   └── spnego_test.go
│   └── frontend/                   # Svelte 5 + TypeScript + Tailwind CSS v4 + Vite 6 SPA
│       ├── package.json
│       ├── package-lock.json
│       ├── tsconfig.json
│       ├── vite.config.ts
│       ├── svelte.config.js
│       ├── postcss.config.js
│       ├── index.html
│       ├── dist/
│       │   └── .gitkeep            # Tracked placeholder so Go builds without Node succeed
│       └── src/
│           ├── main.ts
│           ├── app.css             # opsctl-inspired dark slate Tailwind v4 theme
│           ├── types.ts            # TypeScript DTOs mirroring control/types.go
│           ├── App.svelte          # Root shell: top bar, resizable sidebar, main pane, drawers
│           └── lib/
│               ├── api.ts          # Typed fetch() wrapper (CSRF, 401 redirect, error parsing)
│               ├── sse.ts          # EventSource live monitor store with backoff reconnect
│               ├── stores/         # Svelte 5 reactive state (session, daemon, selection, toasts)
│               └── components/
│                   ├── Sidebar.svelte            # Resizable collapsible nav & object tree
│                   ├── CommandPalette.svelte     # Ctrl/Cmd+K quick jump & action launcher
│                   ├── DataTable.svelte          # Sortable, filterable, tabular-nums table
│                   ├── StatusBadge.svelte        # Online/Offline/ReadOnly/Error semantic pills
│                   ├── ConfirmModal.svelte       # Typed-confirm dialog for destructive/HW ops
│                   ├── EventDrawer.svelte        # Live SSE monitor drawer (level/component filter)
│                   ├── DashboardView.svelte      # Daemon health, terminal KPIs, DB/buffer status
│                   ├── TerminalsView.svelte      # Terminal table + detail + Probe/Reset/CRUD
│                   ├── DoorsView.svelte          # Door-to-controller mapping + CRUD
│                   ├── GroupsView.svelte         # Access groups, schedules, members + CRUD
│                   ├── BadgesView.svelte         # Badge directory + AD username search/filters
│                   ├── OrdersView.svelte         # Order history & status inspector
│                   ├── AuditView.svelte          # Config & Terminal audit trail explorer + toggles
│                   ├── RecorderView.svelte       # Raw UDP I/O recorder status, toggles & hex view
│                   ├── DatabaseView.svelte       # Redacted SQL config, health, buffer & Sync Now
│                   └── modals/                   # TerminalModal, DoorModal, GroupModal, RuleModal
├── deploy/
│   └── systemd/
│       └── sekiweb.service         # Hardened systemd unit (Type=notify, DynamicUser/seki group)
├── control/                        # Phase 2 additions: config CRUD + X-Seki-Actor audit header
└── Makefile                        # Add build-web, web-check, web-test targets
```

---

## 4. Technical Architecture & Contracts

### 4.1 `sekiweb` Configuration Schema (`sekiweb.yaml` / `sekiweb.json`)

Loaded via existing `config.UnmarshalConfig` (strict JSON/YAML, unknown fields
rejected, multi-doc YAML rejected):

```yaml
listen_addr: "127.0.0.1:8443"
control_socket: "/run/seki/sekid.sock"   # or \\.\pipe\sekid on Windows
external_url: "https://seki.corp.example.com"
tls:
  cert_file: "/etc/seki/sekiweb.crt"
  key_file: "/etc/seki/sekiweb.key"
  allow_insecure_http: false             # true only when behind localhost TLS reverse proxy
trusted_proxies: []                      # CIDR list allowed to set X-Forwarded-For/Proto
session:
  idle_timeout: "30m"
  max_lifetime: "8h"
  max_sessions: 512
  cookie_name: "__Host-seki_session"     # falls back to "seki_session" if allow_insecure_http
auth:
  mode: "oidc"                           # "oidc", "spnego", or "oidc+spnego"
  oidc:
    tenant_id: "<entra-tenant-id>"       # optional shorthand; derives issuer_url if issuer_url is omitted
    issuer_url: "https://login.microsoftonline.com/<tenant-id>/v2.0"
    client_id: "<app-registration-client-id>"
    client_secret_env: "SEKIWEB_OIDC_CLIENT_SECRET"
    redirect_path: "/auth/oidc/callback"
    admin_roles: ["Seki.Admin"]          # Entra App Roles or group IDs
    operator_roles: ["Seki.Operator"]
    viewer_roles: ["Seki.Viewer"]
  spnego:
    enabled: false
    service_principal: "HTTP/seki.corp.example.com"
    keytab_file: "/etc/seki/sekiweb-http.keytab"
    domain: "corp.example.com"
    admin_groups: ["CN=GG-Seki-Admins,OU=Groups,DC=corp,DC=example,DC=com"]
    operator_groups: ["CN=GG-Seki-Operators,OU=Groups,DC=corp,DC=example,DC=com"]
    viewer_groups: ["CN=GG-Seki-Viewers,OU=Groups,DC=corp,DC=example,DC=com"]
  keytab_rotation:
    enabled: true
    principal: "svc_sekiweb"             # defaults to keytab inference; inherits domain, keytab_file, and SPNEGO SPN
    interval: "720h"                     # default 30d (adkit.DefaultPasswordRotationInterval)
    retain_previous_kvnos: 1             # keeps prior KVNO for in-flight tickets
logging:
  level: "info"
  format: "json"
```

**Fail-closed startup rules (`WebConfig.Validate`):**

- `listen_addr` must pass `net.SplitHostPort`.
- If `!tls.allow_insecure_http`, both `tls.cert_file` and `tls.key_file` are required.
- If `tls.allow_insecure_http` is `true` and `listen_addr` host is not loopback,
  log a loud startup warning (or refuse unless explicitly overridden).
- `external_url` must parse as `https://` (or `http://` only when
  `allow_insecure_http == true`) with no trailing slash or query/fragment.
- `auth.mode` must be `"oidc"`, `"spnego"`, or `"oidc+spnego"`; at least one
  role mapping (`admin_roles`/`operator_roles`/`viewer_roles` or
  `admin_groups`/`operator_groups`/`viewer_groups`)
  must be non-empty. Never allow an unauthenticated mode in production config.
- Secrets (`client_secret`) are loaded from environment variables (never
  serialized in logs or API responses).

### 4.2 Authentication, Sessions & RBAC (`web/auth/`)

#### Identity & Roles

```go
type Role uint8

const (
    RoleNone Role = iota
    RoleViewer   // GET /api/v1/* + SSE /api/v1/events + POST /api/v1/export + POST /api/v1/terminals/probe
    RoleOperator // RoleViewer + pending approve/reject/baseline, terminal reset, DB sync, manual job trigger
    RoleAdmin    // RoleOperator + global mode switch, config CRUD, job/audit/recorder config, support bundle
)

type Identity struct {
    Subject     string    // Entra oid or AD SID/principal
    Username    string    // preferred_username / sAMAccountName
    DisplayName string
    Email       string
    Role        Role
    Provider    string    // "oidc" or "spnego"
    IssuedAt    time.Time
    ExpiresAt   time.Time
}
```

#### Entra ID OIDC Flow (`web/auth/oidc.go`)

1. `GET /auth/login?next=<relative-path>` generates cryptographic `state` (32 B
   random), `nonce` (32 B random), and PKCE `code_verifier` (S256), sanitizes
   `next` strictly to a same-origin relative path (blocking open redirects and
   `/auth/*` loops), stores them in a bounded short-TTL (5 min) server-side
   login-state map keyed by an `HttpOnly` `SameSite=Lax` cookie
   (`__Host-seki_oidc_bind` under TLS), and redirects to Entra's
   `authorization_endpoint` discovered from
   `<issuer_url>/.well-known/openid-configuration` (cached with throttled
   refresh on unknown `kid`).
2. `GET /auth/oidc/callback` verifies `state`, exchanges `code` + `code_verifier`
   at `token_endpoint` using `http.Client` with explicit timeout, verifies ID
   token signature (RS256 against cached JWKS), `iss`, `aud == client_id`,
   `exp`/`nbf` (with bounded clock skew), and `nonce`.
3. Maps Entra `roles`/`groups` claims (`Seki.Admin` > `Seki.Operator` >
   `Seki.Viewer`) into `Role`. Users with no matching role receive `403
   Forbidden` (no session minted).
4. Mints a 32-byte random opaque session token (`crypto/rand`), stores the
   `Identity` in the bounded server-side session store (LRU eviction at
   `max_sessions`), sets `HttpOnly; Secure; SameSite=Lax; Path=/`, and
   redirects to the sanitized `next` return URL (default `/`).
5. `POST /auth/logout` deletes the server-side session and expires the cookie.

#### On-Prem AD Kerberos SPNEGO Flow (`web/auth/spnego.go`)

1. `GET /auth/spnego`: if no `Authorization: Negotiate ...` header is present,
   responds `401 Unauthorized` with `WWW-Authenticate: Negotiate`.
2. Validates the incoming SPNEGO/Kerberos AP-REQ token against the configured
   keytab & `service_principal` via `adkit` (`kerberos.NewAcceptor` / replay
   cache), rejecting tokens > 64 KiB and NTLM tokens fail-closed.
3. Resolves the authenticated principal's transitive group membership via
   `adkit` (`ldap.MatchingRuleInChain`, cached with short TTL e.g. 2 min)
   against `admin_groups`, `operator_groups`, and `viewer_groups`.
4. Mints the identical server-side session cookie as OIDC, returns JSON
   `Identity` for in-page `Accept: application/json` SPA requests (retaining
   the current browser URL without navigation), or redirects HTML browsers to
   the sanitized `next` return URL (default `/`).

#### HTTP Security Middleware (`web/server.go`)

- **Security headers on every response:**
  - `Content-Security-Policy: default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; connect-src 'self'; frame-ancestors 'none'; base-uri 'self'; form-action 'self'`
  - `X-Content-Type-Options: nosniff`
  - `X-Frame-Options: DENY`
  - `Referrer-Policy: no-referrer`
  - `Strict-Transport-Security: max-age=31536000; includeSubDomains` (when TLS)
  - `Cache-Control: no-store` on `/api/*` and `/auth/*` responses.
- **CSRF protection on all non-safe methods (`POST`, `PUT`, `PATCH`, `DELETE`):**
  - Require `Sec-Fetch-Site: same-origin` (when sent by modern browsers) **and**
    verify `Origin` (or `Referer`) matches `external_url` **and** require a
    custom header `X-Seki-CSRF: 1` on all JSON API calls.
- **Request bounds:** Wrap every request body in `http.MaxBytesReader` (64 KiB
  for JSON API calls) using strict JSON decoding (`DisallowUnknownFields` +
  `io.EOF` check).
- **HTTP server timeouts:** `ReadHeaderTimeout: 5s`, `ReadTimeout: 15s`,
  `IdleTimeout: 60s`, per-request write deadlines (with `http.ResponseController`
  disabling write deadline only on the SSE `/api/v1/events` stream).
- **Panic recovery middleware:** Recover panics into structured `slog.Error`
  logs + sanitized single-line `500 Internal Server Error` JSON (never leaking
  stack traces to browsers).

### 4.3 BFF API Contract (`/api/v1/*`)

| Method & Path | Min Role | Upstream `control` Call | Notes |
| --- | --- | --- | --- |
| `GET /api/v1/me` | Viewer | *(local session)* | Returns `{username, display_name, email, role, provider, expires_at}` |
| `GET /api/v1/ping` | Viewer | `GET /v1/ping` | Daemon status, version, read-only flag, uptime |
| `GET /api/v1/terminals` | Viewer | `GET /v1/terminals` | Merged config + live `TerminalHealth` |
| `GET /api/v1/terminals/{id}` | Viewer | `GET /v1/terminals/{id}` | Single terminal detail |
| `POST /api/v1/terminals/probe` | Viewer | `POST /v1/terminals/probe` | Non-destructive T8 probe (`?id=...`) |
| `POST /api/v1/terminals/{id}/reset` | **Admin** | `POST /v1/terminals/{id}/reset` | Hardware `BlockReset` (`0x0003`) |
| `GET /api/v1/doors` | Viewer | `GET /v1/db/doors` | Door-to-controller mapping |
| `GET /api/v1/groups` | Viewer | `GET /v1/db/groups` | Access groups, schedules, members |
| `GET /api/v1/badges` | Viewer | `GET /v1/db/badges` | Badge directory + AD usernames |
| `GET /api/v1/orders` | Viewer | `GET /v1/orders` | Order history |
| `GET /api/v1/db/config` | Viewer | `GET /v1/db/config` | Always password-redacted |
| `GET /api/v1/db/health` | Viewer | `GET /v1/db/health` | Live SQL reachability + buffer backlog |
| `POST /api/v1/db/sync` | **Admin** | `POST /v1/db/sync` | Triggers full SQL-to-terminal sync |
| `GET /api/v1/events` | Viewer | `GET /v1/events` | Proxied as SSE (`text/event-stream`), heartbeats every 15s, max 32 concurrent streams |
| `GET /api/v1/recording/status` | Viewer | `GET /v1/recording/status` | Raw UDP recorder status |
| `POST /api/v1/recording/config` | **Admin** | `POST /v1/recording/config` | Toggle enabled / max storage |
| `GET /api/v1/recording/files` | Viewer | `GET /v1/recording/files` | Segment list |
| `GET /api/v1/recording/entries` | Viewer | `GET /v1/recording/entries` | Hex/decoded UDP frames |
| `GET /api/v1/audit/status` | Viewer | `GET /v1/audit/status` | Audit trail status |
| `POST /api/v1/audit/config` | **Admin** | `POST /v1/audit/config` | Toggle config/terminal audit streams |
| `GET /api/v1/audit/files` | Viewer | `GET /v1/audit/files` | Daily NDJSON list |
| `GET /api/v1/audit/config-entries` | Viewer | `GET /v1/audit/config-entries` | Config/auth audit entries |
| `GET /api/v1/audit/terminal-entries` | Viewer | `GET /v1/audit/terminal-entries` | Terminal swipe audit entries |
| `POST /api/v1/config/{terminals,doors,groups,rules}` | **Admin** | *(Phase 2 `control/`)* | Atomic CRUD + validate + `seki.yaml` write + hot-reload + audit |
| `PUT /api/v1/config/{terminals,doors,groups,rules}/{id}` | **Admin** | *(Phase 2 `control/`)* | Atomic update + hot-reload + audit |
| `DELETE /api/v1/config/{terminals,doors,groups,rules}/{id}` | **Admin** | *(Phase 2 `control/`)* | Atomic delete + hot-reload + audit |
| `POST /api/v1/debug/bundle` | **Admin** | *(Phase 4)* | Downloads redacted `seki-bundle-*.tar.gz` |

### 4.4 Phase 2 `control/` Config CRUD & Actor Attribution Contract

To eliminate concurrent file-write races between `sekictl` and `sekiweb` and
keep `sekiweb` free of filesystem write privileges on `seki.yaml`:

1. Add a `ConfigEditor` callback interface on `control.Server` wired in
   `cmd/sekid/main.go` under a single mutex (`reloadMu`) that:
   - Loads current `seki.yaml`,
   - Applies the requested add/update/delete mutation,
   - Runs `cfg.ApplyDefaults()` + `cfg.Validate()` (failing closed with `400`/`409` on duplicate IDs/IPs/overlapping sub-terminal ranges),
   - Atomically writes `seki.yaml` via `fsutil.AtomicWriteFile` preserving existing permissions (`0600`/`0640`),
   - Hot-reloads `daemon.ReloadTerminals` / `ReloadDoors` / `ReloadAccessGroups` / `ReloadAccessRules`,
   - Records an entry in `audit.Trail` with the actor identity from the
     `X-Seki-Actor` IPC header (sanitized to single-line ASCII, max 128 chars).
2. Add typed `control.Client` methods (`UpsertTerminal`, `DeleteTerminal`,
   `UpsertDoor`, `DeleteDoor`, `UpsertAccessGroup`, `DeleteAccessGroup`,
   `UpsertAccessRule`, `DeleteAccessRule`) so both `sekiweb` and `sekictl`
   share one authoritative mutation path.

### 4.5 Frontend Visual Design System (`opsctl`-Inspired)

Mirror `opsctl`'s dark operational aesthetic:

- **Color tokens (`web/frontend/src/app.css`):**
  - Canvas: `bg-slate-950` (`#020617`) / `--bg-main: #0f172a`
  - Elevated panels & cards: `bg-slate-900` / `--bg-card: #1e293b`
  - Borders & dividers: `border-slate-800` / `--border-color: #334155`
  - Primary accent & focus rings: `--accent: #38bdf8` (`sky-400`/`sky-500`)
  - Semantic tones: `emerald-400` (online/OK), `amber-400` (warning/read-only/unmatched AD), `rose-400` (offline/error/NACK/deleted), `slate-400` (muted/disabled)
  - Typography: system sans UI + `font-mono tabular-nums` for IDs (`0000`), TermProto addresses (`@@`, `A@`), IPv4s, badge numbers, RTTs, hex dumps, and timestamps.
- **Persistent shell layout:**
  - **Top header bar:** Brand + `Client/Stream` pill, live `Read-Only Mode` warning banner (when `ping.read_only == true`), `Ctrl/Cmd+K` search trigger, DB/Buffer quick-status indicator, authenticated user pill (`username` + role badge) + Logout button.
  - **Left resizable `Sidebar` (208–520 px, persisted in `localStorage`):** Collapsible sections for **Overview** (Dashboard, Live Monitor), **Objects** (Terminals, Doors, Access Groups, Badges), **Operations** (Orders, SQL & Sync), and **Diagnostics** (Audit Trail, Raw I/O Recorder).
  - **Main workspace:** Responsive split view (`DataTable` + slide-over/right `ObjectDetailView` inspector) so admins can browse a list and inspect/edit an object without losing filter state.
  - **Bottom collapsible `EventDrawer`:** Streams `/api/v1/events` via SSE with pause/resume, level filter (`debug`/`info`/`warn`/`error`), component filter, and copy-line button.
- **Frontend engineering invariants:**
  - Pure Svelte 5 runes (`$state`, `$derived`, `$effect`), strict TypeScript (`strict: true`), zero `innerHTML` / `{@html}` with untrusted strings.
  - Coalesce concurrent identical `fetch` refreshes on the client (avoid duplicate requests when switching tabs rapidly).
  - Role-aware UI: hide or disable `Admin`-only action buttons for `RoleViewer` (server still enforces RBAC authoritatively!).

---

## 5. Phased Implementation Plan (LLM Execution Guide)

Execute phases strictly in order. **Do not start the next phase until all
verification gates in the current phase pass cleanly.** Each phase should land
as its own clean, reviewable commit.

---

### Phase 0 — Scaffolding, Config & Asset Embedding

**Objective:** Establish the `web/` Go package, `cmd/sekiweb` entrypoint, config
validation, embedded asset loader, and `Makefile` targets with zero Node
dependency required for `go test ./...`.

**Files to create / modify:**
1. Create `web/config.go` & `web/config_test.go`:
   - `WebConfig`, `TLSConfig`, `SessionConfig`, `AuthConfig`, `OIDCConfig`, `SPNEGOConfig`.
   - `DefaultConfig()`, `LoadConfig(path string)`, `ApplyDefaults()`, `Validate()`.
   - Reject missing TLS files when `!allow_insecure_http`, invalid URLs, invalid durations, missing auth roles/groups.
2. Create `web/assets.go` & `web/assets_test.go`:
   - `//go:embed all:frontend/dist` with `web/frontend/dist/.gitkeep`.
   - `Assets() fs.FS`, `AssetsBuilt() bool`, and SPA `http.Handler` serving static files with `Cache-Control: public, max-age=31536000, immutable` for hashed `/assets/*` and `no-cache` fallback to `index.html` for client routes (never falling back on `/api/*` or `/auth/*`).
3. Create `cmd/sekiweb/main.go`, `cmd/sekiweb/service_unix.go`, `cmd/sekiweb/service_windows.go`, `cmd/sekiweb/main_test.go`:
   - Cobra flags: `-c/--config`, `--socket`, `--foreground`, `--log-level`, `--log-format`, `--version`, plus `init-config` and `validate-config` subcommands.
   - Mirror `cmd/sekid`'s `sdnotify` readiness/watchdog and Windows SCM `winService` lifecycle (with the atomic `stopping` guard).
4. Update `Makefile`: add `build-sekiweb` / `build-sekiweb-windows` targets without modifying existing `build` / `test` Node-free behavior.

**Verification gate:**
- `golangci-lint-report run ./...` → `0 issues`
- `GOOS=windows GOARCH=amd64 go vet ./...` → exit `0`
- `go test -race -shuffle=on ./web/... ./cmd/sekiweb/...` → PASS

---

### Phase 1 — Authentication, Sessions, RBAC & Read/Ops BFF (`web/auth`, `web/server.go`)

**Objective:** Implement hardened Entra ID OIDC + AD Kerberos SPNEGO
authentication, server-side sessions, CSRF/CSP security middleware, read-only &
operational BFF endpoints, and the SSE event bridge.

**Files to create / modify:**
1. Create `web/auth/auth.go`, `web/auth/session.go`, `web/auth/session_test.go`:
   - `Identity`, `Role` (`RoleNone`, `RoleViewer`, `RoleAdmin`), `Authenticator` interface.
   - Bounded LRU `SessionStore` (opaque 32-byte `crypto/rand` token, idle + absolute TTL, background/lazy expiry, constant-time lookup, `Clear`/`Revoke`).
   - Cookie helper setting `HttpOnly`, `Secure` (unless `allow_insecure_http`), `SameSite=Lax`, `Path=/`.
2. Create `web/auth/oidc.go`, `web/auth/oidc_test.go`:
   - OIDC discovery + JWKS fetcher with bounded HTTP timeouts, `kid` cache refresh, RS256 signature verification, PKCE S256, `state` + `nonce` single-use verification, App Role (`roles`) + optional group claim RBAC mapping.
   - Full offline unit tests using an `httptest.Server` mock Entra IdP generating ephemeral RSA keys and signed JWTs (valid admin, valid viewer, missing role → 403, tampered sig → 401, wrong nonce/state/aud/iss/exp → 401).
3. Create `web/auth/spnego.go`, `web/auth/spnego_test.go`:
   - HTTP `Authorization: Negotiate` handler backed by `adkit` (`kerberos.NewAcceptor` + `directory.ReadTokenGroups` / `MatchingRuleInChain` with bounded 2-min TTL cache and singleflight coalescing).
   - Reject tokens > 64 KiB fail-closed; gracefully degrade if `adkit` LDAP check fails (fail closed with `503`/`403`, never default to admin!).
4. Create `web/server.go`, `web/api_proxy.go`, `web/api_sse.go`, `web/server_test.go`:
   - Wire all Phase 1 `/api/v1/*` routes from §4.3 with per-route `requireRole(RoleViewer)` / `requireRole(RoleAdmin)`.
   - Security headers middleware, CSRF middleware (`Sec-Fetch-Site` + `Origin` + `X-Seki-CSRF`), panic recovery middleware, `http.MaxBytesReader` + strict JSON decode.
   - `api_sse.go`: stream `control.Client.StreamEvents` to `text/event-stream` with `15s` `: keepalive\n\n` heartbeats, `Flush()`, client-disconnect context cancellation, and a `maxSSESubscribers = 32` semaphore.
   - Comprehensive `httptest` tests covering RBAC enforcement (unauthenticated → 401, viewer on admin route → 403, admin → 200), CSRF rejection, security headers, SSE streaming + disconnect cleanup, and panic recovery.

**Verification gate:**
- `golangci-lint-report run ./...` → `0 issues`
- `GOOS=windows GOARCH=amd64 go vet ./...` → exit `0`
- `go test -race -shuffle=on ./web/... ./cmd/sekiweb/...` → PASS

---

### Phase 2 — Atomic Config CRUD & Actor Auditing in `control/` + `sekid`

**Objective:** Add authoritative, mutex-serialized config CRUD endpoints to
`sekid`'s local IPC (`control/`) with `X-Seki-Actor` audit attribution, and wire
them into `sekiweb` (and optionally `sekictl`).

**Files to create / modify:**
1. Create `control/server_config_crud.go` & `control/server_config_crud_test.go` (and extend `control/types.go`, `control/server.go`, `control/client.go`):
   - Add `ConfigEditor` interface on `control.Server` and routes:
     - `POST /v1/config/terminals`, `PUT /v1/config/terminals/{id}`, `DELETE /v1/config/terminals/{id}`
     - `POST /v1/config/doors`, `PUT /v1/config/doors/{addr}`, `DELETE /v1/config/doors/{addr}`
     - `POST /v1/config/groups`, `PUT /v1/config/groups/{id}`, `DELETE /v1/config/groups/{id}`
     - `POST /v1/config/rules`, `PUT /v1/config/rules/{id}`, `DELETE /v1/config/rules/{id}`
   - Strict JSON decoding (`decodeStrictJSONBody`), conflict detection (`409 Conflict` on duplicate IP/GID/DID/overlapping sub-terminal ranges), validation (`400 Bad Request`), and `X-Seki-Actor` header extraction (sanitized ASCII, max 128 B).
2. Update `cmd/sekid/main.go`:
   - Implement `ConfigEditor` under `reloadMu` (load `seki.yaml` → mutate → `ApplyDefaults()` + `Validate()` → `fsutil.AtomicWriteFile` → hot-reload daemon → record actor-attributed entry in `audit.Trail`).
3. Create `web/api_crud.go` & tests:
   - Wire `RoleAdmin`-gated `/api/v1/config/*` handlers in `web/server.go`, forwarding `X-Seki-Actor: <identity.Username> (<identity.Provider>)` to `sekid`.
   - Record actor on `reset`, `db/sync`, `recording/config`, and `audit/config` too.

**Verification gate:**
- `golangci-lint-report run ./...` → `0 issues`
- `GOOS=windows GOARCH=amd64 go vet ./...` → exit `0`
- `make all` (`go test -race -shuffle=on ./...` across all packages) → PASS

---

### Phase 3 — Svelte 5 Frontend (`opsctl`-Inspired Read + Ops UI)

**Objective:** Build the Svelte 5 + TypeScript + Tailwind CSS v4 + Vite 6 SPA
in `web/frontend/` covering all Phase 1 read/monitoring/operational views with
full Vitest unit/component tests.

**Files to create:**
1. Project setup in `web/frontend/`:
   - `package.json` (`svelte@^5`, `vite@^6`, `@sveltejs/vite-plugin-svelte@^5`, `tailwindcss@^4`, `@tailwindcss/postcss@^4`, `@lucide/svelte`, `typescript`, `svelte-check`, `vitest`, `jsdom`; Node `>=24`).
   - `vite.config.ts` (dev proxy `/api` & `/auth` → `https://127.0.0.1:8443`, build output `dist/`), `tsconfig.json`, `svelte.config.js`, `postcss.config.js`, `index.html`.
   - `src/app.css` implementing the `opsctl` dark slate design tokens (§4.5).
2. Core client infrastructure:
   - `src/types.ts` (exact 1:1 mirror of `control/types.go` + `/api/v1/me`).
   - `src/lib/api.ts` (typed wrappers injecting `X-Seki-CSRF: 1`, handling `401` login redirect, structured error propagation, request coalescing).
   - `src/lib/sse.ts` (`EventSource` wrapper with bounded ring buffer of 500 live events, reconnect backoff, pause/resume).
3. Shell & shared components (`src/lib/components/`):
   - `Sidebar.svelte` (resizable 208–520 px, collapsible sections, persisted in `localStorage`).
   - `CommandPalette.svelte` (`Ctrl/Cmd+K` fuzzy search across terminals, doors, groups, badges, and actions).
   - `DataTable.svelte` (client-side sort, text filter, column visibility, CSV/JSON client export, keyboard navigation, tabular numerals).
   - `StatusBadge.svelte`, `ConfirmModal.svelte`, `EventDrawer.svelte`.
4. Read & Ops views:
   - `DashboardView.svelte` (daemon KPIs, online/offline terminal breakdown, DB health & catch-up buffer backlog, recent errors/events).
   - `TerminalsView.svelte` (list + detail inspector + `Probe All` / `Probe` / `Reset` with `ConfirmModal`).
   - `DoorsView.svelte`, `GroupsView.svelte` (schedule badges + member table), `BadgesView.svelte` (search by badge/name/AD username, `--all`/`--active-only` toggles).
   - `OrdersView.svelte`, `AuditView.svelte` (config & terminal streams + runtime toggle controls), `RecorderView.svelte` (status, runtime toggles, hex frame viewer), `DatabaseView.svelte` (redacted DSN, health, buffer stats, `Trigger Sync`).
5. Vitest suite (`src/**/*.test.ts`):
   - Test `api.ts` CSRF header & 401/403 handling, `sse.ts` ring buffer & filtering, `DataTable` sorting/filtering, `CommandPalette` keyboard shortcuts, and role-gating (`RoleViewer` hides/disables `RoleAdmin` controls).

**Verification gate:**
- `npm --prefix web/frontend ci`
- `npm --prefix web/frontend run check` (`svelte-check` + TypeScript strict check) → 0 errors
- `npm --prefix web/frontend run test` (`vitest run`) → PASS
- `npm --prefix web/frontend run build` → produces `web/frontend/dist/index.html`
- `go build ./cmd/sekiweb` + `go test -race ./web/...` (verifying `AssetsBuilt() == true`!) → PASS

---

### Phase 4 — Full Object CRUD Modals, Bundle Download & CI Integration

**Objective:** Complete admin CRUD modals in Svelte, add browser support-bundle
download, wire CI + systemd/Windows deployment units, and update documentation.

**Files to create / modify:**
1. Svelte CRUD modals (`web/frontend/src/lib/components/modals/`):
   - `TerminalModal.svelte` (Add/Edit Terminal: IP, Port, GID/DID `0..63`, DeviceRange, Model, ProgramNumber, BPS/Mode/Flags, Encoding, Disabled; inline validation matching `config.Validate`).
   - `DoorModal.svelte` (Add/Edit Door override: Address/GID/DID, Name, Controller ref, AccessEnabled, Disabled).
   - `GroupModal.svelte` & `RuleModal.svelte` (Add/Edit Access Group & Door Time-Window Rule with visual Mon–Sun day-mask checkboxes + `HH:MM` time pickers).
   - Wire Delete confirmation modals (`ConfirmModal`) with typed confirmation for Terminals/Groups.
2. Create `web/api_bundle.go` & test:
   - `POST /api/v1/debug/bundle` (`RoleAdmin`, `?redact_pii=true` default): generates redacted `.tar.gz` diagnostic archive using the same sanitization guarantees as `sekictl debug bundle` (credentials scrubbed unconditionally) and streams `Content-Disposition: attachment; filename="seki-bundle-....tar.gz"`.
3. Deployment & CI:
   - Create `deploy/systemd/sekiweb.service` (hardened systemd unit: `Type=notify`, `Group=seki` for `0660` socket access, `NoNewPrivileges=yes`, `ProtectSystem=strict`, `PrivateTmp=yes`, `MemoryDenyWriteExecute=yes`, `WatchdogSec=30s`).
   - Add a `web-frontend` job in `.github/workflows/ci.yml` (Node 24 SHA-pinned `actions/setup-node`, `npm ci`, `npm run check`, `npm run test`, `npm run build`, then `go build ./cmd/sekiweb` + `go test -race ./web/... ./cmd/sekiweb/...`).
   - Document `sekiweb` setup (Entra App Registration App Roles, Kerberos HTTP SPN keytab, TLS, systemd/Windows Service installation) in `README.md` and `docs/windows-cutover.md`.

**Final end-to-end verification gate:**
- `npm --prefix web/frontend run check && npm --prefix web/frontend run test && npm --prefix web/frontend run build`
- `golangci-lint-report run ./...` → `0 issues`
- `GOOS=windows GOARCH=amd64 go vet ./...` → exit `0`
- `make all` + `make build-sekiweb build-sekiweb-windows` → PASS
- Live smoke test against local `sekid` (verify login, RBAC viewer vs admin, live SSE events, terminal probe, CRUD edit + hot-reload + audit trail attribution, and redacted bundle download).
