<script lang="ts">
  import { Search } from '@lucide/svelte';
  import type { AccessGroupInfo, BadgeDirectoryEntry, CompanySummary, DoorInfo, NavSection, TerminalInfo } from '../../types';

  export interface PaletteItem {
    id: string;
    category: string;
    title: string;
    subtitle: string;
    run: () => void;
  }

  interface Props {
    open: boolean;
    onClose: () => void;
    onNavigate: (section: NavSection, selectId?: string) => void;
    onProbeAll: () => void;
    onToggleDrawer: () => void;
    terminals: TerminalInfo[];
    doors: DoorInfo[];
    groups: AccessGroupInfo[];
    companies?: CompanySummary[];
    badges: BadgeDirectoryEntry[];
  }

  let { open, onClose, onNavigate, onProbeAll, onToggleDrawer, terminals, doors, groups, companies = [], badges }: Props = $props();

  let query = $state('');
  let cursor = $state(0);

  $effect(() => {
    if (!open) {
      query = '';
      cursor = 0;
    }
  });

  const allItems = $derived.by<PaletteItem[]>(() => {
    const items: PaletteItem[] = [
      { id: 'act-probe', category: 'Action', title: 'Probe all terminals', subtitle: 'Send live wire probe to all configured terminals', run: onProbeAll },
      { id: 'act-drawer', category: 'Action', title: 'Toggle Live Event Monitor', subtitle: 'Show or hide bottom SSE log stream', run: onToggleDrawer },
      { id: 'nav-dash', category: 'View', title: 'Dashboard', subtitle: 'Daemon status and KPI overview', run: () => onNavigate('dashboard') },
      { id: 'nav-db', category: 'View', title: 'SQL & Sync', subtitle: 'Database health, catch-up buffer, and sync', run: () => onNavigate('database') },
      { id: 'nav-audit', category: 'View', title: 'Audit Trail', subtitle: 'Config and terminal event audit streams', run: () => onNavigate('audit') },
      { id: 'nav-rec', category: 'View', title: 'Raw I/O Recorder', subtitle: 'Hex wire capture playback and toggles', run: () => onNavigate('recorder') }
    ];
    for (const t of terminals) {
      items.push({
        id: `term-${t.terminal_id}`,
        category: 'Terminal',
        title: `${t.terminal_id} · ${t.name || t.address}`,
        subtitle: `${t.address} · ${t.ip} · ${t.online ? 'online' : 'offline'}`,
        run: () => onNavigate('terminals', t.terminal_id)
      });
    }
    for (const d of doors) {
      items.push({
        id: `door-${d.door_id}`,
        category: 'Door',
        title: `${d.door_id} · ${d.name || d.address}`,
        subtitle: `${d.address} · ctrl ${d.controller_id || '-'}`,
        run: () => onNavigate('doors', d.door_id)
      });
    }
    for (const g of groups) {
      items.push({
        id: `grp-${g.id}`,
        category: 'Group',
        title: `#${g.id} · ${g.name}`,
        subtitle: `${g.active_badges} active badges · ${g.door_count} doors`,
        run: () => onNavigate('groups', String(g.id))
      });
    }
    for (const c of companies) {
      items.push({
        id: `co-${c.id}`,
        category: 'Company',
        title: `#${c.id} · ${c.name}`,
        subtitle: `${c.active_badges}/${c.badges_total} badges · ${c.groups.length} groups`,
        run: () => onNavigate('companies', String(c.id))
      });
    }
    for (const [idx, b] of badges.slice(0, 300).entries()) {
      items.push({
        id: `badge-${b.company_id}-${b.employee_no}-${b.badge_id}-${idx}`,
        category: 'Badge',
        title: `${b.badge_id} · ${b.display_name}`,
        subtitle: `${b.ad_username || b.login_name || 'no AD user'} · ${b.access_group_name || '-'}`,
        run: () => onNavigate('badges', b.badge_id)
      });
    }
    return items;
  });

  const matches = $derived.by(() => {
    const q = query.trim().toLowerCase();
    if (!q) return allItems.slice(0, 14);
    return allItems
      .filter(
        (it) =>
          it.title.toLowerCase().includes(q) ||
          it.subtitle.toLowerCase().includes(q) ||
          it.category.toLowerCase().includes(q)
      )
      .slice(0, 20);
  });

  function choose(item: PaletteItem) {
    onClose();
    item.run();
  }

  function onKeydown(e: KeyboardEvent) {
    if (e.key === 'Escape') {
      e.preventDefault();
      onClose();
    } else if (e.key === 'ArrowDown') {
      e.preventDefault();
      cursor = matches.length ? (cursor + 1) % matches.length : 0;
    } else if (e.key === 'ArrowUp') {
      e.preventDefault();
      cursor = matches.length ? (cursor - 1 + matches.length) % matches.length : 0;
    } else if (e.key === 'Enter' && matches[cursor]) {
      e.preventDefault();
      choose(matches[cursor]);
    }
  }
</script>

{#if open}
  <div
    class="fixed inset-0 z-50 flex items-start justify-center bg-slate-950/70 pt-20 p-4 backdrop-blur-xs"
    role="dialog"
    aria-modal="true"
    aria-label="Command palette"
  >
    <div class="w-full max-w-xl overflow-hidden rounded-xl border border-slate-700 bg-slate-900 shadow-2xl">
      <div class="flex items-center gap-2 border-b border-slate-800 px-3 py-2.5">
        <Search class="h-4 w-4 text-sky-400" />
        <input
          type="text"
          bind:value={query}
          onkeydown={onKeydown}
          placeholder="Search terminals, doors, groups, badges, or actions..."
          aria-label="Search command palette"
          class="w-full border-none bg-transparent text-sm text-slate-100 placeholder:text-slate-500 focus:ring-0"
        />
        <kbd class="rounded border border-slate-700 px-1.5 py-0.5 font-mono text-[10px] text-slate-400">ESC</kbd>
      </div>
      <div class="max-h-80 overflow-y-auto py-1">
        {#if matches.length === 0}
          <div class="px-4 py-6 text-center text-xs text-slate-500">No matches found.</div>
        {:else}
          {#each matches as item, idx (item.id)}
            <button
              type="button"
              onclick={() => choose(item)}
              class={`flex w-full items-center justify-between px-3.5 py-2 text-left text-xs ${
                idx === cursor ? 'bg-sky-500/15 text-white' : 'text-slate-200 hover:bg-slate-800/80'
              }`}
            >
              <div class="min-w-0 pr-3">
                <div class="truncate font-medium">{item.title}</div>
                <div class="truncate font-mono text-[11px] text-slate-400">{item.subtitle}</div>
              </div>
              <span class="shrink-0 rounded border border-slate-700 bg-slate-800 px-1.5 py-0.5 text-[10px] uppercase text-slate-300">
                {item.category}
              </span>
            </button>
          {/each}
        {/if}
      </div>
    </div>
  </div>
{/if}
