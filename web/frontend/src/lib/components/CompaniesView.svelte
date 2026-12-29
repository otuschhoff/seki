<script lang="ts">
  import { RefreshCw } from '@lucide/svelte';
  import type { AccessGroupInfo, CompanySummary, DoorInfo, TableColumn } from '../../types';
  import { doorsForGroup, formatBadgeHolderLabel, formatDoorLabel } from '../topology';
  import DataTable from './DataTable.svelte';
  import DetailPane from './DetailPane.svelte';
  import MultiFilterPicker from './MultiFilterPicker.svelte';

  interface Props {
    companies: CompanySummary[];
    groups?: AccessGroupInfo[];
    doors?: DoorInfo[];
    selectedId: string | null;
    onSelect: (id: string) => void;
    onOpenGroup?: (groupId: string) => void;
    onOpenBadge?: (badgeId: string) => void;
    onRefresh: () => void;
  }

  let { companies, groups = [], doors = [], selectedId, onSelect, onOpenGroup, onOpenBadge, onRefresh }: Props = $props();

  let colFilters = $state<Record<string, string[]>>({});
  const selected = $derived(companies.find((c) => String(c.id) === selectedId) ?? companies[0] ?? null);
  const groupById = $derived(new Map(groups.map((g) => [g.id, g])));

  const doorOptions = $derived(
    [...doors]
      .sort((a, b) => (a.name || a.door_id).localeCompare(b.name || b.door_id))
      .map((d) => ({ value: formatDoorLabel(d), label: d.name || d.address, meta: d.door_id }))
  );

  function doorsForCompany(c: CompanySummary): DoorInfo[] {
    const map = new Map<string, DoorInfo>();
    for (const cg of c.groups) {
      const grp = groupById.get(cg.id);
      if (!grp) continue;
      for (const d of doorsForGroup(grp, doors)) {
        map.set(d.door_id, d);
      }
    }
    return [...map.values()];
  }

  function setDoorFilter(next: string[]) {
    if (next.length === 0) {
      const copy = { ...colFilters };
      delete copy.doors;
      colFilters = copy;
    } else {
      colFilters = { ...colFilters, doors: next };
    }
  }

  const columns: TableColumn<CompanySummary>[] = [
    { key: 'name', label: 'Company', value: (c) => c.name },
    {
      key: 'active_badges',
      label: 'Active Badges',
      mono: true,
      align: 'right',
      count: true,
      value: (c) => c.active_badges,
      filterValues: (c) => c.members.filter((m) => m.active).map(formatBadgeHolderLabel),
      sortValue: (c) => c.active_badges
    },
    {
      key: 'total_badges',
      label: 'Total Badges',
      mono: true,
      align: 'right',
      count: true,
      value: (c) => c.badges_total,
      filterValues: (c) => c.members.map(formatBadgeHolderLabel),
      sortValue: (c) => c.badges_total
    },
    {
      key: 'ad_matched',
      label: 'AD Matched',
      mono: true,
      align: 'right',
      count: true,
      value: (c) => c.ad_matched,
      filterValues: (c) => c.members.filter((m) => Boolean(m.ad_username || m.login_name)).map(formatBadgeHolderLabel),
      sortValue: (c) => c.ad_matched
    },
    {
      key: 'groups',
      label: 'Access Groups',
      mono: true,
      align: 'right',
      count: true,
      value: (c) => c.groups.length,
      filterValues: (c) => c.groups.map((g) => g.name),
      sortValue: (c) => c.groups.length
    },
    {
      key: 'doors',
      label: 'Doors',
      mono: true,
      align: 'right',
      count: true,
      value: (c) => doorsForCompany(c).length,
      filterValues: (c) => doorsForCompany(c).map(formatDoorLabel),
      sortValue: (c) => doorsForCompany(c).length
    },
    { key: 'id', label: 'ID', mono: true, align: 'right', value: (c) => c.id, sortValue: (c) => c.id }
  ];
</script>

<div class="flex min-h-0 flex-1 flex-col gap-3 p-4">
  <div class="flex items-center justify-between">
    <div>
      <h1 class="text-base font-semibold text-slate-100">Companies</h1>
      <p class="text-xs text-slate-400">Organizations synchronized from the badge directory with linked access groups and members</p>
    </div>
    <div class="flex flex-wrap items-center gap-2">
      {#if doorOptions.length > 0}
        <MultiFilterPicker
          label="Doors"
          placeholder="Filter companies by accessible door..."
          options={doorOptions}
          selected={colFilters.doors ?? []}
          onChange={setDoorFilter}
          testId="companies-door-filter-btn"
        />
      {/if}
      <button
        type="button"
        onclick={onRefresh}
        class="inline-flex items-center gap-1.5 rounded-md border border-slate-700 bg-slate-900 px-2.5 py-1.5 text-xs text-slate-300 hover:bg-slate-800"
        aria-label="Refresh companies"
      >
        <RefreshCw class="h-3.5 w-3.5" />
      </button>
    </div>
  </div>

  <div class="flex min-h-0 flex-1 gap-1">
    <DataTable
      rows={companies}
      {columns}
      rowKey={(c) => String(c.id)}
      selectedKey={selected ? String(selected.id) : null}
      onSelect={(c) => onSelect(String(c.id))}
      bind:colFilters
      searchPlaceholder="Filter companies by ID, name, member, group, door..."
      exportName="seki-companies"
      emptyText="No companies found in badge directory."
    />

    {#if selected}
      <DetailPane defaultWidth={576}>
        <div class="border-b border-slate-800 pb-3">
          <div class="font-mono text-sm font-semibold text-slate-100">#{selected.id} · {selected.name}</div>
          <div class="mt-1 font-mono text-[11px] tabular-nums text-slate-400">
            {selected.active_badges} active / {selected.badges_total} badges · {selected.ad_matched} AD matched
          </div>
        </div>

        <div class="mt-3">
          <div class="mb-2 text-[10px] font-semibold uppercase tracking-wider text-slate-500">
            Access Groups ({selected.groups.length})
          </div>
          {#if selected.groups.length === 0}
            <div class="text-slate-500">No access groups assigned.</div>
          {:else}
            <div class="space-y-1">
              {#each selected.groups as grp (grp.id)}
                <div class="flex items-center justify-between rounded border border-slate-800 bg-slate-950/70 px-2.5 py-1.5 text-[11px]">
                  {#if onOpenGroup}
                    <button
                      type="button"
                      onclick={() => onOpenGroup(String(grp.id))}
                      class="truncate text-left text-sky-400 underline-offset-2 hover:text-sky-300 hover:underline"
                    >
                      #{grp.id} · {grp.name}
                    </button>
                  {:else}
                    <span class="truncate text-slate-200">#{grp.id} · {grp.name}</span>
                  {/if}
                  <span class="ml-2 shrink-0 font-mono tabular-nums text-slate-400">{grp.members}</span>
                </div>
              {/each}
            </div>
          {/if}
        </div>

        <div class="mt-4 border-t border-slate-800 pt-3">
          <div class="mb-2 text-[10px] font-semibold uppercase tracking-wider text-slate-500">
            Members ({selected.members.length})
          </div>
          <div class="max-h-64 space-y-1 overflow-y-auto">
            {#each selected.members as m, idx (`${m.company_id}-${m.employee_no}-${m.badge_id}-${idx}`)}
              <div class="flex items-center justify-between rounded bg-slate-950/60 px-2 py-1 text-[11px]">
                {#if onOpenBadge}
                  <button
                    type="button"
                    onclick={() => onOpenBadge(m.badge_id)}
                    class="truncate text-left text-sky-400 underline-offset-2 hover:text-sky-300 hover:underline"
                  >
                    {m.display_name}
                  </button>
                {:else}
                  <span class="truncate text-slate-200">{m.display_name}</span>
                {/if}
                <span class="ml-2 shrink-0 font-mono text-slate-400">{m.badge_id}</span>
              </div>
            {/each}
          </div>
        </div>
      </DetailPane>
    {/if}
  </div>
</div>
