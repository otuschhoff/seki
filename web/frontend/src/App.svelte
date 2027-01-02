<script lang="ts">
  import { AlertTriangle, ArrowLeft, ArrowRight, LogOut, ShieldCheck } from '@lucide/svelte';
  import { onDestroy, onMount } from 'svelte';
  import { ApiError, api, setUnauthorizedListener } from './lib/api';
  import { summarizeCompanies } from './lib/companies';
  import { triggerBlobDownload } from './lib/format';
  import { createNavHistory, pushNavHistory, stepNavHistory, type NavEntry } from './lib/history';
  import { t } from './lib/i18n.svelte';
  import { parseRoute, syncBrowserURL } from './lib/router';
  import { EventStreamClient } from './lib/sse';
  import AuditView from './lib/components/AuditView.svelte';
  import BadgesView from './lib/components/BadgesView.svelte';
  import CommandPalette from './lib/components/CommandPalette.svelte';
  import CompaniesView from './lib/components/CompaniesView.svelte';
  import DashboardView from './lib/components/DashboardView.svelte';
  import DatabaseView from './lib/components/DatabaseView.svelte';
  import DoorsView from './lib/components/DoorsView.svelte';
  import EventDrawer from './lib/components/EventDrawer.svelte';
  import GroupsView from './lib/components/GroupsView.svelte';
  import JobsView from './lib/components/JobsView.svelte';
  import LanguageSwitcher from './lib/components/LanguageSwitcher.svelte';
  import LoginView from './lib/components/LoginView.svelte';
  import OrdersView from './lib/components/OrdersView.svelte';
  import PendingView from './lib/components/PendingView.svelte';
  import RecorderView from './lib/components/RecorderView.svelte';
  import Sidebar from './lib/components/Sidebar.svelte';
  import StatusBadge from './lib/components/StatusBadge.svelte';
  import TerminalsView from './lib/components/TerminalsView.svelte';
  import UserTraceView from './lib/components/UserTraceView.svelte';
  import ConfirmModal from './lib/components/ConfirmModal.svelte';
  import type {
    AccessGroupInfo,
    AuthProviders,
    BadgeDirectoryEntry,
    DaemonEvent,
    DBConfigResponse,
    DBHealthResponse,
    DoorInfo,
    Identity,
    KeytabRotationSummary,
    NavSection,
    Order,
    PingResponse,
    ProbeOptions,
    TerminalInfo,
    TerminalMode,
    ToastMessage
  } from './types';

  const initialRoute: NavEntry =
    typeof window !== 'undefined'
      ? parseRoute(window.location.pathname, window.location.search)
      : {
          section: 'dashboard',
          selectedId: null,
          doorTerminalFilter: null,
          doorGroupFilter: null
        };

  let booting = $state(true);
  let identity = $state<Identity | null>(null);
  let providers = $state<AuthProviders | null>(null);
  let authError = $state<string | null>(null);

  let navHistory = $state(createNavHistory(initialRoute));
  const currentNav = $derived(navHistory.stack[navHistory.index]);
  const activeSection = $derived(currentNav.section);
  const selectedId = $derived(currentNav.selectedId);
  const doorTerminalFilter = $derived(currentNav.doorTerminalFilter);
  const doorGroupFilter = $derived(currentNav.doorGroupFilter);
  const canBack = $derived(navHistory.index > 0);
  const canForward = $derived(navHistory.index < navHistory.stack.length - 1);
  let paletteOpen = $state(false);
  let drawerOpen = $state(false);

  let ping = $state<PingResponse | null>(null);
  let terminals = $state<TerminalInfo[]>([]);
  let doors = $state<DoorInfo[]>([]);
  let groups = $state<AccessGroupInfo[]>([]);
  let badges = $state<BadgeDirectoryEntry[]>([]);
  let orders = $state<Order[]>([]);
  let dbConfig = $state<DBConfigResponse | null>(null);
  let dbHealth = $state<DBHealthResponse | null>(null);
  let keytabRotation = $state<KeytabRotationSummary | null>(null);

  let events = $state<DaemonEvent[]>([]);
  let streamState = $state<'connecting' | 'connected' | 'disconnected'>('disconnected');
  let streamPaused = $state(false);
  let busyProbe = $state(false);
  let busySync = $state(false);
  let busyBundle = $state(false);
  let busyKeytabRotate = $state(false);
  let pendingModeTarget = $state<TerminalMode | null>(null);
  let busyMode = $state(false);
  let toasts = $state<ToastMessage[]>([]);

  let nextToastId = 1;
  let sseClient: EventStreamClient | null = null;
  let pollTimer: ReturnType<typeof setInterval> | null = null;
  const toastTimers = new Set<ReturnType<typeof setTimeout>>();

  const isAdmin = $derived(identity?.role === 'admin');
  const isOperator = $derived(identity?.role === 'operator' || identity?.role === 'admin');
  const roleBadgeTone = $derived<'info' | 'ok' | 'muted'>(
    identity?.role === 'admin' ? 'info' : identity?.role === 'operator' ? 'ok' : 'muted'
  );
  const terminalMode = $derived<TerminalMode>(
    ping?.terminal_mode ?? (ping?.read_only ? 'read-only' : 'active')
  );
  const pendingChangesCount = $derived(ping?.pending_changes ?? 0);
  const onlineTerminals = $derived(terminals.filter((t) => t.online && !t.disabled).length);
  const companies = $derived(summarizeCompanies(badges, groups));

  function notify(tone: ToastMessage['tone'], text: string) {
    const id = nextToastId++;
    toasts = [...toasts.slice(-3), { id, tone, text }];
    const timer = setTimeout(() => {
      toastTimers.delete(timer);
      toasts = toasts.filter((t) => t.id !== id);
    }, 5000);
    toastTimers.add(timer);
  }

  function stopLive() {
    sseClient?.close();
    sseClient = null;
    if (pollTimer) {
      clearInterval(pollTimer);
      pollTimer = null;
    }
  }

  function startLive() {
    stopLive();
    sseClient = new EventStreamClient({
      onEvents: (evs) => (events = evs),
      onState: (st) => (streamState = st)
    });
    sseClient.start();
    pollTimer = setInterval(() => {
      void refreshCore();
    }, 15000);
  }

  async function refreshCore() {
    const [p, t, h] = await Promise.allSettled([api.ping(), api.terminals(), api.dbHealth()]);
    if (p.status === 'fulfilled') ping = p.value;
    if (t.status === 'fulfilled') terminals = t.value;
    if (h.status === 'fulfilled') dbHealth = h.value;
  }

  async function refreshAll() {
    const results = await Promise.allSettled([
      api.ping(),
      api.terminals(),
      api.doors(),
      api.groups(),
      api.badges(),
      api.orders(),
      api.dbConfig(),
      api.dbHealth(),
      api.keytabRotation()
    ]);
    if (results[0].status === 'fulfilled') ping = results[0].value;
    if (results[1].status === 'fulfilled') terminals = results[1].value;
    if (results[2].status === 'fulfilled') doors = results[2].value;
    if (results[3].status === 'fulfilled') groups = results[3].value;
    if (results[4].status === 'fulfilled') badges = results[4].value;
    if (results[5].status === 'fulfilled') orders = results[5].value;
    if (results[6].status === 'fulfilled') dbConfig = results[6].value;
    if (results[7].status === 'fulfilled') dbHealth = results[7].value;
    if (results[8].status === 'fulfilled') keytabRotation = results[8].value;
  }

  async function handleAuthenticated(id: Identity) {
    if (typeof window !== 'undefined') {
      const parsed = parseRoute(window.location.pathname, window.location.search);
      navHistory = pushNavHistory(navHistory, parsed);
      if (window.location.pathname === '/') {
        syncBrowserURL(parsed, true);
      }
    }
    identity = id;
    authError = null;
    await refreshAll();
    startLive();
  }

  async function bootstrap() {
    booting = true;
    try {
      providers = await api.authProviders().catch(() => null);
      identity = await api.me();
      authError = null;
      if (typeof window !== 'undefined' && window.location.pathname === '/') {
        syncBrowserURL(currentNav, true);
      }
      await refreshAll();
      startLive();
    } catch (err) {
      identity = null;
      stopLive();
      if (!(err instanceof ApiError && err.status === 401)) {
        authError = err instanceof Error ? err.message : 'Unable to reach sekiweb backend';
      }
    } finally {
      booting = false;
    }
  }

  async function handleLogout() {
    try {
      await api.logout();
    } finally {
      identity = null;
      stopLive();
    }
  }

  async function handleProbe(id?: string, opts?: ProbeOptions) {
    busyProbe = true;
    try {
      const results = await api.probeTerminals(id, opts);
      const okCount = results.filter((r) => r.reachable).length;
      const modeLabel =
        opts?.icmp && opts?.t8 === false
          ? 'ICMP ping'
          : opts?.t8 && opts?.icmp === false
            ? 'T8 probe'
            : 'Probe (ICMP + T8)';
      notify('ok', `${modeLabel} completed: ${okCount}/${results.length} reachable.`);
      await refreshCore();
      return results;
    } catch (err) {
      notify('error', err instanceof Error ? err.message : 'Probe failed');
      return [];
    } finally {
      busyProbe = false;
    }
  }

  async function handleResetTerminal(id: string) {
    try {
      const res = await api.resetTerminal(id);
      if (res.staged) {
        notify('warn', `Reset for terminal ${id} staged in Pending Changes for confirmation.`);
      } else {
        notify(res.reset_sent ? 'ok' : 'warn', res.reset_sent ? `Reset sent to terminal ${id}.` : `Daemon is in read-only mode; reset suppressed.`);
      }
      await refreshCore();
    } catch (err) {
      notify('error', err instanceof Error ? err.message : 'Terminal reset failed');
    }
  }

  async function applyModeChange(target: TerminalMode) {
    busyMode = true;
    try {
      const res = await api.setTerminalMode(target);
      if (ping) {
        ping = { ...ping, terminal_mode: res.terminal_mode, read_only: res.read_only, pending_changes: res.pending_changes };
      }
      notify('ok', `Terminal operating mode switched to ${res.terminal_mode}.`);
      pendingModeTarget = null;
      await refreshCore();
    } catch (err) {
      notify('error', err instanceof Error ? err.message : 'Failed to switch terminal mode');
    } finally {
      busyMode = false;
    }
  }

  function handleModeSelect(nextMode: TerminalMode) {
    if (nextMode === terminalMode) return;
    if (nextMode === 'active') {
      pendingModeTarget = 'active';
      return;
    }
    void applyModeChange(nextMode);
  }

  async function handleTriggerSync() {
    busySync = true;
    try {
      await api.triggerDBSync();
      notify('ok', 'Database sync triggered.');
      await refreshAll();
    } catch (err) {
      notify('error', err instanceof Error ? err.message : 'Database sync failed');
    } finally {
      busySync = false;
    }
  }

  async function handleDownloadBundle() {
    busyBundle = true;
    try {
      const { filename, blob } = await api.downloadBundle(true);
      triggerBlobDownload(filename, blob);
      notify('ok', `Downloaded redacted bundle ${filename}.`);
    } catch (err) {
      notify('error', err instanceof Error ? err.message : 'Failed to download diagnostic bundle');
    } finally {
      busyBundle = false;
    }
  }

  async function handleRotateKeytab() {
    busyKeytabRotate = true;
    try {
      const res = await api.rotateKeytab();
      keytabRotation = res.keytab_rotation;
      if (res.reload_warning) {
        notify('warn', `Keytab rotated (KVNO ${res.previous_kvno} -> ${res.new_kvno}), reload warning: ${res.reload_warning}`);
      } else {
        notify('ok', `Keytab rotated for ${res.principal}@${res.realm} (KVNO ${res.previous_kvno} -> ${res.new_kvno}).`);
      }
    } catch (err) {
      notify('error', err instanceof Error ? err.message : 'Keytab rotation failed');
    } finally {
      busyKeytabRotate = false;
    }
  }

  function pushNav(entry: NavEntry) {
    navHistory = pushNavHistory(navHistory, entry);
    syncBrowserURL(entry, false);
  }

  function updateSelectedId(id: string) {
    const stack = [...navHistory.stack];
    const updated = { ...currentNav, selectedId: id };
    stack[navHistory.index] = updated;
    navHistory = { stack, index: navHistory.index };
    syncBrowserURL(updated, true);
  }

  function navigate(section: NavSection, select?: string) {
    pushNav({
      section,
      selectedId: select ?? null,
      doorTerminalFilter: null,
      doorGroupFilter: null
    });
  }

  function openDoorsForTerminal(terminalLabel: string) {
    pushNav({
      section: 'doors',
      selectedId: null,
      doorTerminalFilter: terminalLabel,
      doorGroupFilter: null
    });
  }

  function openDoorsForGroup(groupId: string) {
    pushNav({
      section: 'doors',
      selectedId: null,
      doorTerminalFilter: null,
      doorGroupFilter: groupId
    });
  }

  function goBack() {
    navHistory = stepNavHistory(navHistory, -1);
    syncBrowserURL(navHistory.stack[navHistory.index], true);
  }

  function goForward() {
    navHistory = stepNavHistory(navHistory, 1);
    syncBrowserURL(navHistory.stack[navHistory.index], true);
  }

  function onPopState() {
    if (typeof window === 'undefined') return;
    const parsed = parseRoute(window.location.pathname, window.location.search);
    navHistory = pushNavHistory(navHistory, parsed);
  }

  function onWindowKeydown(e: KeyboardEvent) {
    if ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === 'k') {
      e.preventDefault();
      paletteOpen = !paletteOpen;
    } else if (e.altKey && e.key === 'ArrowLeft') {
      e.preventDefault();
      goBack();
    } else if (e.altKey && e.key === 'ArrowRight') {
      e.preventDefault();
      goForward();
    }
  }

  onMount(() => {
    setUnauthorizedListener(() => {
      identity = null;
      stopLive();
      authError = t('app.sessionExpired');
    });
    window.addEventListener('popstate', onPopState);
    window.addEventListener('keydown', onWindowKeydown);
    void bootstrap();
  });

  onDestroy(() => {
    setUnauthorizedListener(null);
    window.removeEventListener('popstate', onPopState);
    window.removeEventListener('keydown', onWindowKeydown);
    for (const timer of toastTimers) clearTimeout(timer);
    toastTimers.clear();
    stopLive();
  });
</script>

{#if booting}
  <div class="flex h-screen w-screen items-center justify-center bg-slate-950 text-xs text-slate-400">
    {t('app.connecting')}
  </div>
{:else if !identity}
  <LoginView {providers} error={authError} onAuthenticated={(id) => void handleAuthenticated(id)} />
{:else}
  <div class="flex h-screen w-screen overflow-hidden bg-slate-950 text-slate-100">
    <Sidebar
      active={activeSection}
      onNavigate={(sec) => navigate(sec)}
      onOpenPalette={() => (paletteOpen = true)}
      version={ping?.version}
      counts={{
        terminals: terminals.length,
        terminalsOnline: onlineTerminals,
        doors: doors.length,
        groups: groups.length,
        companies: companies.length,
        badges: badges.length,
        pending: pendingChangesCount,
        orders: orders.length
      }}
    />

    <div class="flex min-w-0 flex-1 flex-col overflow-hidden">
      {#if terminalMode === 'read-only'}
        <div
          role="status"
          class="flex items-center justify-center gap-2 border-b border-amber-500/30 bg-amber-500/10 px-3 py-1.5 text-xs font-medium text-amber-300"
        >
          <AlertTriangle class="h-3.5 w-3.5" />
          {t('app.readOnlyBanner')}
        </div>
      {:else if terminalMode === 'manual-confirm'}
        <div
          role="status"
          class="flex items-center justify-center gap-2 border-b border-sky-500/30 bg-sky-500/10 px-3 py-1.5 text-xs font-medium text-sky-300"
        >
          <AlertTriangle class="h-3.5 w-3.5" />
          {t('app.manualConfirmBanner', { count: pendingChangesCount })}
          {#if pendingChangesCount > 0}
            <button
              type="button"
              onclick={() => navigate('pending')}
              class="rounded border border-sky-400/40 bg-sky-500/20 px-2 py-0.5 text-[11px] font-semibold text-sky-200 hover:bg-sky-500/30"
            >
              {t('app.reviewQueue')}
            </button>
          {/if}
        </div>
      {/if}

      <header class="flex h-11 shrink-0 items-center justify-between border-b border-slate-800 bg-slate-900/70 px-4 text-xs">
        <div class="flex items-center gap-2.5 text-slate-400">
          <div class="inline-flex items-center gap-0.5 rounded border border-slate-800 bg-slate-950/60 p-0.5">
            <button
              type="button"
              onclick={goBack}
              disabled={!canBack}
              title={t('app.back')}
              aria-label={t('app.back')}
              class="rounded p-1 text-slate-300 hover:bg-slate-800 hover:text-white disabled:opacity-30"
            >
              <ArrowLeft class="h-3.5 w-3.5" />
            </button>
            <button
              type="button"
              onclick={goForward}
              disabled={!canForward}
              title={t('app.forward')}
              aria-label={t('app.forward')}
              class="rounded p-1 text-slate-300 hover:bg-slate-800 hover:text-white disabled:opacity-30"
            >
              <ArrowRight class="h-3.5 w-3.5" />
            </button>
          </div>
          <span class="font-mono text-slate-200">{ping?.client_name || 'sekid'}</span>
          <StatusBadge
            tone={streamState === 'connected' ? 'ok' : streamState === 'connecting' ? 'warn' : 'error'}
            label={streamState === 'connected' ? t('app.running') : streamState}
            dot
          />
          {#if isAdmin}
            <select
              value={terminalMode}
              disabled={busyMode}
              onchange={(e) => handleModeSelect((e.currentTarget as HTMLSelectElement).value as TerminalMode)}
              aria-label="Terminal operating mode"
              title="Switch outbound terminal operating mode at runtime"
              class="rounded border border-slate-700 bg-slate-950 px-2 py-0.5 font-mono text-[11px] text-slate-200"
            >
              <option value="read-only">{t('app.mode.readOnly')}</option>
              <option value="manual-confirm">{t('app.mode.manualConfirm')}</option>
              <option value="active">{t('app.mode.active')}</option>
            </select>
          {:else}
            <StatusBadge
              tone={terminalMode === 'active' ? 'ok' : terminalMode === 'manual-confirm' ? 'info' : 'warn'}
              label={`mode: ${terminalMode}`}
            />
          {/if}
        </div>
        <div class="flex items-center gap-3">
          <LanguageSwitcher />
          <div class="flex items-center gap-2">
            <ShieldCheck class="h-3.5 w-3.5 text-sky-400" />
            <span class="text-slate-200">{identity.display_name || identity.username}</span>
            <StatusBadge tone={roleBadgeTone} label={identity.role} />
          </div>
          <button
            type="button"
            onclick={handleLogout}
            class="inline-flex items-center gap-1 rounded border border-slate-700 bg-slate-800 px-2 py-1 text-[11px] text-slate-300 hover:bg-slate-700 hover:text-white"
          >
            <LogOut class="h-3 w-3" /> {t('app.signOut')}
          </button>
        </div>
      </header>

      <main class="flex min-h-0 flex-1 flex-col overflow-hidden">
        {#if activeSection === 'dashboard'}
          <DashboardView
            {ping}
            {terminals}
            {dbHealth}
            {orders}
            {events}
            {keytabRotation}
            {isAdmin}
            {isOperator}
            {busyProbe}
            {busySync}
            {busyBundle}
            {busyKeytabRotate}
            onProbeAll={() => void handleProbe()}
            onTriggerSync={() => void handleTriggerSync()}
            onDownloadBundle={() => void handleDownloadBundle()}
            onRotateKeytab={() => void handleRotateKeytab()}
            onRefresh={() => void refreshAll()}
          />
        {:else if activeSection === 'user-trace'}
          <UserTraceView
            {badges}
            {groups}
            {doors}
            {terminals}
            onOpenCompany={(companyId) => navigate('companies', companyId)}
            onOpenBadge={(badgeId) => navigate('badges', badgeId)}
            onOpenGroup={(groupId) => navigate('groups', groupId)}
            onOpenDoor={(doorId) => navigate('doors', doorId)}
            onOpenTerminal={(termId) => navigate('terminals', termId)}
          />
        {:else if activeSection === 'terminals'}
          <TerminalsView
            {terminals}
            {doors}
            {selectedId}
            {isAdmin}
            {isOperator}
            onSelect={updateSelectedId}
            onOpenDoor={(doorId) => navigate('doors', doorId)}
            onOpenDoorsForTerminal={openDoorsForTerminal}
            onProbe={handleProbe}
            onReset={handleResetTerminal}
            onRefresh={() => void refreshCore()}
            onNotify={notify}
          />
        {:else if activeSection === 'doors'}
          <DoorsView
            {doors}
            {terminals}
            {groups}
            {selectedId}
            initialTerminalFilter={doorTerminalFilter}
            initialGroupFilter={doorGroupFilter}
            {isAdmin}
            onSelect={updateSelectedId}
            onOpenTerminal={(termId) => navigate('terminals', termId)}
            onOpenGroup={(groupId) => navigate('groups', groupId)}
            onRefresh={() => void api.doors().then((d) => (doors = d))}
            onNotify={notify}
          />
        {:else if activeSection === 'groups'}
          <GroupsView
            {groups}
            {doors}
            {selectedId}
            {isAdmin}
            onSelect={updateSelectedId}
            onOpenDoor={(doorId) => navigate('doors', doorId)}
            onOpenDoorsForGroup={openDoorsForGroup}
            onOpenCompany={(companyId) => navigate('companies', companyId)}
            onOpenBadge={(badgeId) => navigate('badges', badgeId)}
            onRefresh={() => void api.groups().then((g) => (groups = g))}
            onNotify={notify}
          />
        {:else if activeSection === 'companies'}
          <CompaniesView
            {companies}
            {groups}
            {doors}
            {selectedId}
            onSelect={updateSelectedId}
            onOpenGroup={(groupId) => navigate('groups', groupId)}
            onOpenBadge={(badgeId) => navigate('badges', badgeId)}
            onRefresh={() => void api.badges().then((b) => (badges = b))}
          />
        {:else if activeSection === 'badges'}
          <BadgesView
            {badges}
            {groups}
            {doors}
            {selectedId}
            onSelect={updateSelectedId}
            onOpenCompany={(companyId) => navigate('companies', companyId)}
            onOpenGroup={(groupId) => navigate('groups', groupId)}
            onRefresh={() => void api.badges().then((b) => (badges = b))}
          />
        {:else if activeSection === 'pending'}
          <PendingView
            {isAdmin}
            {isOperator}
            {terminalMode}
            {terminals}
            {selectedId}
            onSelect={updateSelectedId}
            onOpenTerminal={(termId) => navigate('terminals', termId)}
            onChanged={() => void refreshCore()}
            onNotify={notify}
          />
        {:else if activeSection === 'jobs'}
          <JobsView {isAdmin} {isOperator} onNotify={notify} />
        {:else if activeSection === 'orders'}
          <OrdersView
            {orders}
            onRefresh={() => void api.orders().then((o) => (orders = o))}
          />
        {:else if activeSection === 'database'}
          <DatabaseView
            config={dbConfig}
            health={dbHealth}
            {isAdmin}
            {isOperator}
            onTriggerSync={handleTriggerSync}
            onRefresh={() => void refreshAll()}
          />
        {:else if activeSection === 'audit'}
          <AuditView
            {isAdmin}
            {terminals}
            {doors}
            {groups}
            {badges}
            onOpenTerminal={(termId) => navigate('terminals', termId)}
            onOpenDoor={(doorId) => navigate('doors', doorId)}
            onOpenBadge={(badgeId) => navigate('badges', badgeId)}
            onNotify={notify}
          />
        {:else if activeSection === 'recorder'}
          <RecorderView {isAdmin} onNotify={notify} />
        {/if}
      </main>

      <EventDrawer
        open={drawerOpen}
        onToggle={() => (drawerOpen = !drawerOpen)}
        {events}
        connectionState={streamState}
        paused={streamPaused}
        onTogglePause={() => {
          streamPaused = !streamPaused;
          sseClient?.setPaused(streamPaused);
        }}
        onClear={() => sseClient?.clear()}
      />
    </div>

    <CommandPalette
      open={paletteOpen}
      onClose={() => (paletteOpen = false)}
      onNavigate={navigate}
      onProbeAll={() => void handleProbe()}
      onToggleDrawer={() => (drawerOpen = !drawerOpen)}
      {terminals}
      {doors}
      {groups}
      {companies}
      {badges}
    />

    <ConfirmModal
      open={pendingModeTarget !== null}
      title={t('app.mode.switchTitle')}
      message={t('app.mode.switchMessage')}
      confirmLabel={t('app.mode.switchConfirm')}
      requireText="ACTIVE"
      busy={busyMode}
      onConfirm={() => {
        if (pendingModeTarget) return applyModeChange(pendingModeTarget);
      }}
      onCancel={() => (pendingModeTarget = null)}
    />

    {#if toasts.length > 0}
      <div class="fixed bottom-12 right-4 z-50 flex flex-col gap-2" aria-live="polite">
        {#each toasts as toast (toast.id)}
          <div
            class={`rounded-lg border px-3 py-2 text-xs shadow-lg ${
              toast.tone === 'error'
                ? 'border-rose-500/40 bg-rose-950/95 text-rose-200'
                : toast.tone === 'warn'
                  ? 'border-amber-500/40 bg-amber-950/95 text-amber-200'
                  : 'border-emerald-500/40 bg-emerald-950/95 text-emerald-200'
            }`}
          >
            {toast.text}
          </div>
        {/each}
      </div>
    {/if}
  </div>
{/if}
