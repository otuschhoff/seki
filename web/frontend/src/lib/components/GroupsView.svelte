<script lang="ts">
  import { Pencil, Plus, RefreshCw, Trash2 } from '@lucide/svelte';
  import type {
    AccessGroupConfigInput,
    AccessGroupDoorRule,
    AccessGroupInfo,
    AccessRuleConfigInput,
    DoorInfo,
    TableColumn
  } from '../../types';
  import { api } from '../api';
  import { t } from '../i18n.svelte';
  import { doorsForGroup, formatBadgeHolderLabel, formatDoorLabel, formatRuleLabel } from '../topology';
  import ConfirmModal from './ConfirmModal.svelte';
  import DataTable from './DataTable.svelte';
  import DetailPane from './DetailPane.svelte';
  import MultiFilterPicker from './MultiFilterPicker.svelte';
  import StatusBadge from './StatusBadge.svelte';
  import GroupModal from './modals/GroupModal.svelte';
  import RuleModal from './modals/RuleModal.svelte';

  interface Props {
    groups: AccessGroupInfo[];
    doors?: DoorInfo[];
    selectedId: string | null;
    isAdmin: boolean;
    onSelect: (id: string) => void;
    onOpenDoor?: (doorId: string) => void;
    onOpenDoorsForGroup?: (groupId: string) => void;
    onOpenCompany?: (companyId: string) => void;
    onOpenBadge?: (badgeId: string) => void;
    onRefresh: () => void;
    onNotify?: (tone: 'ok' | 'error', text: string) => void;
  }

  let {
    groups,
    doors = [],
    selectedId,
    isAdmin,
    onSelect,
    onOpenDoor,
    onOpenDoorsForGroup,
    onOpenCompany,
    onOpenBadge,
    onRefresh,
    onNotify
  }: Props = $props();

  let groupModalOpen = $state(false);
  let editingGroup = $state<AccessGroupInfo | null>(null);
  let deleteGroupOpen = $state(false);

  let ruleModalOpen = $state(false);
  let editingRule = $state<AccessGroupDoorRule | null>(null);
  let deletingRule = $state<AccessGroupDoorRule | null>(null);

  let busy = $state(false);
  let colFilters = $state<Record<string, string[]>>({});

  const doorOptions = $derived(
    [...doors]
      .sort((a, b) => (a.name || a.door_id).localeCompare(b.name || b.door_id))
      .map((d) => ({ value: formatDoorLabel(d), label: d.name || d.address, meta: d.door_id }))
  );

  function setDoorFilter(next: string[]) {
    if (next.length === 0) {
      const copy = { ...colFilters };
      delete copy.doors;
      colFilters = copy;
    } else {
      colFilters = { ...colFilters, doors: next };
    }
  }

  const selected = $derived(groups.find((g) => String(g.id) === selectedId) ?? groups[0] ?? null);

  const selectedGroupCompanies = $derived.by(() => {
    if (!selected?.members) return [];
    const map = new Map<number, { id: number; name: string; count: number }>();
    for (const m of selected.members) {
      const cur = map.get(m.company_id);
      if (cur) {
        cur.count += 1;
      } else {
        map.set(m.company_id, {
          id: m.company_id,
          name: m.company_name || `Company #${m.company_id}`,
          count: 1
        });
      }
    }
    return [...map.values()].sort((a, b) => b.count - a.count || a.id - b.id);
  });

  async function saveGroup(input: AccessGroupConfigInput, editId: number | null) {
    busy = true;
    try {
      if (editId !== null) {
        await api.updateGroup(editId, input);
        onNotify?.('ok', `Access group #${editId} updated.`);
      } else {
        await api.createGroup(input);
        onNotify?.('ok', `Access group #${input.id} created.`);
      }
      groupModalOpen = false;
      onRefresh();
    } catch (err) {
      onNotify?.('error', err instanceof Error ? err.message : 'Failed to save access group');
    } finally {
      busy = false;
    }
  }

  async function confirmDeleteGroup() {
    if (!selected) return;
    busy = true;
    try {
      await api.deleteGroup(selected.id);
      onNotify?.('ok', `Access group #${selected.id} deleted.`);
      deleteGroupOpen = false;
      onRefresh();
    } catch (err) {
      onNotify?.('error', err instanceof Error ? err.message : 'Failed to delete access group');
    } finally {
      busy = false;
    }
  }

  async function saveRule(input: AccessRuleConfigInput, editId: string | null) {
    busy = true;
    try {
      if (editId) {
        await api.updateRule(editId, input);
        onNotify?.('ok', `Rule ${editId} updated.`);
      } else {
        await api.createRule(input);
        onNotify?.('ok', `Door rule added to group #${input.group_id}.`);
      }
      ruleModalOpen = false;
      onRefresh();
    } catch (err) {
      onNotify?.('error', err instanceof Error ? err.message : 'Failed to save door rule');
    } finally {
      busy = false;
    }
  }

  async function confirmDeleteRule() {
    if (!deletingRule?.rule_id) return;
    busy = true;
    try {
      await api.deleteRule(deletingRule.rule_id);
      onNotify?.('ok', `Rule ${deletingRule.rule_id} deleted.`);
      deletingRule = null;
      onRefresh();
    } catch (err) {
      onNotify?.('error', err instanceof Error ? err.message : 'Failed to delete rule');
    } finally {
      busy = false;
    }
  }

  const columns: TableColumn<AccessGroupInfo>[] = [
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
    {
      key: 'active_badges',
      label: 'Active Badges',
      mono: true,
      align: 'right',
      count: true,
      value: (g) => g.active_badges,
      filterValues: (g) => (g.members ?? []).filter((m) => m.active).map(formatBadgeHolderLabel),
      sortValue: (g) => g.active_badges
    },
    {
      key: 'users_total',
      label: 'Total Users',
      mono: true,
      align: 'right',
      count: true,
      value: (g) => g.users_total,
      filterValues: (g) => (g.members ?? []).map(formatBadgeHolderLabel),
      sortValue: (g) => g.users_total
    },
    {
      key: 'doors',
      label: 'Doors',
      mono: true,
      align: 'right',
      count: true,
      value: (g) => (g.all_doors ? 'All (*)' : g.door_count),
      filterValues: (g) =>
        doors.length > 0
          ? doorsForGroup(g, doors).map(formatDoorLabel)
          : (g.doors ?? []).map((r) => (r.wildcard ? '* All Doors' : r.door_name || r.door_id || r.address || '-')),
      sortValue: (g) => g.door_count,
      link: (g) => {
        if ((!g.all_doors && g.door_count === 0) || !onOpenDoorsForGroup) return null;
        return {
          label: g.all_doors ? 'All (*)' : String(g.door_count),
          title: `Filter Doors by group ${g.name}`,
          onClick: () => onOpenDoorsForGroup(String(g.id))
        };
      }
    },
    {
      key: 'rules',
      label: 'Rules',
      mono: true,
      align: 'right',
      count: true,
      value: (g) => g.rule_count,
      filterValues: (g) => (g.doors ?? []).map(formatRuleLabel),
      sortValue: (g) => g.rule_count
    },
    { key: 'id', label: 'ID', mono: true, align: 'right', value: (g) => g.id, sortValue: (g) => g.id },
    { key: 'code', label: 'Code', mono: true, value: (g) => g.code || '-' }
  ];
</script>

<div class="flex min-h-0 flex-1 flex-col gap-3 p-4">
  <div class="flex items-center justify-between">
    <div>
      <h1 class="text-base font-semibold text-slate-100">{t('groups.title')}</h1>
      <p class="text-xs text-slate-400">{t('groups.subtitle')}</p>
    </div>
    <div class="flex flex-wrap items-center gap-2">
      {#if doorOptions.length > 0}
        <MultiFilterPicker
          label="Doors"
          placeholder="Filter groups by accessible door..."
          options={doorOptions}
          selected={colFilters.doors ?? []}
          onChange={setDoorFilter}
          testId="groups-door-filter-btn"
        />
      {/if}
      {#if isAdmin}
        <button
          type="button"
          onclick={() => {
            editingGroup = null;
            groupModalOpen = true;
          }}
          class="inline-flex items-center gap-1.5 rounded-md bg-sky-600 px-3 py-1.5 text-xs font-medium text-white hover:bg-sky-500"
        >
          <Plus class="h-3.5 w-3.5" /> Add Group
        </button>
      {/if}
      <button
        type="button"
        onclick={onRefresh}
        class="inline-flex items-center gap-1.5 rounded-md border border-slate-700 bg-slate-900 px-2.5 py-1.5 text-xs text-slate-300 hover:bg-slate-800"
        aria-label="Refresh access groups"
      >
        <RefreshCw class="h-3.5 w-3.5" />
      </button>
    </div>
  </div>

  <div class="flex min-h-0 flex-1 gap-1">
    <DataTable
      rows={groups}
      {columns}
      rowKey={(g) => String(g.id)}
      selectedKey={selected ? String(selected.id) : null}
      onSelect={(g) => onSelect(String(g.id))}
      bind:colFilters
      rowMuted={(g) => !g.active || g.deleted}
      searchPlaceholder="Filter groups by ID, code, name, member, door, rule..."
      exportName="seki-groups"
      emptyText="No access groups available."
    />

    {#if selected}
      <DetailPane defaultWidth={576}>
        <div class="flex items-start justify-between gap-2 border-b border-slate-800 pb-3">
          <div>
            <div class="font-mono text-sm font-semibold text-slate-100">#{selected.id} · {selected.name}</div>
            <div class="text-slate-400">{selected.schedule || 'Custom rules'}</div>
          </div>
          <StatusBadge tone={selected.active ? 'ok' : 'muted'} label={selected.state || (selected.active ? 'Active' : 'Inactive')} />
        </div>

        {#if isAdmin}
          <div class="mt-2.5 flex gap-2">
            <button
              type="button"
              onclick={() => {
                editingGroup = selected;
                groupModalOpen = true;
              }}
              class="flex flex-1 items-center justify-center gap-1 rounded border border-slate-700 bg-slate-800 px-2 py-1 text-xs text-slate-200 hover:bg-slate-700"
            >
              <Pencil class="h-3 w-3" /> Edit Group
            </button>
            <button
              type="button"
              onclick={() => (deleteGroupOpen = true)}
              class="inline-flex items-center justify-center gap-1 rounded border border-rose-500/40 bg-rose-500/10 px-2 py-1 text-xs text-rose-300 hover:bg-rose-500/20"
              aria-label="Delete access group"
            >
              <Trash2 class="h-3 w-3" />
            </button>
          </div>
        {/if}

        <div class="mt-3">
          <div class="mb-2 flex items-center justify-between">
            <span class="text-[10px] font-semibold uppercase tracking-wider text-slate-500">
              Door Rules ({selected.doors?.length ?? 0})
            </span>
            {#if isAdmin}
              <button
                type="button"
                onclick={() => {
                  editingRule = null;
                  ruleModalOpen = true;
                }}
                class="inline-flex items-center gap-1 rounded border border-slate-700 bg-slate-800 px-2 py-0.5 text-[11px] text-sky-300 hover:bg-slate-700"
              >
                <Plus class="h-3 w-3" /> Add Rule
              </button>
            {/if}
          </div>
          {#if !selected.doors || selected.doors.length === 0}
            <div class="text-slate-500">No explicit door rules.</div>
          {:else}
            <div class="space-y-1.5">
              {#each selected.doors as rule, i (`${rule.door_id ?? rule.terminal_idx}-${i}`)}
                <div class="rounded border border-slate-800 bg-slate-950/70 p-2 font-mono text-[11px]">
                  <div class="flex justify-between gap-2">
                    {#if !rule.wildcard && rule.door_id && onOpenDoor}
                      <button
                        type="button"
                        onclick={() => onOpenDoor(rule.door_id!)}
                        class="truncate text-left text-sky-400 underline-offset-2 hover:text-sky-300 hover:underline"
                      >
                        {rule.door_id} {rule.door_name || ''}
                      </button>
                    {:else}
                      <span class="truncate text-slate-200">{rule.wildcard ? '* (All Doors)' : `${rule.door_id || rule.terminal_idx} ${rule.door_name || ''}`}</span>
                    {/if}
                    <span class="shrink-0 text-sky-400">{rule.from_hhmm}-{rule.to_hhmm}</span>
                  </div>
                  <div class="mt-0.5 flex items-center justify-between text-slate-400">
                    <span>{rule.days || rule.day_mask}</span>
                    <span class="inline-flex items-center gap-1.5">
                      <span>{rule.source || 'db'}</span>
                      {#if isAdmin && rule.rule_id}
                        <button
                          type="button"
                          onclick={() => {
                            editingRule = rule;
                            ruleModalOpen = true;
                          }}
                          class="text-slate-400 hover:text-sky-300"
                          aria-label="Edit rule"
                        >
                          <Pencil class="h-3 w-3" />
                        </button>
                        <button
                          type="button"
                          onclick={() => (deletingRule = rule)}
                          class="text-slate-400 hover:text-rose-300"
                          aria-label="Delete rule"
                        >
                          <Trash2 class="h-3 w-3" />
                        </button>
                      {/if}
                    </span>
                  </div>
                </div>
              {/each}
            </div>
          {/if}
        </div>

        {#if selectedGroupCompanies.length > 0}
          <div class="mt-4 border-t border-slate-800 pt-3">
            <div class="mb-2 text-[10px] font-semibold uppercase tracking-wider text-slate-500">
              Companies ({selectedGroupCompanies.length})
            </div>
            <div class="space-y-1">
              {#each selectedGroupCompanies as co (co.id)}
                <div class="flex items-center justify-between rounded bg-slate-950/60 px-2 py-1 text-[11px]">
                  {#if onOpenCompany}
                    <button
                      type="button"
                      onclick={() => onOpenCompany(String(co.id))}
                      class="truncate text-left text-sky-400 underline-offset-2 hover:text-sky-300 hover:underline"
                    >
                      {co.name}
                    </button>
                  {:else}
                    <span class="truncate text-slate-200">{co.name}</span>
                  {/if}
                  <span class="ml-2 shrink-0 font-mono tabular-nums text-slate-400">{co.count}</span>
                </div>
              {/each}
            </div>
          </div>
        {/if}

        <div class="mt-4 border-t border-slate-800 pt-3">
          <div class="mb-2 text-[10px] font-semibold uppercase tracking-wider text-slate-500">
            Members ({selected.members?.length ?? 0})
          </div>
          {#if !selected.members || selected.members.length === 0}
            <div class="text-slate-500">No members listed.</div>
          {:else}
            <div class="max-h-52 space-y-1 overflow-y-auto">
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
          {/if}
        </div>
      </DetailPane>
    {/if}
  </div>

  <ConfirmModal
    open={deleteGroupOpen}
    title="Delete Access Group Override"
    message={`Remove config override for access group #${selected?.id ?? ''} (${selected?.name ?? ''})?`}
    confirmLabel="Delete Group"
    danger
    requireText={selected ? String(selected.id) : undefined}
    {busy}
    onConfirm={confirmDeleteGroup}
    onCancel={() => (deleteGroupOpen = false)}
  />

  <ConfirmModal
    open={Boolean(deletingRule)}
    title="Delete Door Access Rule"
    message={`Delete rule ${deletingRule?.rule_id ?? ''} for door ${deletingRule?.door_id || '*'}?`}
    confirmLabel="Delete Rule"
    danger
    {busy}
    onConfirm={confirmDeleteRule}
    onCancel={() => (deletingRule = null)}
  />

  <GroupModal
    open={groupModalOpen}
    initial={editingGroup}
    {busy}
    onSave={saveGroup}
    onCancel={() => (groupModalOpen = false)}
  />

  {#if selected}
    <RuleModal
      open={ruleModalOpen}
      groupId={selected.id}
      initial={editingRule}
      {busy}
      onSave={saveRule}
      onCancel={() => (ruleModalOpen = false)}
    />
  {/if}
</div>
