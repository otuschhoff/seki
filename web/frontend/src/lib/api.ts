import type {
  AccessGroupInfo,
  AuditConfigEntry,
  AuditFileInfo,
  AuditStatus,
  AuditTerminalEntry,
  AuthProviders,
  BadgeDirectoryEntry,
  DBConfigResponse,
  DBHealthResponse,
  DoorInfo,
  Identity,
  Order,
  PingResponse,
  RecorderEntry,
  RecorderFileInfo,
  RecorderStatus,
  TerminalInfo,
  TerminalProbeResult,
  TerminalResetResponse
} from '../types';

export class ApiError extends Error {
  readonly status: number;
  constructor(status: number, message: string) {
    super(message);
    this.name = 'ApiError';
    this.status = status;
  }
}

let unauthorizedListener: (() => void) | null = null;
const inFlightGets = new Map<string, Promise<unknown>>();

export function setUnauthorizedListener(fn: (() => void) | null): void {
  unauthorizedListener = fn;
}

async function requestJSON<T>(method: string, path: string, body?: unknown): Promise<T> {
  const headers: Record<string, string> = { Accept: 'application/json' };
  if (method !== 'GET' && method !== 'HEAD') {
    headers['X-Seki-CSRF'] = '1';
  }
  let payload: string | undefined;
  if (body !== undefined) {
    headers['Content-Type'] = 'application/json';
    payload = JSON.stringify(body);
  }
  const res = await fetch(path, {
    method,
    headers,
    body: payload,
    credentials: 'same-origin'
  });

  const text = await res.text();
  if (!res.ok) {
    let msg = `${res.status} ${res.statusText}`;
    if (text) {
      try {
        const parsed = JSON.parse(text) as { error?: string };
        if (parsed.error) msg = parsed.error;
      } catch {
        msg = text.trim();
      }
    }
    if (res.status === 401 && path !== '/api/v1/me') {
      unauthorizedListener?.();
    }
    throw new ApiError(res.status, msg);
  }
  if (!text) return undefined as T;
  return JSON.parse(text) as T;
}

function getJSON<T>(path: string): Promise<T> {
  const existing = inFlightGets.get(path) as Promise<T> | undefined;
  if (existing) return existing;
  const p = requestJSON<T>('GET', path).finally(() => {
    inFlightGets.delete(path);
  });
  inFlightGets.set(path, p);
  return p;
}

export const api = {
  authProviders: () => getJSON<AuthProviders>('/auth/providers'),
  me: () => requestJSON<Identity>('GET', '/api/v1/me'),
  logout: () => requestJSON<{ status: string }>('POST', '/auth/logout'),
  ping: () => getJSON<PingResponse>('/api/v1/ping'),
  terminals: () => getJSON<{ terminals: TerminalInfo[] }>('/api/v1/terminals').then((r) => r.terminals ?? []),
  terminal: (id: string) => getJSON<TerminalInfo>(`/api/v1/terminals/${encodeURIComponent(id)}`),
  probeTerminals: (id?: string) => {
    const q = id ? `?id=${encodeURIComponent(id)}` : '';
    return requestJSON<{ results: TerminalProbeResult[] }>('POST', `/api/v1/terminals/probe${q}`).then((r) => r.results ?? []);
  },
  resetTerminal: (id: string) => requestJSON<TerminalResetResponse>('POST', `/api/v1/terminals/${encodeURIComponent(id)}/reset`),
  doors: () => getJSON<{ doors: DoorInfo[] }>('/api/v1/doors').then((r) => r.doors ?? []),
  groups: () => getJSON<{ groups: AccessGroupInfo[] }>('/api/v1/groups').then((r) => r.groups ?? []),
  badges: () => getJSON<{ badges: BadgeDirectoryEntry[] }>('/api/v1/badges').then((r) => r.badges ?? []),
  orders: () => getJSON<{ orders: Order[] }>('/api/v1/orders').then((r) => r.orders ?? []),
  dbConfig: () => getJSON<DBConfigResponse>('/api/v1/db/config'),
  dbHealth: () => getJSON<DBHealthResponse>('/api/v1/db/health'),
  triggerDBSync: () => requestJSON<{ status: string }>('POST', '/api/v1/db/sync'),
  recordingStatus: () => getJSON<RecorderStatus>('/api/v1/recording/status'),
  setRecordingConfig: (body: { enabled?: boolean; max_bytes?: number }) =>
    requestJSON<RecorderStatus>('POST', '/api/v1/recording/config', body),
  recordingFiles: () => getJSON<{ files: RecorderFileInfo[] }>('/api/v1/recording/files').then((r) => r.files ?? []),
  recordingEntries: (params: { file?: string; limit?: number; dir?: string }) => {
    const q = new URLSearchParams();
    if (params.file) q.set('file', params.file);
    if (params.limit) q.set('limit', String(params.limit));
    if (params.dir) q.set('dir', params.dir);
    const qs = q.toString();
    return getJSON<{ entries: RecorderEntry[] }>(`/api/v1/recording/entries${qs ? '?' + qs : ''}`).then((r) => r.entries ?? []);
  },
  auditStatus: () => getJSON<AuditStatus>('/api/v1/audit/status'),
  setAuditConfig: (body: { config_enabled?: boolean; terminal_enabled?: boolean; max_bytes?: number }) =>
    requestJSON<AuditStatus>('POST', '/api/v1/audit/config', body),
  auditFiles: (stream?: string) => {
    const qs = stream ? `?stream=${encodeURIComponent(stream)}` : '';
    return getJSON<{ files: AuditFileInfo[] }>(`/api/v1/audit/files${qs}`).then((r) => r.files ?? []);
  },
  auditConfigEntries: (params: { file?: string; limit?: number; terminal?: string; badge?: string; type?: string }) => {
    const q = new URLSearchParams();
    if (params.file) q.set('file', params.file);
    if (params.limit) q.set('limit', String(params.limit));
    if (params.terminal) q.set('terminal', params.terminal);
    if (params.badge) q.set('badge', params.badge);
    if (params.type) q.set('type', params.type);
    const qs = q.toString();
    return getJSON<{ entries: AuditConfigEntry[] }>(`/api/v1/audit/config-entries${qs ? '?' + qs : ''}`).then((r) => r.entries ?? []);
  },
  auditTerminalEntries: (params: { file?: string; limit?: number; terminal?: string; badge?: string; type?: string }) => {
    const q = new URLSearchParams();
    if (params.file) q.set('file', params.file);
    if (params.limit) q.set('limit', String(params.limit));
    if (params.terminal) q.set('terminal', params.terminal);
    if (params.badge) q.set('badge', params.badge);
    if (params.type) q.set('type', params.type);
    const qs = q.toString();
    return getJSON<{ entries: AuditTerminalEntry[] }>(`/api/v1/audit/terminal-entries${qs ? '?' + qs : ''}`).then((r) => r.entries ?? []);
  }
};
