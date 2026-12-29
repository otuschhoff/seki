<script lang="ts">
  import { Pencil, Plus, RefreshCw, Trash2 } from '@lucide/svelte';
  import type { AccessGroupInfo, DoorConfigInput, DoorInfo, TableColumn, TerminalInfo } from '../../types';
  import { api } from '../api';
  import ConfirmModal from './ConfirmModal.svelte';
  import DataTable from './DataTable.svelte';
  import DetailPane from './DetailPane.svelte';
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
  let groupFilterId = $state('');

  $effect(() => {
    groupFilterId = initialGroupFilter ?? '';
  });

  function doorMatchesGroup(door: DoorInfo, grp: AccessGroupInfo): boolean {
    return (
      Boolean(grp.all_doors) ||
      (grp.doors ?? []).some((r) => r.wildcard || r.door_id === door.door_id || r.address === door.address)
    );
  }

  const visibleDoors = $derived.by(() => {
    if (!groupFilterId) return doors;
    const grp = groups.find((g) => String(g.id) === groupFilterId);
    if (!grp) return doors;
    return doors.filter((d) => doorMatchesGroup(d, grp));
  });

  const sortedGroups = $derived([...groups].sort((a, b) => a.name.localeCompare(b.name)));
  const selected = $derived(visibleDoors.find((d) => d.door_id === selectedId) ?? visibleDoors[0] ?? null);
  const terminalById = $derived(new Map(terminals.map((t) => [t.terminal_id, t])));

  const groupsByDoorId = $derived.by(() => {
    const map = new Map<string, AccessGroupInfo[]>();
    for (const d of doors) {
      map.set(d.door_id, groups.filter((g) => doorMatchesGroup(d, g)));
    }
    return map;
  });

  const authorizedGroupsForSelected = $derived(selected ? (groupsByDoorId.get(selected.door_id) ?? []) : []);

  function resolveTerminal(door: DoorInfo): { id: string; label: string; title: string } | null {
    if (!door.controller_id) return null;
    const match = terminalById.get(door.controller_id);
    const label = match?.name || door.controller_name || door.controller_id;
    const title = match ? `${match.terminal_id} (${match.ip})` : door.controller_ip ? `${door.controller_id} (${door.controller_ip})` : door.controller_id;
    return { id: match?.terminal_id ?? door.controller_id, label, title };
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
      <h1 class="text-base font-semibold text-slate-100">Doors</h1>
      <p class="text-xs text-slate-400">Physical doors and sub-readers mapped to controller terminals</p>
    </div>
    <div class="flex flex-wrap items-center gap-2">
      {#if sortedGroups.length > 0}
        <select
          bind:value={groupFilterId}
          aria-label="Filter doors by access group"
          data-testid="doors-group-filter"
          class="max-w-xs px-2.5 py-1.5 text-xs"
        >
          <option value="">All Access Groups</option>
          {#each sortedGroups as grp (grp.id)}
            <option value={String(grp.id)}>#{grp.id} · {grp.name}</option>
          {/each}
        </select>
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
      rows={visibleDoors}
      {columns}
      rowKey={(d) => d.door_id}
      selectedKey={selected?.door_id ?? null}
      onSelect={(d) => onSelect(d.door_id)}
      initialColumnFilters={initialTerminalFilter ? { terminal: [initialTerminalFilter] } : undefined}
      searchPlaceholder="Filter by door ID, address, name, terminal..."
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
              {#if resolveTerminal(selected) && onOpenTerminal}
                <button
                  type="button"
                  onclick={() => onOpenTerminal(resolveTerminal(selected)!.id)}
                  class="text-sky-400 underline-offset-2 hover:text-sky-300 hover:underline"
                >
                  {resolveTerminal(selected)!.label}
                </button>
              {:else}
                {resolveTerminal(selected)?.label || '-'}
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
