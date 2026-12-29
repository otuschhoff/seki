<script lang="ts">
  import { RefreshCw } from '@lucide/svelte';
  import type { BadgeDirectoryEntry, TableColumn } from '../../types';
  import DataTable from './DataTable.svelte';

  interface Props {
    badges: BadgeDirectoryEntry[];
    selectedId: string | null;
    onSelect: (id: string) => void;
    onOpenCompany?: (companyId: string) => void;
    onOpenGroup?: (groupId: string) => void;
    onRefresh: () => void;
  }

  let { badges, selectedId, onSelect, onOpenCompany, onOpenGroup, onRefresh }: Props = $props();

  let filterMode = $state<'all' | 'active' | 'missing_ad'>('all');

  const filtered = $derived.by(() => {
    if (filterMode === 'active') return badges.filter((b) => b.active);
    if (filterMode === 'missing_ad') return badges.filter((b) => !b.ad_username && !b.login_name);
    return badges;
  });

  const selectedBadgeRowKey = $derived.by(() => {
    if (!selectedId) return null;
    const match = filtered.find((b) => b.badge_id === selectedId);
    return match ? `${match.company_id}-${match.employee_no}-${match.badge_id}` : null;
  });

  const columns: TableColumn<BadgeDirectoryEntry>[] = [
    { key: 'badge', label: 'Badge ID', mono: true, value: (b) => b.badge_id },
    { key: 'name', label: 'Display Name', value: (b) => b.display_name },
    { key: 'ad', label: 'AD User', mono: true, value: (b) => b.ad_username || b.login_name || '-' },
    { key: 'email', label: 'Email', value: (b) => b.email || '-' },
    {
      key: 'company',
      label: 'Company',
      value: (b) => b.company_name || String(b.company_id),
      link: (b) => {
        if (!onOpenCompany) return null;
        return {
          label: b.company_name || `Company #${b.company_id}`,
          title: `Open company #${b.company_id}`,
          onClick: () => onOpenCompany(String(b.company_id))
        };
      }
    },
    {
      key: 'group',
      label: 'Access Group',
      value: (b) => b.access_group_name || b.access_group || '-',
      link: (b) => {
        if (!onOpenGroup || !b.access_group_id || b.access_group_id <= 0) return null;
        return {
          label: b.access_group_name || b.access_group || `Group #${b.access_group_id}`,
          title: `Open access group #${b.access_group_id}`,
          onClick: () => onOpenGroup(String(b.access_group_id))
        };
      }
    },
    {
      key: 'active',
      label: 'Status',
      value: (b) => (b.active ? 'active' : 'inactive'),
      badge: (b) => (b.active ? { tone: 'ok', label: 'Active' } : { tone: 'muted', label: 'Inactive' })
    }
  ];
</script>

<div class="flex min-h-0 flex-1 flex-col gap-3 p-4">
  <div class="flex flex-wrap items-center justify-between gap-2">
    <div>
      <h1 class="text-base font-semibold text-slate-100">Badge Directory</h1>
      <p class="text-xs text-slate-400">Read-only badge-to-person directory synchronized from the database</p>
    </div>
    <div class="flex items-center gap-2">
      <div class="inline-flex rounded-md border border-slate-700 bg-slate-900 p-0.5 text-xs">
        <button
          type="button"
          onclick={() => (filterMode = 'all')}
          class={`rounded px-2.5 py-1 ${filterMode === 'all' ? 'bg-sky-500/20 text-sky-300' : 'text-slate-400 hover:text-slate-200'}`}
        >
          All ({badges.length})
        </button>
        <button
          type="button"
          onclick={() => (filterMode = 'active')}
          class={`rounded px-2.5 py-1 ${filterMode === 'active' ? 'bg-sky-500/20 text-sky-300' : 'text-slate-400 hover:text-slate-200'}`}
        >
          Active
        </button>
        <button
          type="button"
          onclick={() => (filterMode = 'missing_ad')}
          class={`rounded px-2.5 py-1 ${filterMode === 'missing_ad' ? 'bg-amber-500/20 text-amber-300' : 'text-slate-400 hover:text-slate-200'}`}
        >
          Missing AD
        </button>
      </div>
      <button
        type="button"
        onclick={onRefresh}
        class="inline-flex items-center gap-1.5 rounded-md border border-slate-700 bg-slate-900 px-2.5 py-1.5 text-xs text-slate-300 hover:bg-slate-800"
        aria-label="Refresh badges"
      >
        <RefreshCw class="h-3.5 w-3.5" />
      </button>
    </div>
  </div>

  <DataTable
    rows={filtered}
    {columns}
    rowKey={(b) => `${b.company_id}-${b.employee_no}-${b.badge_id}`}
    selectedKey={selectedBadgeRowKey}
    onSelect={(b) => onSelect(b.badge_id)}
    searchPlaceholder="Search badge ID, person name, AD username, email, group..."
    exportName="seki-badges"
    emptyText="No badges match the current filter."
  />
</div>
