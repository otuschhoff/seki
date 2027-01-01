import type { NavSection } from '../types';
import type { NavEntry } from './history';

const VALID_SECTIONS = new Set<NavSection>([
  'dashboard',
  'user-trace',
  'terminals',
  'doors',
  'groups',
  'companies',
  'badges',
  'pending',
  'jobs',
  'orders',
  'database',
  'audit',
  'recorder'
]);

const DEFAULT_ENTRY: NavEntry = {
  section: 'dashboard',
  selectedId: null,
  doorTerminalFilter: null,
  doorGroupFilter: null
};

export function parseRoute(pathname: string, search = ''): NavEntry {
  const segments = pathname
    .split('/')
    .map((s) => s.trim())
    .filter(Boolean);
  if (segments.length === 0) {
    return { ...DEFAULT_ENTRY };
  }
  const first = segments[0].toLowerCase() as NavSection;
  if (!VALID_SECTIONS.has(first)) {
    return { ...DEFAULT_ENTRY };
  }
  let selectedId: string | null = null;
  if (segments.length >= 2) {
    try {
      const decoded = decodeURIComponent(segments[1]).trim();
      if (decoded) selectedId = decoded;
    } catch {
      selectedId = segments[1];
    }
  }
  let doorTerminalFilter: string | null = null;
  let doorGroupFilter: string | null = null;
  if (first === 'doors' && search) {
    const qs = new URLSearchParams(search);
    const term = qs.get('terminal')?.trim();
    const grp = qs.get('group')?.trim();
    if (term) doorTerminalFilter = term;
    if (grp) doorGroupFilter = grp;
  }
  return {
    section: first,
    selectedId,
    doorTerminalFilter,
    doorGroupFilter
  };
}

export function formatRoute(entry: NavEntry): string {
  const base = `/${entry.section}`;
  const id = entry.selectedId?.trim();
  const path = id ? `${base}/${encodeURIComponent(id)}` : base;
  if (entry.section === 'doors') {
    const qs = new URLSearchParams();
    if (entry.doorTerminalFilter?.trim()) {
      qs.set('terminal', entry.doorTerminalFilter.trim());
    }
    if (entry.doorGroupFilter?.trim()) {
      qs.set('group', entry.doorGroupFilter.trim());
    }
    const query = qs.toString();
    if (query) {
      return `${path}?${query}`;
    }
  }
  return path;
}

export function syncBrowserURL(entry: NavEntry, replace = false): void {
  if (typeof window === 'undefined' || !window.history) return;
  const next = formatRoute(entry);
  const current = window.location.pathname + window.location.search;
  if (current === next) return;
  // Pass a plain object literal: Svelte 5 $state proxies fail History's
  // structured clone algorithm with DataCloneError ("The object could not be cloned.").
  const state: NavEntry = {
    section: entry.section,
    selectedId: entry.selectedId ?? null,
    doorTerminalFilter: entry.doorTerminalFilter ?? null,
    doorGroupFilter: entry.doorGroupFilter ?? null
  };
  if (replace) {
    window.history.replaceState(state, '', next);
  } else {
    window.history.pushState(state, '', next);
  }
}

export function buildOIDCLoginHref(loc?: Pick<Location, 'pathname' | 'search'>): string {
  const target = loc ?? (typeof window !== 'undefined' ? window.location : undefined);
  if (!target) return '/auth/login';
  const pathname = target.pathname || '/';
  const search = target.search || '';
  const path = `${pathname}${search}`;
  const lowPath = pathname.toLowerCase();
  if (!path || path === '/' || lowPath === '/auth' || lowPath.startsWith('/auth/')) {
    return '/auth/login';
  }
  return `/auth/login?next=${encodeURIComponent(path)}`;
}
