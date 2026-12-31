<script lang="ts">
  import { ListFilter, Pencil, Plus, RefreshCw, Trash2 } from '@lucide/svelte';
  import type { AccessGroupInfo, DoorConfigInput, DoorInfo, TableColumn, TerminalInfo } from '../../types';
  import { api } from '../api';
  import { t } from '../i18n.svelte';
  import { resolveTerminalColor } from '../terminalColor';
  import ConfirmModal from './ConfirmModal.svelte';
  import DataTable from './DataTable.svelte';
  import DetailPane from './DetailPane.svelte';
  import TerminalSwatch from './TerminalSwatch.svelte';
  import DoorModal from './modals/DoorModal.svelte';

  interface Props {
    doors: DoorInfo[];
    terminals?: TerminalInfo[];
    groups?: AccessGroupInfo[];
    selectedId: string | null;
    initialTerminalFilter?: string | null;
    initialGroupFilter?: string | null;
    isAdmin: boolean;
    onSelect: (id: string) => void;
    onOpenTerminal?: (terminalId: string) => void;
    onOpenGroup?: (groupId: string) => void;
    onRefresh: () => void;
    onNotify?: (tone: 'ok' | 'error', text: string) => void;
  }

  let {
    doors,
    terminals = [],
    groups = [],
    selectedId,
    initialTerminalFilter = null,
    initialGroupFilter = null,
    isAdmin,
    onSelect,
    onOpenTerminal,
    onOpenGroup,
    onRefresh,
    onNotify
  }: Props = $props();

  let modalOpen = $state(false);
  let editingDoor = $state<DoorInfo | null>(null);
  let deleteModalOpen = $state(false);
  let busy = $state(false);
  let colFilters = $state<Record<string, string[]>>({});
  let groupPickerOpen = $state(false);
  let groupPickerSearch = $state('');

  function doorMatchesGroup(door: DoorInfo, grp: AccessGroupInfo): boolean {
    return (
      Boolean(grp.all_doors) ||
      (grp.doors ?? []).some((r) => r.wildcard || r.door_id === door.door_id || r.address === door.address)
    );
  }

  const groupsByDoorId = $derived.by(() => {
    const map = new Map<string, AccessGroupInfo[]>();
    for (const d of doors) {
      map.set(d.door_id, groups.filter((g) => doorMatchesGroup(d, g)));
    }
    return map;
  });

  const sortedGroups = $derived([...groups].sort((a, b) => a.name.localeCompare(b.name)));
  const filteredPickerGroups = $derived.by(() => {
    const q = groupPickerSearch.trim().toLowerCase();
    if (!q) return sortedGroups;
    return sortedGroups.filter((g) => g.name.toLowerCase().includes(q) || String(g.id).includes(q));
  });

  const selectedGroupNames = $derived(colFilters.access_groups ?? []);

  const initialFilters = $derived.by(() => {
    const out: Record<string, string[]> = {};
    if (initialTerminalFilter) out.terminal = [initialTerminalFilter];
    if (initialGroupFilter) {
      const grp = groups.find((g) => String(g.id) === initialGroupFilter || g.name === initialGroupFilter);
      if (grp) out.access_groups = [grp.name];
    }
    return Object.keys(out).length > 0 ? out : undefined;
  });

  function toggleGroupFilter(name: string) {
    const cur = colFilters.access_groups ?? [];
    const next = cur.includes(name) ? cur.filter((v) => v !== name) : [...cur, name];
    if (next.length === 0) {
      const copy = { ...colFilters };
      delete copy.access_groups;
      colFilters = copy;
    } else {
      colFilters = { ...colFilters, access_groups: next };
    }
  }

  function clearGroupFilter() {
    const copy = { ...colFilters };
    delete copy.access_groups;
    colFilters = copy;
  }

  const selected = $derived(doors.find((d) => d.door_id === selectedId) ?? doors[0] ?? null);
  const terminalById = $derived(new Map(terminals.map((t) => [t.terminal_id, t])));
  const selectedTerminal = $derived(selected ? resolveTerminal(selected) : null);
  const authorizedGroupsForSelected = $derived(selected ? (groupsByDoorId.get(selected.door_id) ?? []) : []);

  function resolveTerminal(door: DoorInfo): { id: string; label: string; title: string; color: string | null } | null {
    if (!door.controller_id) return null;
    const match = terminalById.get(door.controller_id);
    const label = match?.name || door.controller_name || door.controller_id;
    const title = match ? `${match.terminal_id} (${match.ip})` : door.controller_ip ? `${door.controller_id} (${door.controller_ip})` : door.controller_id;
    const id = match?.terminal_id ?? door.controller_id;
    return { id, label, title, color: resolveTerminalColor(match ?? id, terminalById) };
  }

  async function saveDoor(input: DoorConfigInput, editId: string | null) {
    busy = true;
    try {
      if (editId) {
        await api.updateDoor(editId, input);
        onNotify?.('ok', `Door ${editId} updated.`);
      } else {
        await api.createDoor(input);
        onNotify?.('ok', `Door override created.`);
      }
      modalOpen = false;
      onRefresh();
    } catch (err) {
      onNotify?.('error', err instanceof Error ? err.message : 'Failed to save door');
    } finally {
      busy = false;
    }
  }

  async function confirmDelete() {
    if (!selected) return;
    busy = true;
    try {
      await api.deleteDoor(selected.door_id);
      onNotify?.('ok', `Door override ${selected.door_id} deleted.`);
      deleteModalOpen = false;
      onRefresh();
    } catch (err) {
      onNotify?.('error', err instanceof Error ? err.message : 'Failed to delete door');
    } finally {
      busy = false;
    }
  }

  const columns: TableColumn<DoorInfo>[] = [
    { key: 'name', label: 'Name', value: (d) => d.name || '-' },
    {
      key: 'terminal',
      label: 'Terminal',
      value: (d) => resolveTerminal(d)?.label || '-',
      swatch: (d) => resolveTerminal(d)?.color ?? null,
      link: (d) => {
        const term = resolveTerminal(d);
        if (!term || !onOpenTerminal) return null;
        return {
          label: term.label,
          title: `Open terminal ${term.title}`,
          onClick: () => onOpenTerminal(term.id)
        };
      }
    },
    {
      key: 'active',
      label: 'State',
      value: (d) => (d.active ? 'active' : 'inactive'),
      badge: (d) => (d.active ? { tone: 'ok', label: 'Active' } : { tone: 'muted', label: 'Inactive' })
    },
    {
      key: 'access',
      label: 'Access',
      value: (d) => (d.access_enabled ? 'enabled' : 'disabled'),
      badge: (d) => (d.access_enabled ? { tone: 'info', label: 'Enabled' } : { tone: 'warn', label: 'Off' })
    },
    {
      key: 'access_groups',
      label: 'Access Groups',
      mono: true,
      align: 'right',
      count: true,
      value: (d) => (groupsByDoorId.get(d.door_id) ?? []).length,
      filterValues: (d) => (groupsByDoorId.get(d.door_id) ?? []).map((g) => g.name),
      sortValue: (d) => (groupsByDoorId.get(d.door_id) ?? []).length
    },
    { key: 'door_id', label: 'Door ID', mono: true, value: (d) => d.door_id },
    { key: 'address', label: 'Addr', mono: true, value: (d) => d.address },
    { key: 'source', label: 'Source', value: (d) => d.source }
  ];
</script>

<div class="flex min-h-0 flex-1 flex-col gap-3 p-4">
  <div class="flex items-center justify-between">
    <div>
      <h1 class="text-base font-semibold text-slate-100">{t('doors.title')}</h1>
      <p class="text-xs text-slate-400">{t('doors.subtitle')}</p>
    </div>
    <div class="flex flex-wrap items-center gap-2">
      {#if sortedGroups.length > 0}
        <div class="relative">
          <button
            type="button"
            onclick={() => {
              groupPickerOpen = !groupPickerOpen;
              groupPickerSearch = '';
            }}
            data-testid="doors-group-filter-btn"
            class={`inline-flex items-center gap-1.5 rounded-md border px-2.5 py-1.5 text-xs ${
              selectedGroupNames.length > 0
                ? 'border-sky-500/50 bg-sky-500/15 text-sky-300'
                : 'border-slate-700 bg-slate-900 text-slate-300 hover:bg-slate-800'
            }`}
          >
            <ListFilter class="h-3.5 w-3.5" />
            Access Groups{#if selectedGroupNames.length > 0}{' '}({selectedGroupNames.length}){/if}
          </button>
          {#if groupPickerOpen}
            <div class="absolute right-0 top-full z-30 mt-1 w-72 rounded-lg border border-slate-700 bg-slate-900 p-2 text-xs shadow-2xl">
              <div class="mb-1.5 flex items-center gap-1.5">
                <input
                  type="text"
                  bind:value={groupPickerSearch}
                  placeholder="Filter access groups by name..."
                  aria-label="Filter access groups by name"
                  class="w-full px-2 py-1 text-[11px]"
                />
                {#if selectedGroupNames.length > 0}
                  <button
                    type="button"
                    onclick={clearGroupFilter}
                    class="shrink-0 rounded px-1.5 py-1 text-[10px] text-sky-400 hover:bg-slate-800"
                  >
                    Clear
                  </button>
                {/if}
              </div>
              <div class="max-h-60 space-y-0.5 overflow-y-auto">
                {#each filteredPickerGroups as grp (grp.id)}
                  <label class="flex cursor-pointer items-center justify-between gap-2 rounded px-1.5 py-1 text-[11px] text-slate-200 hover:bg-slate-800/80">
                    <span class="flex min-w-0 items-center gap-1.5">
                      <input
                        type="checkbox"
                        checked={selectedGroupNames.includes(grp.name)}
                        onchange={() => toggleGroupFilter(grp.name)}
                        class="h-3.5 w-3.5 shrink-0"
                      />
                      <span class="truncate">{grp.name}</span>
                    </span>
                    <span class="shrink-0 font-mono text-[10px] text-slate-500">#{grp.id}</span>
                  </label>
                {/each}
              </div>
            </div>
          {/if}
        </div>
      {/if}
      {#if isAdmin}
        <button
          type="button"
          onclick={() => {
            editingDoor = null;
            modalOpen = true;
          }}
          class="inline-flex items-center gap-1.5 rounded-md bg-sky-600 px-3 py-1.5 text-xs font-medium text-white hover:bg-sky-500"
        >
          <Plus class="h-3.5 w-3.5" /> Add Door
        </button>
      {/if}
      <button
        type="button"
        onclick={onRefresh}
        class="inline-flex items-center gap-1.5 rounded-md border border-slate-700 bg-slate-900 px-2.5 py-1.5 text-xs text-slate-300 hover:bg-slate-800"
        aria-label="Refresh doors"
      >
        <RefreshCw class="h-3.5 w-3.5" />
      </button>
    </div>
  </div>

  <div class="flex min-h-0 flex-1 gap-1">
    <DataTable
      rows={doors}
      {columns}
      rowKey={(d) => d.door_id}
      selectedKey={selected?.door_id ?? null}
      onSelect={(d) => onSelect(d.door_id)}
      bind:colFilters
      initialColumnFilters={initialFilters}
      searchPlaceholder="Filter by door ID, address, name, terminal, access group..."
      exportName="seki-doors"
      emptyText="No doors match the current filter."
    />

    {#if selected}
      <DetailPane defaultWidth={480}>
        <div class="border-b border-slate-800 pb-3">
          <div class="font-mono text-sm font-semibold text-slate-100">{selected.door_id} · {selected.address}</div>
          <div class="text-slate-400">{selected.name || 'Unnamed door'}</div>
          {#if isAdmin}
            <div class="mt-2.5 flex gap-2">
              <button
                type="button"
                onclick={() => {
                  editingDoor = selected;
                  modalOpen = true;
                }}
                class="flex flex-1 items-center justify-center gap-1 rounded border border-slate-700 bg-slate-800 px-2 py-1 text-xs text-slate-200 hover:bg-slate-700"
              >
                <Pencil class="h-3 w-3" /> Edit
              </button>
              <button
                type="button"
                onclick={() => (deleteModalOpen = true)}
                class="inline-flex items-center justify-center gap-1 rounded border border-rose-500/40 bg-rose-500/10 px-2 py-1 text-xs text-rose-300 hover:bg-rose-500/20"
                aria-label="Delete door override"
              >
                <Trash2 class="h-3 w-3" />
              </button>
            </div>
          {/if}
        </div>
        <dl class="mt-3 space-y-2">
          <div class="flex justify-between"><dt class="text-slate-400">Index</dt><dd class="font-mono tabular-nums">{selected.index}</dd></div>
          <div class="flex justify-between"><dt class="text-slate-400">GID / DID</dt><dd class="font-mono tabular-nums">{selected.gid} / {selected.did}</dd></div>
          <div class="flex justify-between"><dt class="text-slate-400">Type</dt><dd>{selected.type || '-'}</dd></div>
          <div class="flex justify-between">
            <dt class="text-slate-400">Terminal</dt>
            <dd>
              {#if selectedTerminal}
                {#if onOpenTerminal}
                  <button
                    type="button"
                    onclick={() => onOpenTerminal(selectedTerminal.id)}
                    class="inline-flex items-center gap-1.5 text-sky-400 underline-offset-2 hover:text-sky-300 hover:underline"
                  >
                    <TerminalSwatch color={selectedTerminal.color} />
                    <span>{selectedTerminal.label}</span>
                  </button>
                {:else}
                  <span class="inline-flex items-center gap-1.5">
                    <TerminalSwatch color={selectedTerminal.color} />
                    <span>{selectedTerminal.label}</span>
                  </span>
                {/if}
              {:else}
                -
              {/if}
            </dd>
          </div>
          <div class="flex justify-between"><dt class="text-slate-400">Controller ID</dt><dd class="font-mono">{selected.controller_id || '-'}</dd></div>
          <div class="flex justify-between"><dt class="text-slate-400">Controller IP</dt><dd class="font-mono">{selected.controller_ip || '-'}</dd></div>
          <div class="flex justify-between"><dt class="text-slate-400">Model</dt><dd>{selected.controller_model || '-'}</dd></div>
          <div class="flex justify-between"><dt class="text-slate-400">Source</dt><dd class="font-mono">{selected.source}</dd></div>
        </dl>

        {#if authorizedGroupsForSelected.length > 0}
          <div class="mt-4 border-t border-slate-800 pt-3">
            <div class="mb-2 text-[10px] font-semibold uppercase tracking-wider text-slate-500">
              Authorized Groups ({authorizedGroupsForSelected.length})
            </div>
            <div class="max-h-52 space-y-1 overflow-y-auto">
              {#each authorizedGroupsForSelected as grp (grp.id)}
                <div class="flex items-center justify-between rounded bg-slate-950/60 px-2 py-1 text-[11px]">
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
                  <span class="ml-2 shrink-0 font-mono text-[10px] text-slate-500">{grp.all_doors ? '*' : ''}</span>
                </div>
              {/each}
            </div>
          </div>
        {/if}
      </DetailPane>
    {/if}
  </div>

  <ConfirmModal
    open={deleteModalOpen}
    title="Delete Door Override"
    message={`Remove config override for door ${selected?.door_id ?? ''} (${selected?.name || selected?.address || ''})?`}
    confirmLabel="Delete Override"
    danger
    {busy}
    onConfirm={confirmDelete}
    onCancel={() => (deleteModalOpen = false)}
  />

  <DoorModal
    open={modalOpen}
    initial={editingDoor}
    {busy}
    onSave={saveDoor}
    onCancel={() => (modalOpen = false)}
  />
</div>
