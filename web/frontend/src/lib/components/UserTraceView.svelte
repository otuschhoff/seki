<script lang="ts">
  import { ArrowRight, Building2, Cpu, DoorOpen, IdCard, Search, ShieldAlert, User, Users } from '@lucide/svelte';
  import { tick } from 'svelte';
  import type { AccessGroupInfo, BadgeDirectoryEntry, DoorInfo, TerminalInfo } from '../../types';
  import { resolveTerminalColor } from '../terminalColor';
  import { buildUserCandidates, formatSchedule, traceUserAccess } from '../topology';
  import MultiFilterPicker from './MultiFilterPicker.svelte';
  import StatusBadge from './StatusBadge.svelte';
  import TerminalSwatch from './TerminalSwatch.svelte';

  interface Props {
    badges: BadgeDirectoryEntry[];
    groups: AccessGroupInfo[];
    doors: DoorInfo[];
    terminals: TerminalInfo[];
    onOpenCompany?: (companyId: string) => void;
    onOpenBadge?: (badgeId: string) => void;
    onOpenGroup?: (groupId: string) => void;
    onOpenDoor?: (doorId: string) => void;
    onOpenTerminal?: (terminalId: string) => void;
  }

  let {
    badges,
    groups,
    doors,
    terminals,
    onOpenCompany,
    onOpenBadge,
    onOpenGroup,
    onOpenDoor,
    onOpenTerminal
  }: Props = $props();

  const MAX_COLLAPSED_RULES = 20;

  let search = $state('');
  let selectedKey = $state<string | null>(null);
  let doorSearch = $state('');
  let highlightGroupId = $state<number | null>(null);
  let selectedTerminalIds = $state<string[]>([]);
  let expandedGroups = $state<Record<number, boolean>>({});
  let searchInput = $state<HTMLInputElement | null>(null);

  $effect(() => {
    void tick().then(() => searchInput?.focus());
  });

  const allCandidates = $derived(buildUserCandidates(badges));

  const matchingCandidates = $derived.by(() => {
    const terms = search
      .trim()
      .toLowerCase()
      .split(/\s+/)
      .filter(Boolean);
    if (terms.length === 0) return allCandidates.slice(0, 12);
    return allCandidates.filter((c) => terms.every((t) => c.searchText.includes(t))).slice(0, 20);
  });

  const selectedCandidate = $derived.by(() => {
    if (selectedKey) {
      const hit = allCandidates.find((c) => c.key === selectedKey);
      if (hit) return hit;
    }
    return matchingCandidates[0] ?? null;
  });

  const trace = $derived(
    selectedCandidate ? traceUserAccess(selectedCandidate, groups, doors, terminals) : null
  );

  const terminalFilterOptions = $derived(
    (trace?.terminals ?? []).map((tt) => ({
      value: tt.terminal.terminal_id,
      label: tt.terminal.name || tt.terminal.terminal_id,
      meta: `${tt.doorIds.length}`,
      swatch: resolveTerminalColor(tt.terminal)
    }))
  );

  const visibleDoors = $derived.by(() => {
    if (!trace) return [];
    const q = doorSearch.trim().toLowerCase();
    return trace.doors.filter((td) => {
      if (highlightGroupId !== null && !td.via.some((v) => v.groupId === highlightGroupId)) return false;
      if (
        selectedTerminalIds.length > 0 &&
        (!td.terminal || !selectedTerminalIds.includes(td.terminal.terminal_id))
      ) {
        return false;
      }
      if (!q) return true;
      return (
        (td.door.name ?? '').toLowerCase().includes(q) ||
        td.door.door_id.toLowerCase().includes(q) ||
        td.door.address.toLowerCase().includes(q) ||
        (td.terminal?.name ?? '').toLowerCase().includes(q) ||
        td.via.some((v) => v.groupName.toLowerCase().includes(q))
      );
    });
  });

  function selectUser(key: string) {
    selectedKey = key;
    highlightGroupId = null;
    selectedTerminalIds = [];
    expandedGroups = {};
    doorSearch = '';
  }

  function toggleTerminalFilter(id: string) {
    selectedTerminalIds = selectedTerminalIds.includes(id)
      ? selectedTerminalIds.filter((v) => v !== id)
      : [...selectedTerminalIds, id];
  }

  function toggleGroupRules(id: number) {
    expandedGroups = { ...expandedGroups, [id]: !expandedGroups[id] };
  }
</script>

<div class="flex min-h-0 flex-1 flex-col gap-3 overflow-y-auto p-4">
  <div class="flex flex-wrap items-end justify-between gap-3">
    <div>
      <h1 class="text-base font-semibold text-slate-100">User Access Trace</h1>
      <p class="text-xs text-slate-400">
        Search any user to trace their badges, access groups &amp; schedules, reachable physical doors, and controlling terminals
      </p>
    </div>

    <div class="relative w-full max-w-md">
      <Search class="pointer-events-none absolute left-2.5 top-1/2 h-3.5 w-3.5 -translate-y-1/2 text-sky-400" />
      <input
        bind:this={searchInput}
        type="text"
        bind:value={search}
        placeholder="Search user name, AD login, email, badge ID, company..."
        aria-label="Search user for access trace"
        class="w-full py-1.5 pl-8 pr-3 text-xs placeholder:text-slate-500"
      />
    </div>
  </div>

  <div class="flex flex-wrap gap-1.5">
    {#if matchingCandidates.length === 0}
      <div class="text-xs text-slate-500">No users match "{search}".</div>
    {:else}
      {#each matchingCandidates as cand (cand.key)}
        <button
          type="button"
          onclick={() => selectUser(cand.key)}
          class={`inline-flex items-center gap-1.5 rounded-md border px-2.5 py-1 text-xs transition-colors ${
            selectedCandidate?.key === cand.key
              ? 'border-sky-500/60 bg-sky-500/15 text-sky-200'
              : cand.activeBadges === 0
                ? 'border-slate-800 bg-slate-900/50 text-slate-500 hover:border-slate-700 hover:text-slate-300'
                : 'border-slate-800 bg-slate-900/80 text-slate-300 hover:border-slate-700 hover:text-white'
          }`}
        >
          <User class="h-3 w-3 shrink-0" />
          <span class="font-medium">{cand.displayName}</span>
          {#if cand.adUser}
            <span class="font-mono text-[10px] text-slate-400">{cand.adUser}</span>
          {/if}
          <span class="rounded bg-slate-800 px-1 py-0.5 font-mono text-[10px] tabular-nums text-slate-400">
            {cand.activeBadges}/{cand.badges.length}
          </span>
        </button>
      {/each}
    {/if}
  </div>

  {#if trace}
    {#if trace.user.activeBadges === 0}
      <div class="flex items-center gap-2 rounded-lg border border-amber-500/30 bg-amber-500/10 px-3 py-2 text-xs text-amber-300">
        <ShieldAlert class="h-4 w-4 shrink-0" />
        This user has no active badges — mapped rules are shown dimmed for historical reference only.
      </div>
    {/if}

    <div class="grid grid-cols-2 gap-2.5 sm:grid-cols-4">
      <div class="rounded-lg border border-slate-800 bg-slate-900/80 px-3 py-2.5">
        <div class="text-[10px] uppercase tracking-wider text-slate-500">Badges Held</div>
        <div class="mt-1 font-mono text-base font-semibold tabular-nums text-slate-100">
          {trace.user.activeBadges} <span class="text-xs font-normal text-slate-400">active / {trace.badges.length} total</span>
        </div>
      </div>
      <div class="rounded-lg border border-slate-800 bg-slate-900/80 px-3 py-2.5">
        <div class="text-[10px] uppercase tracking-wider text-slate-500">Access Groups</div>
        <div class="mt-1 font-mono text-base font-semibold tabular-nums text-sky-300">{trace.groups.length}</div>
      </div>
      <div class="rounded-lg border border-slate-800 bg-slate-900/80 px-3 py-2.5">
        <div class="text-[10px] uppercase tracking-wider text-slate-500">Reachable Doors</div>
        <div class="mt-1 font-mono text-base font-semibold tabular-nums text-emerald-300">{trace.doors.length}</div>
      </div>
      <div class="rounded-lg border border-slate-800 bg-slate-900/80 px-3 py-2.5">
        <div class="text-[10px] uppercase tracking-wider text-slate-500">Controlling Terminals</div>
        <div class="mt-1 font-mono text-base font-semibold tabular-nums text-amber-300">{trace.terminals.length}</div>
      </div>
    </div>

    <div class="grid min-h-0 flex-1 grid-cols-1 gap-3 xl:grid-cols-[minmax(200px,0.9fr)_auto_minmax(220px,1fr)_auto_minmax(280px,1.4fr)_auto_minmax(210px,1fr)]">
      <!-- Stage 1: User & Badges -->
      <section class="flex min-h-0 flex-col rounded-lg border border-slate-800 bg-slate-900/80 p-3">
        <div class="mb-2 flex items-center gap-1.5 text-[11px] font-semibold uppercase tracking-wider text-sky-400">
          <IdCard class="h-3.5 w-3.5" /> 1. User &amp; Badges
        </div>
        <div class="mb-3 rounded-md border border-slate-700/80 bg-slate-950/70 p-2.5 text-xs">
          <div class="font-semibold text-slate-100">{trace.user.displayName}</div>
          {#if trace.user.adUser}
            <div class="mt-0.5 font-mono text-[11px] text-slate-400">{trace.user.adUser}</div>
          {/if}
          {#if trace.user.email}
            <div class="truncate text-[11px] text-slate-400">{trace.user.email}</div>
          {/if}
          <div class="mt-1.5 flex items-center gap-1 text-[11px]">
            <Building2 class="h-3 w-3 text-slate-500" />
            {#if onOpenCompany}
              <button
                type="button"
                onclick={() => onOpenCompany(String(trace.user.companyId))}
                class="text-sky-400 underline-offset-2 hover:text-sky-300 hover:underline"
              >
                {trace.user.companyName}
              </button>
            {:else}
              <span class="text-slate-300">{trace.user.companyName}</span>
            {/if}
          </div>
        </div>

        <div class="space-y-1.5 overflow-y-auto">
          {#each trace.badges as tb, idx (`${tb.badge.badge_id}-${idx}`)}
            <div
              class={`rounded-md border p-2 text-xs ${
                tb.badge.active
                  ? 'border-emerald-500/30 bg-emerald-500/5 text-slate-100'
                  : 'border-slate-800 bg-slate-950/50 text-slate-500'
              }`}
            >
              <div class="flex items-center justify-between gap-2">
                {#if onOpenBadge}
                  <button
                    type="button"
                    onclick={() => onOpenBadge(tb.badge.badge_id)}
                    class={`font-mono font-semibold underline-offset-2 hover:underline ${
                      tb.badge.active ? 'text-sky-400 hover:text-sky-300' : 'text-slate-400 hover:text-sky-300'
                    }`}
                  >
                    Badge {tb.badge.badge_id}
                  </button>
                {:else}
                  <span class="font-mono font-semibold">Badge {tb.badge.badge_id}</span>
                {/if}
                <StatusBadge tone={tb.badge.active ? 'ok' : 'muted'} label={tb.badge.active ? 'Active' : 'Inactive'} />
              </div>
              <div class="mt-1 truncate text-[11px] text-slate-400">
                Group: {tb.resolvedGroupName || 'Unassigned'}
              </div>
            </div>
          {/each}
        </div>
      </section>

      <div class="hidden items-center justify-center text-slate-600 xl:flex">
        <ArrowRight class="h-4 w-4" />
      </div>

      <!-- Stage 2: Access Groups & Rules -->
      <section class="flex min-h-0 flex-col rounded-lg border border-slate-800 bg-slate-900/80 p-3">
        <div class="mb-2 flex items-center justify-between text-[11px] font-semibold uppercase tracking-wider text-sky-400">
          <span class="inline-flex items-center gap-1.5"><Users class="h-3.5 w-3.5" /> 2. Access Groups &amp; Rules</span>
          {#if highlightGroupId !== null}
            <button type="button" onclick={() => (highlightGroupId = null)} class="text-[10px] font-normal normal-case text-slate-400 hover:text-white">
              Show all
            </button>
          {/if}
        </div>

        {#if trace.groups.length === 0}
          <div class="py-6 text-center text-xs text-slate-500">No access groups assigned.</div>
        {:else}
          <div class="space-y-2 overflow-y-auto">
            {#each trace.groups as grp (grp.id)}
              <div
                class={`rounded-md border p-2.5 text-xs transition-colors ${
                  highlightGroupId === grp.id ? 'border-sky-400 bg-sky-500/15' : 'border-slate-800 bg-slate-950/70'
                }`}
              >
                <div class="flex items-start justify-between gap-2">
                  <button
                    type="button"
                    onclick={() => (highlightGroupId = highlightGroupId === grp.id ? null : grp.id)}
                    class="min-w-0 flex-1 text-left font-medium text-slate-100 hover:text-sky-300"
                    title="Click to filter doors granted by this group"
                  >
                    #{grp.id} · {grp.name}
                  </button>
                  {#if onOpenGroup}
                    <button
                      type="button"
                      onclick={() => onOpenGroup(String(grp.id))}
                      class="shrink-0 text-[10px] text-sky-400 hover:underline"
                    >
                      Open
                    </button>
                  {/if}
                </div>
                <div class="mt-1 flex flex-wrap items-center gap-1.5 text-[11px] text-slate-400">
                  <StatusBadge tone={grp.active ? 'ok' : 'muted'} label={grp.state || (grp.active ? 'Active' : 'Inactive')} />
                  <span class="font-mono">{grp.all_doors ? 'All Doors (*)' : `${grp.door_count} doors`}</span>
                </div>
                {#if grp.doors && grp.doors.length > 0}
                  <div class="mt-2 space-y-1 border-t border-slate-800/80 pt-1.5 font-mono text-[10px] text-slate-400">
                    {#each (expandedGroups[grp.id] ? grp.doors : grp.doors.slice(0, MAX_COLLAPSED_RULES)) as rule, i (`${rule.rule_id ?? rule.terminal_idx}-${i}`)}
                      <div class="flex justify-between gap-2">
                        <span class="truncate">{rule.wildcard ? '* All' : (rule.door_name || rule.door_id || rule.address)}</span>
                        <span class="shrink-0 text-sky-400">{formatSchedule(rule.from_hhmm, rule.to_hhmm, rule.days, rule.day_mask)}</span>
                      </div>
                    {/each}
                    {#if grp.doors.length > MAX_COLLAPSED_RULES}
                      <button
                        type="button"
                        onclick={() => toggleGroupRules(grp.id)}
                        data-testid={`expand-group-rules-${grp.id}`}
                        class="text-sky-400 underline-offset-2 hover:text-sky-300 hover:underline"
                      >
                        {expandedGroups[grp.id]
                          ? 'Show fewer rules'
                          : `Show all ${grp.doors.length} rules (+${grp.doors.length - MAX_COLLAPSED_RULES})`}
                      </button>
                    {/if}
                  </div>
                {/if}
              </div>
            {/each}
          </div>
        {/if}
      </section>

      <div class="hidden items-center justify-center text-slate-600 xl:flex">
        <ArrowRight class="h-4 w-4" />
      </div>

      <!-- Stage 3: Accessible Physical Doors -->
      <section class="flex min-h-0 flex-col rounded-lg border border-slate-800 bg-slate-900/80 p-3">
        <div class="mb-2 flex flex-wrap items-center justify-between gap-2">
          <span class="inline-flex items-center gap-1.5 text-[11px] font-semibold uppercase tracking-wider text-emerald-400">
            <DoorOpen class="h-3.5 w-3.5" /> 3. Reachable Doors ({visibleDoors.length})
          </span>
          <div class="flex items-center gap-1.5">
            {#if terminalFilterOptions.length > 0}
              <MultiFilterPicker
                label="Terminals"
                placeholder="Filter doors by terminal..."
                options={terminalFilterOptions}
                selected={selectedTerminalIds}
                onChange={(next) => (selectedTerminalIds = next)}
                testId="trace-doors-terminal-filter-btn"
              />
            {/if}
            <input
              type="text"
              bind:value={doorSearch}
              placeholder="Filter doors..."
              aria-label="Filter reachable doors"
              class="w-32 px-2 py-1 text-[11px]"
            />
          </div>
        </div>

        {#if visibleDoors.length === 0}
          <div class="py-6 text-center text-xs text-slate-500">No reachable doors match this trace filter.</div>
        {:else}
          <div class="space-y-1.5 overflow-y-auto">
            {#each visibleDoors as td (td.door.door_id)}
              <div class="rounded-md border border-slate-800 bg-slate-950/70 p-2 text-xs">
                <div class="flex items-baseline justify-between gap-2">
                  <div class="flex min-w-0 items-baseline gap-1.5">
                    {#if onOpenDoor}
                      <button
                        type="button"
                        onclick={() => onOpenDoor(td.door.door_id)}
                        class="truncate text-left font-medium text-sky-400 underline-offset-2 hover:text-sky-300 hover:underline"
                      >
                        {td.door.name || td.door.address}
                      </button>
                    {:else}
                      <span class="truncate font-medium text-slate-100">{td.door.name || td.door.address}</span>
                    {/if}
                    {#if td.terminal}
                      {#if onOpenTerminal}
                        <button
                          type="button"
                          onclick={() => onOpenTerminal(td.terminal!.terminal_id)}
                          class="inline-flex shrink-0 items-center gap-1 text-[10px] text-slate-500 underline-offset-2 hover:text-sky-300 hover:underline"
                          title={`Terminal ${td.terminal.terminal_id} (${td.terminal.ip})`}
                        >
                          <TerminalSwatch color={resolveTerminalColor(td.terminal)} size="xs" />
                          <span>{td.terminal.name || td.terminal.terminal_id}</span>
                        </button>
                      {:else}
                        <span class="inline-flex shrink-0 items-center gap-1 text-[10px] text-slate-500">
                          <TerminalSwatch color={resolveTerminalColor(td.terminal)} size="xs" />
                          <span>{td.terminal.name || td.terminal.terminal_id}</span>
                        </span>
                      {/if}
                    {/if}
                  </div>
                  <span class="shrink-0 font-mono text-[10px] text-slate-500">{td.door.door_id} · {td.door.address}</span>
                </div>
                <div class="mt-1 space-y-0.5">
                  {#each td.via as path, idx (`${path.groupId}-${path.ruleSummary}-${idx}`)}
                    <div class="flex items-center justify-between gap-2 font-mono text-[10px] text-slate-400">
                      <span class="truncate">
                        via
                        {#if onOpenGroup}
                          <button
                            type="button"
                            onclick={() => onOpenGroup(String(path.groupId))}
                            class="text-sky-400 underline-offset-2 hover:text-sky-300 hover:underline"
                          >
                            {path.groupName}
                          </button>
                        {:else}
                          <span class="text-slate-200">{path.groupName}</span>
                        {/if}
                        {path.wildcard ? ' (*)' : ''}
                      </span>
                      <span class="shrink-0 text-emerald-400">{path.ruleSummary}</span>
                    </div>
                  {/each}
                </div>
              </div>
            {/each}
          </div>
        {/if}
      </section>

      <div class="hidden items-center justify-center text-slate-600 xl:flex">
        <ArrowRight class="h-4 w-4" />
      </div>

      <!-- Stage 4: Controlling Terminals -->
      <section class="flex min-h-0 flex-col rounded-lg border border-slate-800 bg-slate-900/80 p-3">
        <div class="mb-2 flex items-center justify-between text-[11px] font-semibold uppercase tracking-wider text-amber-400">
          <span class="inline-flex items-center gap-1.5"><Cpu class="h-3.5 w-3.5" /> 4. Terminals ({trace.terminals.length})</span>
          {#if selectedTerminalIds.length > 0}
            <button type="button" onclick={() => (selectedTerminalIds = [])} class="text-[10px] font-normal normal-case text-slate-400 hover:text-white">
              Show all
            </button>
          {/if}
        </div>

        {#if trace.terminals.length === 0}
          <div class="py-6 text-center text-xs text-slate-500">No controlling terminals mapped.</div>
        {:else}
          <div class="space-y-2 overflow-y-auto">
            {#each trace.terminals as tt (tt.terminal.terminal_id)}
              <div
                class={`rounded-md border p-2.5 text-xs transition-colors ${
                  selectedTerminalIds.includes(tt.terminal.terminal_id)
                    ? 'border-amber-400 bg-amber-500/15'
                    : 'border-slate-800 bg-slate-950/70'
                }`}
              >
                <div class="flex items-start justify-between gap-2">
                  <button
                    type="button"
                    onclick={() => toggleTerminalFilter(tt.terminal.terminal_id)}
                    class="inline-flex min-w-0 flex-1 items-center gap-1.5 text-left font-medium text-slate-100 hover:text-amber-300"
                    title="Click to toggle filtering reachable doors by this terminal"
                  >
                    <TerminalSwatch color={resolveTerminalColor(tt.terminal)} />
                    <span class="truncate">{tt.terminal.name || tt.terminal.terminal_id}</span>
                  </button>
                  {#if onOpenTerminal}
                    <button
                      type="button"
                      onclick={() => onOpenTerminal(tt.terminal.terminal_id)}
                      class="shrink-0 text-[10px] text-sky-400 hover:underline"
                    >
                      Open
                    </button>
                  {/if}
                </div>
                <div class="mt-1 font-mono text-[10px] text-slate-400">
                  {tt.terminal.terminal_id} · {tt.terminal.ip}:{tt.terminal.port}
                </div>
                <div class="mt-1.5 flex items-center justify-between gap-2">
                  <StatusBadge
                    tone={tt.terminal.disabled ? 'muted' : tt.terminal.online ? 'ok' : 'error'}
                    label={tt.terminal.disabled ? 'Disabled' : tt.terminal.online ? 'Online' : 'Offline'}
                    dot
                  />
                  <span class="font-mono text-[11px] tabular-nums text-slate-300">{tt.doorIds.length} doors</span>
                </div>
              </div>
            {/each}
          </div>
        {/if}
      </section>
    </div>
  {/if}
</div>
