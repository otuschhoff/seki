export type NavSection =
  | 'dashboard'
  | 'user-trace'
  | 'terminals'
  | 'doors'
  | 'groups'
  | 'companies'
  | 'badges'
  | 'pending'
  | 'jobs'
  | 'orders'
  | 'database'
  | 'audit'
  | 'recorder';

export type TerminalMode = 'active' | 'manual-confirm' | 'read-only';

export type UserRole = 'none' | 'viewer' | 'operator' | 'admin';

export interface Identity {
  subject: string;
  username: string;
  display_name?: string;
  email?: string;
  role: UserRole;
  provider: string;
  issued_at: string;
  expires_at: string;
}

export interface AuthProviders {
  mode: string;
  oidc: boolean;
  spnego: boolean;
}

export interface KeytabRotationSummary {
  enabled: boolean;
  configured: boolean;
  background?: boolean;
  principal?: string;
  realm?: string;
  current_kvno?: number;
  interval?: string;
  key_timestamp?: string;
  next_rotation_at?: string;
  last_rotated_at?: string;
  last_attempt_at?: string;
  last_error?: string;
  additional_spns?: string[];
}

export interface KeytabRotateResponse {
  rotated: boolean;
  principal: string;
  realm: string;
  previous_kvno: number;
  new_kvno: number;
  rotated_at: string;
  kpasswd_server?: string;
  reload_warning?: string;
  keytab_rotation: KeytabRotationSummary;
}

export interface PingResponse {
  status: string;
  version: string;
  pid: number;
  os: string;
  arch: string;
  started_at: string;
  uptime_seconds: number;
  client_name: string;
  stream_name: string;
  terminal_mode?: TerminalMode;
  read_only: boolean;
  pending_changes?: number;
  dropped_packets: number;
}

export interface TerminalModeResponse {
  terminal_mode: TerminalMode;
  read_only: boolean;
  pending_changes: number;
}

export interface PendingBatch {
  address: string;
  terminal_id?: string;
  terminal_name?: string;
  records: string[];
}

export type PendingStatus = 'pending' | 'applying' | 'applied' | 'rejected' | 'baselined' | 'failed';

export interface PendingDiff {
  category?: string;
  added?: number;
  modified?: number;
  revoked?: number;
  balance_only?: number;
  unchanged?: number;
  dropped_unconfigured?: number;
  initial_baseline?: boolean;
  delta_only?: boolean;
  details?: string;
}

export interface PendingChange {
  id: string;
  created_at: string;
  source: string;
  kind: string;
  summary: string;
  record_count: number;
  wave_count?: number;
  diff?: PendingDiff;
  batches?: PendingBatch[];
  status: PendingStatus;
  decided_at?: string;
  decided_by?: string;
  decision_note?: string;
  error?: string;
}

export interface TerminalInfo {
  name: string;
  terminal_id: string;
  address: string;
  ip: string;
  port: number;
  gid: number;
  did: number;
  device_range_start: number;
  device_range_end: number;
  model: string;
  program_number?: string;
  dst_extended: boolean;
  dst_extended_override?: boolean;
  color?: string;
  bps: number;
  mode: number;
  type: number;
  flags: number;
  encoding: string;
  disabled: boolean;
  configured: boolean;
  online: boolean;
  last_seen?: string;
  last_recv_seq: number;
  last_sent_seq: number;
  packets_in: number;
  packets_out: number;
  retransmits: number;
  bookings_total: number;
  nacks?: number;
  config_requests?: number;
  consecutive_timeouts?: number;
  last_ack_rtt_ms?: number;
}

export interface TerminalProbeResult {
  terminal_id: string;
  address: string;
  name: string;
  ip: string;
  disabled: boolean;
  read_only: boolean;
  reachable: boolean;
  online: boolean;
  ack_status?: number;
  latency_ms: number;
  icmp_reachable?: boolean;
  icmp_latency_ms?: number;
  icmp_error?: string;
  program_number?: string;
  last_seen?: string;
  error?: string;
}

export interface ProbeOptions {
  icmp?: boolean;
  t8?: boolean;
}

export interface TerminalResetResponse {
  terminal_id: string;
  address: string;
  name: string;
  ip: string;
  read_only: boolean;
  reset_sent: boolean;
  staged?: boolean;
}

export interface DoorInfo {
  index: number;
  door_id: string;
  address: string;
  gid: number;
  did: number;
  name?: string;
  type?: string;
  active: boolean;
  access_enabled: boolean;
  controller_id?: string;
  controller_addr?: string;
  controller_name?: string;
  controller_ip?: string;
  controller_model?: string;
  source: string;
}

export interface AccessGroupDoorRule {
  rule_id?: string;
  door_id?: string;
  address?: string;
  terminal_idx: number;
  door_name?: string;
  controller_id?: string;
  controller_name?: string;
  wildcard?: boolean;
  from_hhmm: string;
  to_hhmm: string;
  day_mask: string;
  days: string;
  sub_reader?: string;
  valid_from?: string;
  source?: string;
  disabled?: boolean;
}

export interface BadgeDirectoryEntry {
  company_id: number;
  company_name?: string;
  employee_no: number;
  badge_id: string;
  display_name: string;
  first_name?: string;
  login_name?: string;
  ad_username?: string;
  email?: string;
  access_group_id?: number;
  access_group?: string;
  access_group_name?: string;
  terminal_group_id?: number;
  active: boolean;
  has_tariff?: boolean;
}

export interface AccessGroupInfo {
  id: number;
  code?: string;
  name: string;
  state: string;
  active: boolean;
  deleted: boolean;
  users_total: number;
  active_badges: number;
  door_count: number;
  all_doors?: boolean;
  rule_count: number;
  schedule?: string;
  valid_from?: string;
  doors?: AccessGroupDoorRule[];
  members?: BadgeDirectoryEntry[];
}

export interface CompanyGroupSummary {
  id: number;
  name: string;
  members: number;
}

export interface CompanySummary {
  id: number;
  name: string;
  badges_total: number;
  active_badges: number;
  ad_matched: number;
  groups: CompanyGroupSummary[];
  members: BadgeDirectoryEntry[];
}

export interface Order {
  id: string;
  client: string;
  stream: string;
  order_type: string;
  subcommand?: string;
  file: string;
  gid: number;
  did: number;
  state: string;
  records_sent: number;
  records_total: number;
  error_message?: string;
  created_at: string;
  started_at?: string;
  finished_at?: string;
}

export interface DBConfigResponse {
  configured: boolean;
  mode?: string;
  driver?: string;
  server?: string;
  port?: string;
  database?: string;
  username?: string;
  encrypt?: string;
  redacted_dsn?: string;
  timezone?: string;
  sync_times?: string[];
  staging_dir?: string;
  audit_dir?: string;
  buffer_file?: string;
  write_audit_log: boolean;
  send_date_time: boolean;
  send_dst: boolean;
}

export interface DBHealthResponse {
  configured: boolean;
  reachable: boolean;
  latency_ms: number;
  checked_at: string;
  error?: string;
  buffered_pending: number;
  replayed_total: number;
  buffer_file?: string;
  buffer_last_error?: string;
  last_replay_at?: string;
  bookings_received: number;
  bookings_stored: number;
  syncs_completed: number;
  syncs_failed: number;
}

export interface DaemonEvent {
  seq: number;
  timestamp: string;
  level: string;
  component?: string;
  message: string;
  attrs?: Record<string, unknown>;
}

export interface RecorderStatus {
  enabled: boolean;
  dir: string;
  max_bytes: number;
  segment_bytes: number;
  current_bytes: number;
  file_count: number;
  entries_recorded: number;
  retired_files: number;
}

export interface RecorderFileInfo {
  name: string;
  size_bytes: number;
  modified_at: string;
}

export interface RecorderEntry {
  ts_utc: string;
  dir: string;
  peer: string;
  block_type: number;
  seq: number;
  len: number;
  raw_hex: string;
}

export interface AuditStatus {
  config_enabled: boolean;
  terminal_enabled: boolean;
  sql_enabled?: boolean;
  bridge_enabled?: boolean;
  dir: string;
  max_bytes: number;
  current_bytes: number;
  config_files: number;
  terminal_files: number;
  sql_files?: number;
  bridge_files?: number;
  config_entries: number;
  terminal_entries: number;
  sql_entries?: number;
  bridge_entries?: number;
  retired_files: number;
}

export interface AuditFileInfo {
  stream: string;
  name: string;
  size_bytes: number;
  modified_at: string;
}

export interface AuditConfigEntry {
  ts_utc: string;
  terminal_id: string;
  terminal_name?: string;
  address: string;
  badge?: string;
  actor?: string;
  change_type: string;
  details?: string;
  ack_status: string;
  error?: string;
}

export interface AuditTerminalEntry {
  ts_utc: string;
  terminal_id: string;
  terminal_ip?: string;
  address: string;
  badge?: string;
  event_type: string;
  code?: string;
  seq: number;
  raw?: string;
}

export interface AuditSQLEntry {
  ts_utc: string;
  op: string;
  query: string;
  duration_ms: number;
  rows: number;
  error?: string;
}

export interface AuditBridgeEntry {
  ts_utc: string;
  channel: string;
  dir: string;
  peer?: string;
  command: string;
  status: string;
  duration_ms?: number;
  file?: string;
  records?: number;
  payload?: string;
  error?: string;
}

export interface JobStatus {
  id: string;
  name: string;
  description: string;
  enabled: boolean;
  dry_run: boolean;
  running: boolean;
  interval?: string;
  daily_times?: string[];
  window_start?: string;
  window_end?: string;
  weekdays?: string[];
  log_level?: string;
  schedule_desc: string;
  last_run_utc?: string;
  last_duration_ms: number;
  last_status: string;
  last_summary?: string;
  last_error?: string;
  runs_total: number;
  runs_failed: number;
  items_total: number;
}

export interface JobRun {
  run_id: string;
  component: string;
  trigger: string;
  dry_run: boolean;
  started_utc: string;
  duration_ms: number;
  status: string;
  items: number;
  summary?: string;
  error?: string;
}

export interface JobConfigUpdate {
  enabled?: boolean;
  dry_run?: boolean;
  interval?: string;
  daily_times?: string[];
  window_start?: string;
  window_end?: string;
  weekdays?: string[];
  log_level?: string;
}

export interface ToastMessage {
  id: number;
  tone: 'ok' | 'warn' | 'error' | 'info';
  text: string;
}

export type TableExportFormat = 'csv' | 'json' | 'xlsx';

export interface TableColumn<Row> {
  key: string;
  label: string;
  mono?: boolean;
  align?: 'left' | 'right';
  count?: boolean;
  hiddenByDefault?: boolean;
  value: (row: Row) => string | number | boolean | undefined | null;
  filterValues?: (row: Row) => string[];
  timestampValue?: (row: Row) => string | undefined | null;
  sortValue?: (row: Row) => string | number;
  badge?: (row: Row) => { tone: 'ok' | 'warn' | 'error' | 'info' | 'muted'; label: string } | null;
  swatch?: (row: Row) => string | null;
  link?: (row: Row) => { label: string; secondary?: string; swatch?: string | null; title?: string; onClick: () => void } | null;
}

export interface ReloadResponse {
  added: number;
  removed: number;
  updated: number;
  total: number;
}

export interface TerminalConfigInput {
  name: string;
  ip: string;
  port: number;
  gid: number;
  did: number;
  device_range_start: number;
  device_range_end: number;
  model: string;
  program_number?: string;
  dst_extended?: boolean;
  color?: string;
  bps: number;
  mode: number;
  type: number;
  flags: number;
  encoding: string;
  disabled: boolean;
}

export interface DoorConfigInput {
  name?: string;
  gid: number;
  did: number;
  controller?: string;
  type?: string;
  access_enabled?: boolean;
  disabled: boolean;
}

export interface AccessGroupConfigInput {
  id: number;
  code?: string;
  name?: string;
  disabled?: boolean;
}

export interface AccessRuleConfigInput {
  id?: string;
  group_id: number;
  door: string;
  from: string;
  to: string;
  day_mask: string;
  valid_from?: string;
  disabled: boolean;
}
