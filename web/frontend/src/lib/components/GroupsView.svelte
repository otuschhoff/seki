<script lang="ts">
  import { RefreshCw } from '@lucide/svelte';
  import type { AccessGroupInfo, TableColumn } from '../../types';
  import DataTable from './DataTable.svelte';
  import StatusBadge from './StatusBadge.svelte';

  interface Props {
    groups: AccessGroupInfo[];
    selectedId: string | null;
    onSelect: (id: string) => void;
    onRefresh: () => void;
  }

  let { groups, selectedId, onSelect, onRefresh }: Props = $props();

  const selected = $derived(groups.find((g) => String(g.id) === selectedId) ?? groups[0] ?? null);

  const columns: TableColumn<AccessGroupInfo>[] = [
    { key: 'id', label: 'ID', mono: true, align: 'right', value: (g) => g.id, sortValue: (g) => g.id },
    { key: 'code', label: 'Code', mono: true, value: (g) => g.code || '-' },
    { key: 'name', label: 'Name', value: (g) => g.name },
    {
      key: 'state',
      label: 'State',
      value: (g) => g.state,
      badge: (g) =>
        g.deleted
          ? { tone: 'error', label: 'Deleted' }
          : g.active
            ? { tone: 'ok', label: g.state || 'Active' }
            : { tone: 'muted', label: g.state || 'Inactive' }
    },
    { key: 'badges', label: 'Active Badges', mono: true, align: 'right', value: (g) => `${g.active_badges} / ${g.users_total}`, sortValue: (g) => g.active_badges },
    { key: 'doors', label: 'Doors', mono: true, align: 'right', value: (g) => (g.all_doors ? 'All (*)' : g.door_count), sortValue: (g) => g.door_count },
    { key: 'rules', label: 'Rules', mono: true, align: 'right', value: (g) => g.rule_count, sortValue: (g) => g.rule_count }
  ];
</script>

<div class="flex min-h-0 flex-1 flex-col gap-3 p-4">
  <div class="flex items-center justify-between">
    <div>
      <h1 class="text-base font-semibold text-slate-100">Access Groups</h1>
      <p class="text-xs text-slate-400">Door access profiles, day/time schedules, and badge memberships</p>
    </div>
    <button
      type="button"
      onclick={onRefresh}
      class="inline-flex items-center gap-1.5 rounded-md border border-slate-700 bg-slate-900 px-2.5 py-1.5 text-xs text-slate-300 hover:bg-slate-800"
      aria-label="Refresh access groups"
    >
      <RefreshCw class="h-3.5 w-3.5" />
    </button>
  </div>

  <div class="flex min-h-0 flex-1 gap-3">
    <DataTable
      rows={groups}
      {columns}
      rowKey={(g) => String(g.id)}
      selectedKey={selected ? String(selected.id) : null}
      onSelect={(g) => onSelect(String(g.id))}
      searchPlaceholder="Filter groups by ID, code, name..."
      exportName="seki-groups"
      emptyText="No access groups available."
    />

    {#if selected}
      <aside class="flex w-96 shrink-0 flex-col overflow-y-auto rounded-lg border border-slate-800 bg-slate-900/80 p-4 text-xs">
        <div class="flex items-start justify-between gap-2 border-b border-slate-800 pb-3">
          <div>
            <div class="font-mono text-sm font-semibold text-slate-100">#{selected.id} · {selected.name}</div>
            <div class="text-slate-400">{selected.schedule || 'Custom rules'}</div>
          </div>
          <StatusBadge tone={selected.active ? 'ok' : 'muted'} label={selected.state || (selected.active ? 'Active' : 'Inactive')} />
        </div>

        <div class="mt-3">
          <div class="mb-2 text-[10px] font-semibold uppercase tracking-wider text-slate-500">
            Door Rules ({selected.doors?.length ?? 0})
          </div>
          {#if !selected.doors || selected.doors.length === 0}
            <div class="text-slate-500">No explicit door rules.</div>
          {:else}
            <div class="space-y-1.5">
              {#each selected.doors as rule, i (`${rule.door_id ?? rule.terminal_idx}-${i}`)}
                <div class="rounded border border-slate-800 bg-slate-950/70 p-2 font-mono text-[11px]">
                  <div class="flex justify-between">
                    <span class="text-slate-200">{rule.wildcard ? '* (All Doors)' : `${rule.door_id || rule.terminal_idx} ${rule.door_name || ''}`}</span>
                    <span class="text-sky-400">{rule.from_hhmm}-{rule.to_hhmm}</span>
                  </div>
                  <div class="mt-0.5 flex justify-between text-slate-400">
                    <span>{rule.days || rule.day_mask}</span>
                    <span>{rule.source || 'db'}</span>
                  </div>
                </div>
              {/each}
            </div>
          {/if}
        </div>

        <div class="mt-4 border-t border-slate-800 pt-3">
          <div class="mb-2 text-[10px] font-semibold uppercase tracking-wider text-slate-500">
            Members ({selected.members?.length ?? 0})
          </div>
          {#if !selected.members || selected.members.length === 0}
            <div class="text-slate-500">No members listed.</div>
          {:else}
            <div class="max-h-52 space-y-1 overflow-y-auto">
              {#each selected.members as m (m.badge_id)}
                <div class="flex items-center justify-between rounded bg-slate-950/60 px-2 py-1 text-[11px]">
                  <span class="truncate text-slate-200">{m.display_name}</span>
                  <span class="ml-2 shrink-0 font-mono text-slate-400">{m.badge_id}</span>
                </div>
              {/each}
            </div>
          {/if}
        </div>
      </aside>
    {/if}
  </div>
</div>
