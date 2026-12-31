<script lang="ts">
  import { Search } from '@lucide/svelte';
  import { tick } from 'svelte';
  import type { AccessGroupInfo, BadgeDirectoryEntry, CompanySummary, DoorInfo, NavSection, TerminalInfo } from '../../types';
  import { t } from '../i18n.svelte';
  import { resolveTerminalColor } from '../terminalColor';
  import TerminalSwatch from './TerminalSwatch.svelte';

  export interface PaletteItem {
    id: string;
    category: string;
    title: string;
    subtitle: string;
    swatch?: string | null;
    searchText: string;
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
  let inputEl = $state<HTMLInputElement | null>(null);

  $effect(() => {
    if (!open) {
      query = '';
      cursor = 0;
      return;
    }
    void tick().then(() => {
      inputEl?.focus();
      inputEl?.select();
    });
    const onGlobalKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape') {
        e.preventDefault();
        e.stopPropagation();
        onClose();
      }
    };
    window.addEventListener('keydown', onGlobalKey, true);
    return () => {
      window.removeEventListener('keydown', onGlobalKey, true);
    };
  });

  $effect(() => {
    // Keep selection cursor valid whenever the filter query changes.
    void query;
    cursor = 0;
  });

  const allItems = $derived.by<PaletteItem[]>(() => {
    const items: PaletteItem[] = [
      { id: 'act-probe', category: t('palette.cat.action'), title: t('dashboard.probeAll'), subtitle: 'Send live wire probe to all configured terminals', searchText: 'action probe all terminals wire reachability', run: onProbeAll },
      { id: 'act-drawer', category: t('palette.cat.action'), title: t('drawer.title'), subtitle: 'Show or hide bottom SSE log stream', searchText: 'action toggle live event monitor sse logs drawer', run: onToggleDrawer },
      { id: 'nav-dash', category: t('palette.cat.view'), title: t('nav.dashboard'), subtitle: t('dashboard.subtitle'), searchText: 'view dashboard status kpi overview', run: () => onNavigate('dashboard') },
      { id: 'nav-trace', category: t('palette.cat.view'), title: t('nav.userTrace'), subtitle: t('trace.subtitle'), searchText: 'view user trace diagram path badges doors terminals', run: () => onNavigate('user-trace') },
      { id: 'nav-comp', category: t('palette.cat.view'), title: t('nav.companies'), subtitle: t('companies.subtitle'), searchText: 'view companies organizations', run: () => onNavigate('companies') },
      { id: 'nav-db', category: t('palette.cat.view'), title: t('nav.database'), subtitle: t('database.subtitle'), searchText: 'view sql database health sync spool', run: () => onNavigate('database') },
      { id: 'nav-audit', category: t('palette.cat.view'), title: t('nav.audit'), subtitle: t('audit.subtitle'), searchText: 'view audit trail config terminal events', run: () => onNavigate('audit') },
      { id: 'nav-rec', category: t('palette.cat.view'), title: t('nav.recorder'), subtitle: t('recorder.subtitle'), searchText: 'view raw io recorder hex udp capture', run: () => onNavigate('recorder') }
    ];
    for (const [idx, term] of terminals.entries()) {
      const status = term.disabled ? 'disabled' : term.online ? 'online' : 'offline';
      items.push({
        id: `term-${term.terminal_id}-${idx}`,
        category: t('palette.cat.terminal'),
        title: `${term.terminal_id} · ${term.name || term.address}`,
        subtitle: `${term.address} · ${term.ip}:${term.port} · ${term.model || 'unknown model'} · ${status}`,
        swatch: resolveTerminalColor(term),
        searchText: [
          'terminal',
          term.terminal_id,
          term.address,
          term.name,
          term.ip,
          String(term.port),
          term.model,
          term.program_number,
          term.encoding,
          status
        ]
          .filter(Boolean)
          .join(' ')
          .toLowerCase(),
        run: () => onNavigate('terminals', term.terminal_id)
      });
    }
    for (const [idx, d] of doors.entries()) {
      items.push({
        id: `door-${d.door_id}-${idx}`,
        category: 'Door',
        title: `${d.door_id} · ${d.name || d.address}`,
        subtitle: `${d.address} · ${d.controller_name || d.controller_id || '-'} · ${d.source}`,
        searchText: [
          'door',
          d.door_id,
          d.address,
          d.name,
          d.type,
          d.controller_id,
          d.controller_addr,
          d.controller_name,
          d.controller_ip,
          d.controller_model,
          d.source,
          d.active ? 'active' : 'inactive'
        ]
          .filter(Boolean)
          .join(' ')
          .toLowerCase(),
        run: () => onNavigate('doors', d.door_id)
      });
    }
    for (const [idx, g] of groups.entries()) {
      items.push({
        id: `grp-${g.id}-${idx}`,
        category: 'Group',
        title: `#${g.id} · ${g.name}`,
        subtitle: `${g.active_badges} active badges · ${g.door_count} doors · ${g.schedule || g.state}`,
        searchText: ['group', 'access group', String(g.id), g.code, g.name, g.state, g.schedule]
          .filter(Boolean)
          .join(' ')
          .toLowerCase(),
        run: () => onNavigate('groups', String(g.id))
      });
    }
    for (const [idx, c] of companies.entries()) {
      items.push({
        id: `co-${c.id}-${idx}`,
        category: 'Company',
        title: `#${c.id} · ${c.name}`,
        subtitle: `${c.active_badges}/${c.badges_total} badges · ${c.groups.length} groups`,
        searchText: ['company', String(c.id), c.name, ...c.groups.map((g) => g.name)]
          .filter(Boolean)
          .join(' ')
          .toLowerCase(),
        run: () => onNavigate('companies', String(c.id))
      });
    }
    for (const [idx, b] of badges.entries()) {
      items.push({
        id: `badge-${b.company_id}-${b.employee_no}-${b.badge_id}-${idx}`,
        category: 'Badge',
        title: `${b.badge_id} · ${b.display_name}`,
        subtitle: `${b.ad_username || b.login_name || 'no AD user'} · ${b.company_name || ''} · ${b.access_group_name || '-'}`,
        searchText: [
          'badge',
          b.badge_id,
          b.display_name,
          b.first_name,
          b.ad_username,
          b.login_name,
          b.email,
          b.company_name,
          String(b.company_id),
          String(b.employee_no),
          b.access_group_name,
          b.access_group,
          b.active ? 'active' : 'inactive'
        ]
          .filter(Boolean)
          .join(' ')
          .toLowerCase(),
        run: () => onNavigate('badges', b.badge_id)
      });
    }
    return items;
  });

  const matches = $derived.by(() => {
    const terms = query
      .trim()
      .toLowerCase()
      .split(/\s+/)
      .filter(Boolean);
    if (terms.length === 0) return allItems.slice(0, 14);
    return allItems.filter((it) => terms.every((term) => it.searchText.includes(term))).slice(0, 30);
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
  <!-- svelte-ignore a11y_click_events_have_key_events -->
  <!-- svelte-ignore a11y_no_noninteractive_element_interactions -->
  <div
    data-testid="palette-backdrop"
    tabindex="-1"
    onclick={(e) => {
      if (e.target === e.currentTarget) onClose();
    }}
    class="fixed inset-0 z-50 flex items-start justify-center bg-slate-950/70 pt-20 p-4 backdrop-blur-xs"
    role="dialog"
    aria-modal="true"
    aria-label="Command palette"
  >
    <div class="w-full max-w-xl overflow-hidden rounded-xl border border-slate-700 bg-slate-900 shadow-2xl">
      <div class="flex items-center gap-2 border-b border-slate-800 px-3 py-2.5">
        <Search class="h-4 w-4 text-sky-400" />
        <input
          bind:this={inputEl}
          type="text"
          bind:value={query}
          onkeydown={onKeydown}
          placeholder={t('palette.placeholder')}
          aria-label="Search command palette"
          class="w-full border-none bg-transparent text-sm text-slate-100 placeholder:text-slate-500 focus:ring-0"
        />
        <kbd class="rounded border border-slate-700 px-1.5 py-0.5 font-mono text-[10px] text-slate-400">ESC</kbd>
      </div>
      <div class="max-h-80 overflow-y-auto py-1">
        {#if matches.length === 0}
          <div class="px-4 py-6 text-center text-xs text-slate-500">{t('palette.noMatches')}</div>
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
                <div class="flex items-center gap-1.5 font-medium">
                  <TerminalSwatch color={item.swatch} />
                  <span class="truncate">{item.title}</span>
                </div>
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
