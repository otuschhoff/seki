import type {
  AccessGroupConfigInput,
  AccessGroupInfo,
  AccessRuleConfigInput,
  AuditBridgeEntry,
  AuditConfigEntry,
  AuditFileInfo,
  AuditSQLEntry,
  AuditStatus,
  AuditTerminalEntry,
  AuthProviders,
  BadgeDirectoryEntry,
  DBConfigResponse,
  DBHealthResponse,
  DoorConfigInput,
  DoorInfo,
  Identity,
  JobConfigUpdate,
  JobRun,
  JobStatus,
  KeytabRotateResponse,
  KeytabRotationSummary,
  Order,
  PendingChange,
  PingResponse,
  ProbeOptions,
  RecorderEntry,
  RecorderFileInfo,
  RecorderStatus,
  ReloadResponse,
  TableExportFormat,
  TerminalConfigInput,
  TerminalInfo,
  TerminalMode,
  TerminalModeResponse,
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

async function parseApiError(res: Response, suppressUnauthorized = false): Promise<ApiError> {
  let msg = `${res.status} ${res.statusText}`;
  const text = await res.text();
  if (text) {
    try {
      const parsed = JSON.parse(text) as { error?: string };
      if (parsed.error) msg = parsed.error;
    } catch {
      msg = text.trim();
    }
  }
  if (res.status === 401 && !suppressUnauthorized) {
    unauthorizedListener?.();
  }
  return new ApiError(res.status, msg);
}

function extractDownloadFilename(res: Response, fallback: string): string {
  const cd = res.headers.get('Content-Disposition') ?? '';
  const match = /filename="([^"]+)"/.exec(cd);
  return match?.[1] ?? fallback;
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

  if (!res.ok) {
    throw await parseApiError(res, path === '/api/v1/me');
  }
  const text = await res.text();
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
  keytabRotation: () => getJSON<KeytabRotationSummary>('/api/v1/auth/keytab-rotation'),
  rotateKeytab: () => requestJSON<KeytabRotateResponse>('POST', '/api/v1/auth/keytab-rotation/rotate'),
  logout: () => requestJSON<{ status: string }>('POST', '/auth/logout'),
  ping: () => getJSON<PingResponse>('/api/v1/ping'),
  terminalMode: () => getJSON<TerminalModeResponse>('/api/v1/mode'),
  setTerminalMode: (terminal_mode: TerminalMode) =>
    requestJSON<TerminalModeResponse>('POST', '/api/v1/mode', { terminal_mode }),
  pendingChanges: (status?: string) => {
    const qs = status ? `?status=${encodeURIComponent(status)}` : '';
    return getJSON<{ changes: PendingChange[] }>(`/api/v1/pending${qs}`).then((r) => r.changes ?? []);
  },
  pendingChange: (id: string) => getJSON<PendingChange>(`/api/v1/pending/${encodeURIComponent(id)}`),
  approvePendingChange: (id: string, note = '') =>
    requestJSON<PendingChange>('POST', `/api/v1/pending/${encodeURIComponent(id)}/approve`, { note }),
  rejectPendingChange: (id: string, note = '') =>
    requestJSON<PendingChange>('POST', `/api/v1/pending/${encodeURIComponent(id)}/reject`, { note }),
  acceptPendingBaseline: (id: string, note = '') =>
    requestJSON<PendingChange>('POST', `/api/v1/pending/${encodeURIComponent(id)}/baseline`, { note }),
  terminals: () => getJSON<{ terminals: TerminalInfo[] }>('/api/v1/terminals').then((r) => r.terminals ?? []),
  terminal: (id: string) => getJSON<TerminalInfo>(`/api/v1/terminals/${encodeURIComponent(id)}`),
  probeTerminals: (id?: string, opts?: ProbeOptions) => {
    const q = new URLSearchParams();
    if (id) q.set('id', id);
    if (opts?.icmp !== undefined) q.set('icmp', String(opts.icmp));
    if (opts?.t8 !== undefined) q.set('t8', String(opts.t8));
    const qs = q.toString();
    return requestJSON<{ results: TerminalProbeResult[] }>('POST', `/api/v1/terminals/probe${qs ? '?' + qs : ''}`).then(
      (r) => r.results ?? []
    );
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
  setAuditConfig: (body: {
    config_enabled?: boolean;
    terminal_enabled?: boolean;
    sql_enabled?: boolean;
    bridge_enabled?: boolean;
    max_bytes?: number;
  }) => requestJSON<AuditStatus>('POST', '/api/v1/audit/config', body),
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
  },
  auditSQLEntries: (params: { file?: string; limit?: number; op?: string; errors_only?: boolean }) => {
    const q = new URLSearchParams();
    if (params.file) q.set('file', params.file);
    if (params.limit) q.set('limit', String(params.limit));
    if (params.op) q.set('op', params.op);
    if (params.errors_only) q.set('errors_only', 'true');
    const qs = q.toString();
    return getJSON<{ entries: AuditSQLEntry[] }>(`/api/v1/audit/sql-entries${qs ? '?' + qs : ''}`).then((r) => r.entries ?? []);
  },
  auditBridgeEntries: (params: { file?: string; limit?: number; channel?: string; errors_only?: boolean }) => {
    const q = new URLSearchParams();
    if (params.file) q.set('file', params.file);
    if (params.limit) q.set('limit', String(params.limit));
    if (params.channel) q.set('channel', params.channel);
    if (params.errors_only) q.set('errors_only', 'true');
    const qs = q.toString();
    return getJSON<{ entries: AuditBridgeEntry[] }>(`/api/v1/audit/bridge-entries${qs ? '?' + qs : ''}`).then((r) => r.entries ?? []);
  },
  jobs: () => getJSON<{ jobs: JobStatus[] }>('/api/v1/jobs').then((r) => r.jobs ?? []),
  jobRuns: (id: string, limit = 25) =>
    getJSON<{ runs: JobRun[] }>(`/api/v1/jobs/${encodeURIComponent(id)}/runs?limit=${encodeURIComponent(String(limit))}`).then(
      (r) => r.runs ?? []
    ),
  setJobConfig: (id: string, body: JobConfigUpdate) =>
    requestJSON<JobStatus>('POST', `/api/v1/jobs/${encodeURIComponent(id)}/config`, body),
  triggerJob: (id: string, dryRun?: boolean) =>
    requestJSON<JobRun>('POST', `/api/v1/jobs/${encodeURIComponent(id)}/trigger`, dryRun === undefined ? {} : { dry_run: dryRun }),
  createTerminal: (body: TerminalConfigInput) => requestJSON<ReloadResponse>('POST', '/api/v1/config/terminals', body),
  updateTerminal: (id: string, body: TerminalConfigInput) =>
    requestJSON<ReloadResponse>('PUT', `/api/v1/config/terminals/${encodeURIComponent(id)}`, body),
  deleteTerminal: (id: string) => requestJSON<ReloadResponse>('DELETE', `/api/v1/config/terminals/${encodeURIComponent(id)}`),
  createDoor: (body: DoorConfigInput) => requestJSON<ReloadResponse>('POST', '/api/v1/config/doors', body),
  updateDoor: (id: string, body: DoorConfigInput) =>
    requestJSON<ReloadResponse>('PUT', `/api/v1/config/doors/${encodeURIComponent(id)}`, body),
  deleteDoor: (id: string) => requestJSON<ReloadResponse>('DELETE', `/api/v1/config/doors/${encodeURIComponent(id)}`),
  createGroup: (body: AccessGroupConfigInput) => requestJSON<ReloadResponse>('POST', '/api/v1/config/groups', body),
  updateGroup: (id: number, body: AccessGroupConfigInput) =>
    requestJSON<ReloadResponse>('PUT', `/api/v1/config/groups/${encodeURIComponent(String(id))}`, body),
  deleteGroup: (id: number) => requestJSON<ReloadResponse>('DELETE', `/api/v1/config/groups/${encodeURIComponent(String(id))}`),
  createRule: (body: AccessRuleConfigInput) => requestJSON<ReloadResponse>('POST', '/api/v1/config/rules', body),
  updateRule: (id: string, body: AccessRuleConfigInput) =>
    requestJSON<ReloadResponse>('PUT', `/api/v1/config/rules/${encodeURIComponent(id)}`, body),
  deleteRule: (id: string) => requestJSON<ReloadResponse>('DELETE', `/api/v1/config/rules/${encodeURIComponent(id)}`),
  downloadBundle: async (redactPII = true): Promise<{ filename: string; blob: Blob }> => {
    const res = await fetch(`/api/v1/debug/bundle?redact_pii=${redactPII ? 'true' : 'false'}`, {
      method: 'POST',
      headers: { 'X-Seki-CSRF': '1' },
      credentials: 'same-origin'
    });
    if (!res.ok) {
      throw await parseApiError(res);
    }
    return { filename: extractDownloadFilename(res, 'seki-bundle.tar.gz'), blob: await res.blob() };
  },
  exportTable: async (req: {
    format: TableExportFormat;
    filename: string;
    title: string;
    headers: string[];
    rows: unknown[][];
  }): Promise<{ filename: string; blob: Blob }> => {
    const res = await fetch('/api/v1/export', {
      method: 'POST',
      headers: {
        'Content-Type': 'application/json',
        'X-Seki-CSRF': '1'
      },
      body: JSON.stringify(req),
      credentials: 'same-origin'
    });
    if (!res.ok) {
      throw await parseApiError(res);
    }
    return { filename: extractDownloadFilename(res, `${req.filename}.${req.format}`), blob: await res.blob() };
  }
};
