# AD / Entra ID Group-Managed Room Access (Proposal — Shelved)

> **Status:** Shelved for future consideration (not implemented).  
> **Scope:** Architectural feasibility, hardware/directory constraints, authority models, hybrid AD + Entra Guest visitor handling, and phased rollout plan for managing physical room access via Active Directory and/or Microsoft Entra ID security groups.

## Objective

Represent physical rooms (or doors/reader groups) as Active Directory / Microsoft
Entra ID security groups so that a badge grants access to a room whenever the
user associated with that badge is a direct or indirect (nested) member of the
corresponding group:

- **Unified management:** Room memberships can be managed in AD / Entra ID
  (including Entra Access Packages / PIM), via `sekictl`, and automatically by
  `sekid`.
- **Safe transition from TimeAccess SQL:** While the TimeAccess SQL database
  remains the authoritative source of truth, `sekid` keeps directory groups
  synchronized without creating split-brain conflicts, and allows rooms to be
  cut over gradually to directory authority when ready.
- **Hybrid population support:** Handle employees and contractors backed by
  on-prem AD accounts alongside visitors who do not have on-prem AD accounts
  (either via Entra B2B Guest users or local visitor badge pools).

## 1. TermProto Hardware Constraint (`Y0` / `>3p` Profile Model)

Access controllers (`9290`/`AC3`, see [record.go](../adapters/timeaccess/record.go))
do **not** store an arbitrary per-badge list of rooms on the wire:

- Every authorized badge receives **one** `Y0` master record per master
  controller carrying a single 2-digit hardware profile code (`01`..`98`; `99`
  is the clear sentinel):
  `<addr> Y0<badge:7>004<group:2>FFFFFFFF00...`
- Each `>3p` access profile maps that 2-digit code to a **16-bit door bitmask**
  (`ZUL01`..`ZUL16`, up to 16 readers on that master controller) plus a time
  window (`FromHHMM`–`ToHHMM`) and weekday/holiday mask.

### Mapping Options

| Option | Model | Pros | Constraints |
| --- | --- | --- | --- |
| **A. Synthesized Hardware Profiles** *(Recommended for 1 Room = 1 Group)* | Each room maps to `(controller, reader_bit, schedule)` + an AD/Entra group. For each user on a controller, `sekid` unions all allowed rooms' door bits into an effective `(bitmask, schedule)` and compiles the distinct combinations into profile slots `01`..`98`. | Clean 1:1 room-to-group model; users can belong to any combination of room groups naturally. | Max **98 distinct `(bitmask, schedule)` combinations per master controller** (typically 10–35 in practice). Mixed per-room schedules on the same controller require firmware support for multiple `>3p` rows per profile code (verify before use); fail closed and alert if >98 combinations are needed. |
| **B. 1 Directory Group = 1 `ZUTRITTSGRUPPE`** | Each AD/Entra group maps directly to a fixed 2-digit `ZGBEZGR` (`01`..`98`). | Zero profile compilation; 1:1 parity with TimeAccess `dbo.ZUTRITTSGRUPPEN`. | Users belonging to multiple groups require deterministic precedence or fall back to Option A merging. |

## 2. Authority Model & Split-Brain Prevention

If TimeAccess SQL remains authoritative **and** `sekid` reconciles `DB -> Directory`,
any manual addition made in AD/Entra would be removed on the next sync cycle
unless ownership is modeled explicitly.

| Authority Mode | Source of Truth | `sekid` Behavior | `sekictl` / Directory Edits |
| --- | --- | --- | --- |
| **`db` (Mirror / Shadow)** | TimeAccess SQL | Correlates badges to directory users and mirrors `DB -> Directory` room groups one-way. Terminals remain driven by TimeAccess SQL. | `sekictl` reports drift and triggers sync; direct manual edits to synced groups are flagged as drift and reconciled back. |
| **`db` + `ad`/`entra` per room** *(Recommended cutover path)* | Configured per room or per controller | Rooms in `db` mode mirror `DB -> Directory`. Rooms in `ad`/`entra` mode evaluate transitive group membership and compile `>3p` + `Y0` onto terminals. | Rooms in `ad`/`entra` mode can be edited freely in AD/Entra or via `sekictl`. Enables room-by-room migration and instant rollback. |
| **Bidirectional (`DB <-> Directory`)** | Shared *(Not recommended)* | Syncs changes in both directions. | Requires SQL `INSERT`/`UPDATE` grants on `dbo.PERSONAL`/`dbo.ZUTRITT`, tombstone tracking to distinguish adds from deletes, and risks breaking TimeAccess UI assumptions. |

### Nested (Indirect) Membership During `DB -> Directory` Sync

If Alice is in `ACL-Room-ServerRoom` *indirectly* because `GG-IT-Admins` is
nested inside `ACL-Room-ServerRoom`, `sekid` cannot remove Alice by editing
`ACL-Room-ServerRoom.member` and must **never** mutate parent role groups like
`GG-IT-Admins`.

Recommended isolation pattern:

- Have `sekid` manage direct members only inside a dedicated child group
  (e.g. `ACL-Room-ServerRoom-TimeAccessSync`) nested into `ACL-Room-ServerRoom`,
  **or** treat indirect members not authorized in TimeAccess SQL as a logged
  drift/audit warning rather than silently altering parent groups.

## 3. On-Prem AD vs. Hybrid Entra ID & Visitor Accounts

### Directory Capability Comparison

| Topology | Directory API | Existing `adkit` Support | Supports Entra B2B Guests? | Survives WAN Outage? |
| --- | --- | --- | --- | --- |
| **On-prem AD groups** (optionally synced one-way to Entra) | Local LDAPS (`adkit`) | Already available: `Client.SearchGroups`, `ldap.MatchingRuleInChain` (`1.2.840.113556.1.4.1941`), `directory.ReadTokenGroups`, ranged reads, `directory.PlanMemberChanges`, `directory.ModifyGroupMembers`. | **No** (on-prem AD groups are read-only in Entra and `member` can only reference on-prem AD objects). | **Yes** (100% local DC). |
| **Entra cloud-only groups + Entra Cloud Sync Group Writeback (v2)** | Local LDAPS (`adkit`) for reads; Graph API for writes | Local reads work with `adkit` today. | **No** — Entra Group Writeback silently skips cloud-only and B2B Guest users because they have no on-prem AD DN. | **Yes** for AD employees; guests invisible. |
| **Cloud-only Entra ID security groups + Microsoft Graph API** | Microsoft Graph (`/groups/{id}/transitiveMembers`, `/members/$ref`) | New Graph client needed (kept optional/isolated). | **Yes** — synced AD users and Entra B2B Guests coexist in the exact same groups. | **Yes with local disk snapshot cache** (`fsutil.AtomicWriteFile`). |

### Handling Visitors Without On-Prem AD Accounts

Because Entra Connect / Cloud Sync already projects all on-prem AD users into
Entra ID alongside cloud-only B2B Guest users, **cloud-only Entra security
groups queried via Microsoft Graph** allow employees, contractors, and Entra
Guest visitors to be governed uniformly:

- Synced AD users carry `onPremisesSamAccountName`,
  `onPremisesSecurityIdentifier`, `employeeId`, `mail`, and `accountEnabled`.
- Entra B2B Guest users (`userType == "Guest"`) appear in the same
  `GET /groups/{id}/transitiveMembers` responses and natively work with
  **Entra ID Governance Access Packages** (automatic time-bounded visitor
  access with expiry and self-service/approval workflows).

**Practical split for reception/short-term vs. recurring visitors:**

- **Recurring external guests** (e.g., partner engineers who already hold an
  Entra B2B Guest account): include in cloud-only Entra room groups with Access
  Package expiration.
- **Short-term / walk-in visitor pool badges** (e.g., numbered badges
  `VISITOR-001`..`VISITOR-050` handed out at reception for a few hours): keep
  these in TimeAccess SQL or a local `seki` visitor-pool policy rather than
  creating Entra Guest accounts for one-day visits (avoids guest sprawl, email
  invitation friction, and Conditional Access/MFA overhead).

## 4. Security & Physical-Access Safeguards

Physical door control requires stricter invariants than read-only CLI display
enrichment (see [ad_lookup.go](../adapters/timeaccess/ad_lookup.go)):

1. **Deterministic 1:1 Badge-to-User Binding (No Fuzzy Matching):**
   - Never grant door access via heuristic name matching.
   - Bind badges using an explicit, collision-free attribute (`employeeId`, an
     AD/Entra extension attribute such as `extension_<appId>_badgeId`, or an
     explicit `badge <-> objectGUID/entraObjectId` map). Never parse Entra Guest
     `#EXT#` UPNs as usernames.
   - Fail closed on duplicate matches and always require the directory account
     to be enabled (`accountEnabled == true` in Entra; `userAccountControl`
     `ACCOUNTDISABLE` bit `0x0002` unset in on-prem AD).
2. **Blast-Radius Circuit Breaker:**
   - Refuse to push terminal changes (and emit a critical alert/event) if a
     single reconciliation would revoke more than a configurable fraction
     (e.g., `>20%`) of currently active badges, protecting against empty OUs,
     misconfigured filters, or transient directory errors locking out a site.
3. **WAN / Directory Outage Fail-Safe:**
   - Atomically persist the last-known-good `(badge -> effective room set)`
     snapshot to local disk via `fsutil.AtomicWriteFile`. If Graph or LDAP is
     unreachable, preserve current door access rather than issuing revocations
     (optionally still checking local AD `userAccountControl` for emergency
     employee disablement).
4. **Least-Privilege Write Delegation:**
   - **On-prem AD:** Place room groups in a dedicated OU
     (e.g., `OU=PhysicalAccess,OU=Groups,...`) and delegate `Write member` to
     the `sekid` service account **only on that OU**.
   - **Entra ID:** Place room groups in a dedicated **Administrative Unit**
     (e.g., `AU-PhysicalRoomAccess`) and scope the `Groups Administrator` role
     to that AU rather than granting tenant-wide `GroupMember.ReadWrite.All`.
   - Record every directory membership add/remove and every compiled profile
     change in `seki`'s `audit/` trail.

## 5. Sketch of Future Configuration

```yaml
directory_access:
  enabled: false
  provider: "ad" # "ad" (local LDAPS via adkit) or "entra" (Microsoft Graph + local cache)
  max_revoke_percent: 20
  badge_binding_attribute: "employeeID" # or Entra extension attribute
  snapshot_file: "./data/directory_access_snapshot.json"
  rooms:
    - id: "server-room"
      controller: "0000"
      reader_slot: 7
      authority: "db" # "db" (mirror DB -> directory) or "directory" (directory -> terminals)
      group: "CN=ACL-Room-ServerRoom,OU=PhysicalAccess,OU=Groups,DC=corp,DC=example,DC=com"
      sync_child_group: "CN=ACL-Room-ServerRoom-TimeAccessSync,OU=PhysicalAccess,OU=Groups,DC=corp,DC=example,DC=com"
      schedule:
        from: "00:00"
        to: "23:59"
        days: "1111111"
```

## 6. Phased Rollout Plan (When Un-Shelved)

1. **Phase 1 — Shadow Mirror (`authority: db`):**
   - Implement explicit 1:1 badge-to-user binding validation and `sekid` one-way
     `DB -> AD` reconciliation via `adkit`'s `PlanMemberChanges` /
     `ModifyGroupMembers` (or Graph for Entra).
   - Add `sekictl room diff-directory` and `sekictl room sync-directory` for
     drift visibility without affecting physical terminals.
2. **Phase 2 — Profile Compiler Dry-Run:**
   - Implement transitive membership resolution (`1.2.840.113556.1.4.1941` /
     `transitiveMembers`) and the per-controller `>3p` + `Y0` profile compiler
     in read-only shadow mode, diffing compiled profiles against TimeAccess SQL
     output (`sekictl debug diff-sync`).
3. **Phase 3 — Per-Room Cutover (`authority: directory`):**
   - Enable `authority: directory` on canary rooms first, protected by the
     blast-radius circuit breaker and local disk snapshot cache.
   - Expose `sekictl room allow/revoke` (writing to the scoped OU / AU) and
     keep anonymous reception pool badges on local policy / TimeAccess SQL.
