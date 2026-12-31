export type Locale = 'en' | 'de' | 'jp';
export type LocalePreference = 'auto' | Locale;

export interface LocaleMeta {
  id: Locale;
  short: string;
  nativeLabel: string;
  htmlLang: string;
}

export const SUPPORTED_LOCALES: readonly LocaleMeta[] = [
  { id: 'en', short: 'EN', nativeLabel: 'English', htmlLang: 'en' },
  { id: 'de', short: 'DE', nativeLabel: 'Deutsch', htmlLang: 'de' },
  { id: 'jp', short: 'JP', nativeLabel: '日本語', htmlLang: 'ja' }
];

export const LOCALE_STORAGE_KEY = 'sekiweb.locale';

const en = {
  // Shell & Auth
  'app.connecting': 'Connecting to sekiweb...',
  'app.sessionExpired': 'Session expired. Please sign in again.',
  'app.back': 'Back (Alt+Left)',
  'app.forward': 'Forward (Alt+Right)',
  'app.signOut': 'Sign out',
  'app.running': 'running',
  'app.readOnlyBanner': 'Daemon is running in READ-ONLY mode — outbound terminal mutations are suppressed.',
  'app.manualConfirmBanner': 'MANUAL-CONFIRM mode — outbound terminal changes are staged for admin inspection & approval ({count} pending).',
  'app.reviewQueue': 'Review queue',
  'app.mode.readOnly': 'mode: read-only',
  'app.mode.manualConfirm': 'mode: manual-confirm',
  'app.mode.active': 'mode: active',
  'app.mode.switchTitle': 'Switch daemon to ACTIVE terminal mode?',
  'app.mode.switchMessage': 'In ACTIVE mode, seki transmits scheduled and triggered changes directly to physical hardware terminals without manual confirmation.',
  'app.mode.switchConfirm': 'Enable ACTIVE mode',
  'app.language': 'Interface language',
  'app.langAuto': 'Auto',
  'app.langAutoTitle': 'Automatic (browser: {locale})',

  // Login
  'login.title': 'seki Admin Console',
  'login.subtitle': 'Authenticate to manage access control',
  'login.oidc': 'Sign in with Entra ID (OIDC)',
  'login.spnego': 'Sign in with Active Directory SSO (Kerberos)',
  'login.spnegoBusy': 'Authenticating with Kerberos…',
  'login.errNoTicket': 'No Kerberos ticket was presented by your browser. Check that your ticket is active (kinit), your browser trusts this domain for SPNEGO, or try refreshing.',
  'login.errInvalidTicket': 'Kerberos ticket was rejected or expired. Refresh your ticket (kinit) and try again.',
  'login.errNTLM': 'Your browser attempted NTLM fallback, which is disabled. Ensure this host is trusted for Kerberos SPNEGO and has a valid HTTP SPN.',
  'login.errForbidden': 'Kerberos authentication succeeded, but your account is not a member of an authorized seki AD role group.',
  'login.errUnavailable': 'Directory authorization service is temporarily unavailable. Please try again shortly.',
  'login.errNetwork': 'Could not reach the authentication endpoint. Check network connectivity and TLS certificate trust.',
  'login.footer': 'Sessions are server-side HttpOnly cookies scoped to your directory role.',

  // Sidebar & Navigation
  'nav.consoleSubtitle': 'access console',
  'nav.jumpTo': 'Jump to...',
  'nav.group.overview': 'Overview',
  'nav.group.objects': 'Objects',
  'nav.group.operations': 'Operations',
  'nav.group.diagnostics': 'Diagnostics',
  'nav.dashboard': 'Dashboard',
  'nav.userTrace': 'User Trace',
  'nav.terminals': 'Terminals',
  'nav.doors': 'Doors',
  'nav.groups': 'Access Groups',
  'nav.companies': 'Companies',
  'nav.badges': 'Badges',
  'nav.pending': 'Pending Changes',
  'nav.jobs': 'Engine Jobs',
  'nav.orders': 'Orders',
  'nav.database': 'SQL & Sync',
  'nav.audit': 'Audit Trail',
  'nav.recorder': 'Raw I/O Recorder',

  // Common Actions & Table
  'common.cancel': 'Cancel',
  'common.confirm': 'Confirm',
  'common.working': 'Working...',
  'common.refresh': 'Refresh',
  'common.save': 'Save',
  'common.clear': 'Clear',
  'common.reset': 'Reset',
  'common.close': 'Close',
  'common.copyRaw': 'Copy raw',
  'common.typeToConfirm': 'Type {text} to confirm:',
  'common.loading': 'Loading...',
  'common.online': 'online',
  'common.offline': 'offline',
  'common.disabled': 'disabled',
  'common.active': 'Active',
  'common.inactive': 'Inactive',
  'common.enabled': 'Enabled',
  'common.off': 'Off',
  'common.status': 'Status',
  'common.name': 'Name',
  'common.actions': 'Actions',
  'table.search': 'Search...',
  'table.clearFilters': 'Clear filters',
  'table.columns': 'Columns',
  'table.columnsHeader': 'Columns (hide / reorder)',
  'table.export': 'Export',
  'table.noMatches': 'No matches',
  'table.from': 'From',
  'table.till': 'Till',

  // Command Palette
  'palette.placeholder': 'Search terminals, models, IPs, doors, groups, companies, badges...',
  'palette.noMatches': 'No matches found.',
  'palette.cat.action': 'Action',
  'palette.cat.view': 'View',
  'palette.cat.terminal': 'Terminal',
  'palette.cat.door': 'Door',
  'palette.cat.group': 'Group',
  'palette.cat.company': 'Company',
  'palette.cat.badge': 'Badge',

  // Live Monitor Drawer
  'drawer.title': 'Live Monitor',
  'drawer.pause': 'Pause',
  'drawer.resume': 'Resume',
  'drawer.clear': 'Clear',
  'drawer.componentPlaceholder': 'component...',
  'drawer.empty': 'Waiting for daemon events...',

  // Dashboard
  'dashboard.title': 'Dashboard',
  'dashboard.subtitle': 'Live daemon health, terminal fleet reachability, and SQL catch-up metrics',
  'dashboard.probeAll': 'Probe All Terminals',
  'dashboard.probing': 'Probing...',
  'dashboard.triggerSync': 'Trigger SQL Sync',
  'dashboard.syncing': 'Syncing...',
  'dashboard.supportBundle': 'Support Bundle',
  'dashboard.bundling': 'Bundling...',
  'dashboard.card.daemon': 'Daemon',
  'dashboard.card.terminals': 'Terminals',
  'dashboard.card.sql': 'SQL Database',
  'dashboard.card.orders': 'Orders & UDP Drops',
  'dashboard.recentEvents': 'Recent Daemon Events',
  'dashboard.liveStream': 'live SSE stream',
  'dashboard.noEvents': 'No events received yet.',
  'dashboard.notConfigured': 'Not configured',
  'dashboard.reachable': 'Reachable',
  'dashboard.unreachable': 'Unreachable',

  // Terminals
  'terminals.title': 'Terminals',
  'terminals.subtitle': 'Controller hardware fleet, wire parameters, sequence counters, and live reachability',
  'terminals.add': 'Add Terminal',
  'terminals.probeAll': 'Probe All',
  'terminals.search': 'Filter by ID, address, name, IP, model, door...',
  'terminals.empty': 'No terminals configured.',
  'terminals.col.ip': 'IP:Port',
  'terminals.col.model': 'Model',
  'terminals.col.activeDoors': 'Active Doors',
  'terminals.col.totalDoors': 'Total Doors',
  'terminals.col.bookings': 'Bookings',
  'terminals.col.lastSeen': 'Last Seen',

  // Doors
  'doors.title': 'Doors',
  'doors.subtitle': 'Physical doors and sub-readers mapped to controller terminals',
  'doors.add': 'Add Door Override',
  'doors.col.terminal': 'Terminal',
  'doors.col.state': 'State',
  'doors.col.access': 'Access',
  'doors.col.groups': 'Access Groups',
  'doors.col.source': 'Source',

  // Access Groups
  'groups.title': 'Access Groups',
  'groups.subtitle': 'Door access profiles, day/time schedules, and badge memberships',
  'groups.add': 'Add Group',

  // Companies
  'companies.title': 'Companies',
  'companies.subtitle': 'Organizations synchronized from the badge directory with linked access groups and members',

  // Badges
  'badges.title': 'Badge Directory',
  'badges.subtitle': 'Read-only badge-to-person directory synchronized from the database',

  // User Trace
  'trace.title': 'User Access Trace',
  'trace.subtitle': 'Visual access flow from person and badge through access groups and door schedules to controlling hardware terminals',

  // Pending Changes
  'pending.title': 'Pending Terminal Changes',
  'pending.subtitle': 'Inspect exact raw TermProto wire records queued in manual-confirm mode before transmitting to hardware',
  'pending.count': '{count} pending',
  'pending.filter.all': 'All statuses',
  'pending.filter.pending': 'Pending only',
  'pending.filter.applied': 'Applied',
  'pending.filter.baselined': 'Baselined',
  'pending.filter.rejected': 'Rejected',
  'pending.filter.failed': 'Failed',
  'pending.col.id': 'ID',
  'pending.col.category': 'Category',
  'pending.col.created': 'Created',
  'pending.col.source': 'Source',
  'pending.col.kind': 'Kind',
  'pending.col.targets': 'Targets',
  'pending.col.records': 'Records',
  'pending.col.summary': 'Summary',
  'pending.col.decidedBy': 'Decided By',
  'pending.diffTitle': 'Delta Assessment',
  'pending.approve': 'Approve & Send',
  'pending.acceptBaseline': 'Accept as Baseline',
  'pending.reject': 'Reject',
  'pending.empty': 'No staged terminal changes recorded.',

  // Engine Jobs
  'jobs.title': 'TimeEngine Components',
  'jobs.subtitle': 'Independently toggleable time-attendance, tariff, target-check, portal-workflow, mailer, export, and sync workers',

  // Orders
  'orders.title': 'Orders',
  'orders.subtitle': 'Queued, active, and completed terminal provisioning orders',

  // SQL & Sync
  'database.title': 'SQL & Sync',
  'database.subtitle': 'Database connection metadata (redacted), catch-up spool status, and sync controls',

  // Audit Trail
  'audit.title': 'Audit Trail',
  'audit.subtitle': 'Append-only terminal events, LegacyBridge interactions, configuration changes, and SQL query telemetry',
  'audit.stream.terminal': 'Terminal Stream',
  'audit.stream.bridge': 'Bridge Stream',
  'audit.stream.config': 'Config Stream',
  'audit.stream.sql': 'SQL Stream',

  // Raw I/O Recorder
  'recorder.title': 'Raw I/O Recorder',
  'recorder.subtitle': 'Rotating UDP wire capture segments for protocol diagnostics'
} as const;

export type TranslationKey = keyof typeof en;

const de: Record<TranslationKey, string> = {
  // Shell & Auth
  'app.connecting': 'Verbindung zu sekiweb wird hergestellt...',
  'app.sessionExpired': 'Sitzung abgelaufen. Bitte erneut anmelden.',
  'app.back': 'Zurück (Alt+Links)',
  'app.forward': 'Vorwärts (Alt+Rechts)',
  'app.signOut': 'Abmelden',
  'app.running': 'aktiv',
  'app.readOnlyBanner': 'Daemon läuft im SCHREIBSCHUTZ-Modus — ausgehende Terminaländerungen werden unterdrückt.',
  'app.manualConfirmBanner': 'MANUELLE FREIGABE — ausgehende Terminaländerungen warten auf Prüfung & Freigabe ({count} ausstehend).',
  'app.reviewQueue': 'Warteschlange prüfen',
  'app.mode.readOnly': 'Modus: read-only',
  'app.mode.manualConfirm': 'Modus: manual-confirm',
  'app.mode.active': 'Modus: active',
  'app.mode.switchTitle': 'Daemon in den AKTIV-Modus umschalten?',
  'app.mode.switchMessage': 'Im AKTIV-Modus überträgt seki geplante und ausgelöste Änderungen ohne manuelle Bestätigung direkt an die Hardware-Terminals.',
  'app.mode.switchConfirm': 'AKTIV-Modus aktivieren',
  'app.language': 'Oberflächensprache',
  'app.langAuto': 'Auto',
  'app.langAutoTitle': 'Automatisch (Browser: {locale})',

  // Login
  'login.title': 'seki Admin-Konsole',
  'login.subtitle': 'Anmelden zur Verwaltung der Zutrittskontrolle',
  'login.oidc': 'Mit Entra ID anmelden (OIDC)',
  'login.spnego': 'Mit Active Directory SSO anmelden (Kerberos)',
  'login.spnegoBusy': 'Kerberos-Anmeldung läuft…',
  'login.errNoTicket': 'Ihr Browser hat kein Kerberos-Ticket gesendet. Prüfen Sie, ob Ihr Ticket gültig ist (kinit) und die Domain für SPNEGO freigegeben ist.',
  'login.errInvalidTicket': 'Kerberos-Ticket wurde abgelehnt oder ist abgelaufen. Bitte Ticket erneuern (kinit) und erneut versuchen.',
  'login.errNTLM': 'Ihr Browser hat ein NTLM-Fallback versucht, was nicht zulässig ist. Prüfen Sie die SPNEGO-Freigabe und den HTTP-SPN dieses Servers.',
  'login.errForbidden': 'Kerberos-Anmeldung erfolgreich, aber Ihr Konto ist nicht Mitglied einer autorisierten seki-AD-Gruppe.',
  'login.errUnavailable': 'Der Verzeichnisdienst zur Gruppenprüfung ist vorübergehend nicht erreichbar. Bitte kurz warten und erneut versuchen.',
  'login.errNetwork': 'Anmelde-Endpunkt nicht erreichbar. Bitte Netzwerkverbindung und TLS-Zertifikat prüfen.',
  'login.footer': 'Sitzungen werden als serverseitige HttpOnly-Cookies entsprechend Ihrer Verzeichnisrolle verwaltet.',

  // Sidebar & Navigation
  'nav.consoleSubtitle': 'Zutrittskonsole',
  'nav.jumpTo': 'Springen zu...',
  'nav.group.overview': 'Übersicht',
  'nav.group.objects': 'Objekte',
  'nav.group.operations': 'Betrieb',
  'nav.group.diagnostics': 'Diagnose',
  'nav.dashboard': 'Dashboard',
  'nav.userTrace': 'Benutzer-Trace',
  'nav.terminals': 'Terminals',
  'nav.doors': 'Türen',
  'nav.groups': 'Zutrittsgruppen',
  'nav.companies': 'Firmen',
  'nav.badges': 'Ausweise',
  'nav.pending': 'Ausstehende Änderungen',
  'nav.jobs': 'Engine-Jobs',
  'nav.orders': 'Aufträge',
  'nav.database': 'SQL & Sync',
  'nav.audit': 'Audit-Protokoll',
  'nav.recorder': 'Raw-I/O-Recorder',

  // Common Actions & Table
  'common.cancel': 'Abbrechen',
  'common.confirm': 'Bestätigen',
  'common.working': 'Wird ausgeführt...',
  'common.refresh': 'Aktualisieren',
  'common.save': 'Speichern',
  'common.clear': 'Leeren',
  'common.reset': 'Zurücksetzen',
  'common.close': 'Schließen',
  'common.copyRaw': 'Rohdaten kopieren',
  'common.typeToConfirm': 'Zur Bestätigung {text} eingeben:',
  'common.loading': 'Wird geladen...',
  'common.online': 'online',
  'common.offline': 'offline',
  'common.disabled': 'deaktiviert',
  'common.active': 'Aktiv',
  'common.inactive': 'Inaktiv',
  'common.enabled': 'Aktiviert',
  'common.off': 'Aus',
  'common.status': 'Status',
  'common.name': 'Name',
  'common.actions': 'Aktionen',
  'table.search': 'Suchen...',
  'table.clearFilters': 'Filter zurücksetzen',
  'table.columns': 'Spalten',
  'table.columnsHeader': 'Spalten (anzeigen / sortieren)',
  'table.export': 'Exportieren',
  'table.noMatches': 'Keine Treffer',
  'table.from': 'Von',
  'table.till': 'Bis',

  // Command Palette
  'palette.placeholder': 'Terminals, Modelle, IPs, Türen, Gruppen, Firmen, Ausweise durchsuchen...',
  'palette.noMatches': 'Keine Treffer gefunden.',
  'palette.cat.action': 'Aktion',
  'palette.cat.view': 'Ansicht',
  'palette.cat.terminal': 'Terminal',
  'palette.cat.door': 'Tür',
  'palette.cat.group': 'Gruppe',
  'palette.cat.company': 'Firma',
  'palette.cat.badge': 'Ausweis',

  // Live Monitor Drawer
  'drawer.title': 'Live-Monitor',
  'drawer.pause': 'Pausieren',
  'drawer.resume': 'Fortsetzen',
  'drawer.clear': 'Leeren',
  'drawer.componentPlaceholder': 'Komponente...',
  'drawer.empty': 'Warte auf Daemon-Ereignisse...',

  // Dashboard
  'dashboard.title': 'Dashboard',
  'dashboard.subtitle': 'Live-Status des Daemons, Erreichbarkeit der Terminals und SQL-Puffer-Metriken',
  'dashboard.probeAll': 'Alle Terminals prüfen',
  'dashboard.probing': 'Prüfe...',
  'dashboard.triggerSync': 'SQL-Sync auslösen',
  'dashboard.syncing': 'Synchronisiere...',
  'dashboard.supportBundle': 'Support-Paket',
  'dashboard.bundling': 'Erstelle Paket...',
  'dashboard.card.daemon': 'Daemon',
  'dashboard.card.terminals': 'Terminals',
  'dashboard.card.sql': 'SQL-Datenbank',
  'dashboard.card.orders': 'Aufträge & UDP-Verluste',
  'dashboard.recentEvents': 'Letzte Daemon-Ereignisse',
  'dashboard.liveStream': 'Live-SSE-Stream',
  'dashboard.noEvents': 'Noch keine Ereignisse empfangen.',
  'dashboard.notConfigured': 'Nicht konfiguriert',
  'dashboard.reachable': 'Erreichbar',
  'dashboard.unreachable': 'Nicht erreichbar',

  // Terminals
  'terminals.title': 'Terminals',
  'terminals.subtitle': 'Controller-Hardware, Protokollparameter, Sequenzzähler und Live-Erreichbarkeit',
  'terminals.add': 'Terminal hinzufügen',
  'terminals.probeAll': 'Alle prüfen',
  'terminals.search': 'Nach ID, Adresse, Name, IP, Modell, Tür filtern...',
  'terminals.empty': 'Keine Terminals konfiguriert.',
  'terminals.col.ip': 'IP:Port',
  'terminals.col.model': 'Modell',
  'terminals.col.activeDoors': 'Aktive Türen',
  'terminals.col.totalDoors': 'Türen gesamt',
  'terminals.col.bookings': 'Buchungen',
  'terminals.col.lastSeen': 'Zuletzt gesehen',

  // Doors
  'doors.title': 'Türen',
  'doors.subtitle': 'Physische Türen und Unterleser zugeordnet zu Controller-Terminals',
  'doors.add': 'Tür-Override hinzufügen',
  'doors.col.terminal': 'Terminal',
  'doors.col.state': 'Zustand',
  'doors.col.access': 'Zutritt',
  'doors.col.groups': 'Zutrittsgruppen',
  'doors.col.source': 'Quelle',

  // Access Groups
  'groups.title': 'Zutrittsgruppen',
  'groups.subtitle': 'Tür-Zutrittsprofile, Tages-/Zeitpläne und Ausweis-Mitgliedschaften',
  'groups.add': 'Gruppe hinzufügen',

  // Companies
  'companies.title': 'Firmen',
  'companies.subtitle': 'Aus dem Ausweisverzeichnis synchronisierte Organisationen mit verknüpften Zutrittsgruppen',

  // Badges
  'badges.title': 'Ausweisverzeichnis',
  'badges.subtitle': 'Schreibgeschütztes Ausweis-Personen-Verzeichnis aus der Datenbank',

  // User Trace
  'trace.title': 'Benutzer-Zutrittspfad',
  'trace.subtitle': 'Visueller Zutrittspfad von Person und Ausweis über Zutrittsgruppen und Türpläne bis zum Controller-Terminal',

  // Pending Changes
  'pending.title': 'Ausstehende Terminaländerungen',
  'pending.subtitle': 'Exakte TermProto-Rohdatensätze im Modus manual-confirm vor der Übertragung an Hardware prüfen',
  'pending.count': '{count} ausstehend',
  'pending.filter.all': 'Alle Status',
  'pending.filter.pending': 'Nur ausstehend',
  'pending.filter.applied': 'Übertragen',
  'pending.filter.baselined': 'Als Basis übernommen',
  'pending.filter.rejected': 'Abgelehnt',
  'pending.filter.failed': 'Fehlgeschlagen',
  'pending.col.id': 'ID',
  'pending.col.category': 'Kategorie',
  'pending.col.created': 'Erstellt',
  'pending.col.source': 'Quelle',
  'pending.col.kind': 'Typ',
  'pending.col.targets': 'Ziele',
  'pending.col.records': 'Datensätze',
  'pending.col.summary': 'Zusammenfassung',
  'pending.col.decidedBy': 'Entschieden von',
  'pending.diffTitle': 'Delta-Bewertung',
  'pending.approve': 'Freigeben & senden',
  'pending.acceptBaseline': 'Als Basis übernehmen',
  'pending.reject': 'Ablehnen',
  'pending.empty': 'Keine vorgemerkten Terminaländerungen vorhanden.',

  // Engine Jobs
  'jobs.title': 'TimeEngine-Komponenten',
  'jobs.subtitle': 'Einzeln schaltbare Zeit-, Tarif-, Sollzeit-, Portal-, Mailer-, Export- und Sync-Worker',

  // Orders
  'orders.title': 'Aufträge',
  'orders.subtitle': 'Eingereihte, aktive und abgeschlossene Terminal-Provisionierungsaufträge',

  // SQL & Sync
  'database.title': 'SQL & Sync',
  'database.subtitle': 'Datenbank-Verbindungsmetadaten (maskiert), Puffer-Status und Sync-Steuerung',

  // Audit Trail
  'audit.title': 'Audit-Protokoll',
  'audit.subtitle': 'Revisionssichere Terminal-Ereignisse, LegacyBridge-Austausch, Konfigurationsänderungen und SQL-Telemetrie',
  'audit.stream.terminal': 'Terminal-Stream',
  'audit.stream.bridge': 'Bridge-Stream',
  'audit.stream.config': 'Konfig-Stream',
  'audit.stream.sql': 'SQL-Stream',

  // Raw I/O Recorder
  'recorder.title': 'Raw-I/O-Recorder',
  'recorder.subtitle': 'Rotierende UDP-Rohdaten-Aufzeichnungen für Protokolldiagnose'
};

const jp: Record<TranslationKey, string> = {
  // Shell & Auth
  'app.connecting': 'sekiweb に接続中...',
  'app.sessionExpired': 'セッションの有効期限が切れました。再度サインインしてください。',
  'app.back': '戻る (Alt+Left)',
  'app.forward': '進む (Alt+Right)',
  'app.signOut': 'サインアウト',
  'app.running': '稼働中',
  'app.readOnlyBanner': 'デーモンは読み取り専用 (READ-ONLY) モードで稼働中 — 端末への送信変更は抑制されています。',
  'app.manualConfirmBanner': '手動承認 (MANUAL-CONFIRM) モード — 端末への変更は管理者の確認待ちです（保留 {count} 件）。',
  'app.reviewQueue': '保留キューを確認',
  'app.mode.readOnly': 'モード: read-only',
  'app.mode.manualConfirm': 'モード: manual-confirm',
  'app.mode.active': 'モード: active',
  'app.mode.switchTitle': 'デーモンを ACTIVE モードに切り替えますか？',
  'app.mode.switchMessage': 'ACTIVE モードでは、スケジュール済みおよび手動トリガーの変更が手動確認なしで物理端末へ直接送信されます。',
  'app.mode.switchConfirm': 'ACTIVE モードを有効化',
  'app.language': '表示言語',
  'app.langAuto': '自動',
  'app.langAutoTitle': '自動検出（ブラウザ: {locale}）',

  // Login
  'login.title': 'seki 管理コンソール',
  'login.subtitle': '入退室管理システムに認証してサインイン',
  'login.oidc': 'Entra ID でサインイン (OIDC)',
  'login.spnego': 'Active Directory SSO でサインイン (Kerberos)',
  'login.spnegoBusy': 'Kerberos 認証中…',
  'login.errNoTicket': 'ブラウザから Kerberos チケットが送信されませんでした。チケットの有効期限 (kinit) またはブラウザの SPNEGO 信頼済みドメイン設定を確認してください。',
  'login.errInvalidTicket': 'Kerberos チケットが無効または期限切れです。チケットを更新 (kinit) して再試行してください。',
  'login.errNTLM': 'ブラウザが NTLM フォールバックを試行しましたが無効化されています。Kerberos SPNEGO 信頼済みドメインと HTTP SPN を確認してください。',
  'login.errForbidden': 'Kerberos 認証は成功しましたが、お使いのアカウントは許可された seki AD ロールグループに所属していません。',
  'login.errUnavailable': 'ディレクトリ認可サービスが一時的に利用できません。しばらくしてから再試行してください。',
  'login.errNetwork': '認証エンドポイントに接続できませんでした。ネットワークおよび TLS 証明書を確認してください。',
  'login.footer': 'セッションはディレクトリロールに紐づくサーバー側 HttpOnly Cookie で管理されます。',

  // Sidebar & Navigation
  'nav.consoleSubtitle': '入退室管理コンソール',
  'nav.jumpTo': 'クイック移動...',
  'nav.group.overview': '概要',
  'nav.group.objects': 'オブジェクト',
  'nav.group.operations': '運用',
  'nav.group.diagnostics': '診断',
  'nav.dashboard': 'ダッシュボード',
  'nav.userTrace': 'アクセス経路追跡',
  'nav.terminals': '端末一覧',
  'nav.doors': 'ドア一覧',
  'nav.groups': 'アクセスグループ',
  'nav.companies': '会社一覧',
  'nav.badges': 'バッジ一覧',
  'nav.pending': '承認待ち変更',
  'nav.jobs': 'エンジンジョブ',
  'nav.orders': 'オーダー',
  'nav.database': 'SQL・同期',
  'nav.audit': '監査ログ',
  'nav.recorder': 'Raw I/O レコーダー',

  // Common Actions & Table
  'common.cancel': 'キャンセル',
  'common.confirm': '確認',
  'common.working': '処理中...',
  'common.refresh': '更新',
  'common.save': '保存',
  'common.clear': 'クリア',
  'common.reset': 'リセット',
  'common.close': '閉じる',
  'common.copyRaw': '生データをコピー',
  'common.typeToConfirm': '確認のため {text} を入力してください:',
  'common.loading': '読み込み中...',
  'common.online': 'オンライン',
  'common.offline': 'オフライン',
  'common.disabled': '無効',
  'common.active': '有効',
  'common.inactive': '無効',
  'common.enabled': '有効',
  'common.off': 'オフ',
  'common.status': 'ステータス',
  'common.name': '名前',
  'common.actions': '操作',
  'table.search': '検索...',
  'table.clearFilters': 'フィルター解除',
  'table.columns': '列設定',
  'table.columnsHeader': '列（表示 / 並び替え）',
  'table.export': 'エクスポート',
  'table.noMatches': '一致なし',
  'table.from': '開始',
  'table.till': '終了',

  // Command Palette
  'palette.placeholder': '端末、モデル、IP、ドア、グループ、会社、バッジを検索...',
  'palette.noMatches': '一致する項目がありません。',
  'palette.cat.action': '操作',
  'palette.cat.view': '画面',
  'palette.cat.terminal': '端末',
  'palette.cat.door': 'ドア',
  'palette.cat.group': 'グループ',
  'palette.cat.company': '会社',
  'palette.cat.badge': 'バッジ',

  // Live Monitor Drawer
  'drawer.title': 'ライブモニター',
  'drawer.pause': '一時停止',
  'drawer.resume': '再開',
  'drawer.clear': 'クリア',
  'drawer.componentPlaceholder': 'コンポーネント...',
  'drawer.empty': 'デーモンイベントを待機中...',

  // Dashboard
  'dashboard.title': 'ダッシュボード',
  'dashboard.subtitle': 'デーモン稼働状況、端末疎通状態、SQL キャッチアップ指標',
  'dashboard.probeAll': '全端末を疎通確認',
  'dashboard.probing': '確認中...',
  'dashboard.triggerSync': 'SQL 同期を実行',
  'dashboard.syncing': '同期中...',
  'dashboard.supportBundle': '診断バンドル',
  'dashboard.bundling': '作成中...',
  'dashboard.card.daemon': 'デーモン',
  'dashboard.card.terminals': '端末',
  'dashboard.card.sql': 'SQL データベース',
  'dashboard.card.orders': 'オーダー・UDP ドロップ',
  'dashboard.recentEvents': '最近のデーモンイベント',
  'dashboard.liveStream': 'ライブ SSE ストリーム',
  'dashboard.noEvents': 'まだイベントを受信していません。',
  'dashboard.notConfigured': '未設定',
  'dashboard.reachable': '接続可能',
  'dashboard.unreachable': '接続不可',

  // Terminals
  'terminals.title': '端末一覧',
  'terminals.subtitle': 'コントローラー機器構成、通信パラメータ、シーケンス番号、疎通状態',
  'terminals.add': '端末を追加',
  'terminals.probeAll': '全端末確認',
  'terminals.search': 'ID、アドレス、名前、IP、モデル、ドアで絞り込み...',
  'terminals.empty': '設定されている端末がありません。',
  'terminals.col.ip': 'IP:ポート',
  'terminals.col.model': 'モデル',
  'terminals.col.activeDoors': '有効ドア数',
  'terminals.col.totalDoors': '総ドア数',
  'terminals.col.bookings': '打刻数',
  'terminals.col.lastSeen': '最終通信',

  // Doors
  'doors.title': 'ドア一覧',
  'doors.subtitle': 'コントローラー端末に紐づく物理ドアとサブリーダー',
  'doors.add': 'ドア上書きを追加',
  'doors.col.terminal': '端末',
  'doors.col.state': '状態',
  'doors.col.access': '入室許可',
  'doors.col.groups': 'アクセスグループ',
  'doors.col.source': 'ソース',

  // Access Groups
  'groups.title': 'アクセスグループ',
  'groups.subtitle': 'ドアアクセスプロファイル、曜日・時間帯スケジュール、バッジ所属一覧',
  'groups.add': 'グループを追加',

  // Companies
  'companies.title': '会社一覧',
  'companies.subtitle': 'バッジディレクトリから同期された組織と関連アクセスグループ・メンバー',

  // Badges
  'badges.title': 'バッジディレクトリ',
  'badges.subtitle': 'データベースから同期された読み取り専用バッジ・人員一覧',

  // User Trace
  'trace.title': 'ユーザーアクセス経路追跡',
  'trace.subtitle': '人員・バッジからアクセスグループ、ドアスケジュール、制御端末までのアクセス経路を可視化',

  // Pending Changes
  'pending.title': '承認待ち端末変更',
  'pending.subtitle': 'manual-confirm モードで保留中の TermProto 生レコードを送信前に確認・承認',
  'pending.count': '保留 {count} 件',
  'pending.filter.all': 'すべてのステータス',
  'pending.filter.pending': '保留中のみ',
  'pending.filter.applied': '送信済み',
  'pending.filter.baselined': 'ベースライン登録済み',
  'pending.filter.rejected': '却下済み',
  'pending.filter.failed': '失敗',
  'pending.col.id': 'ID',
  'pending.col.category': 'カテゴリ',
  'pending.col.created': '作成日時',
  'pending.col.source': '送信元',
  'pending.col.kind': '種別',
  'pending.col.targets': '対象数',
  'pending.col.records': 'レコード数',
  'pending.col.summary': '概要',
  'pending.col.decidedBy': '承認者',
  'pending.diffTitle': '差分評価',
  'pending.approve': '承認して送信',
  'pending.acceptBaseline': 'ベースラインとして登録',
  'pending.reject': '却下',
  'pending.empty': '保留中の端末変更はありません。',

  // Engine Jobs
  'jobs.title': 'TimeEngine コンポーネント',
  'jobs.subtitle': '個別に有効化・実行できる勤怠、タリフ、基準時間、申請ワークフロー、メール、エクスポート、同期ワーカー',

  // Orders
  'orders.title': 'オーダー一覧',
  'orders.subtitle': '待機中・実行中・完了済みの端末プロビジョニングオーダー',

  // SQL & Sync
  'database.title': 'SQL・同期',
  'database.subtitle': 'データベース接続情報（マスク済み）、スプール状態、同期操作',

  // Audit Trail
  'audit.title': '監査ログ',
  'audit.subtitle': '追記専用の端末イベント、LegacyBridge 通信、設定変更、SQL クエリ履歴',
  'audit.stream.terminal': '端末ストリーム',
  'audit.stream.bridge': 'Bridge ストリーム',
  'audit.stream.config': '設定ストリーム',
  'audit.stream.sql': 'SQL ストリーム',

  // Raw I/O Recorder
  'recorder.title': 'Raw I/O レコーダー',
  'recorder.subtitle': 'プロトコル診断用のローテーション UDP キャプチャ'
};

export const dictionaries: Record<Locale, Record<TranslationKey, string>> = { en, de, jp };

export function normalizeLocale(raw?: string | null): Locale | null {
  if (!raw) return null;
  const low = raw.trim().toLowerCase();
  if (low === 'en' || low.startsWith('en-')) return 'en';
  if (low === 'de' || low.startsWith('de-')) return 'de';
  if (low === 'jp' || low === 'ja' || low.startsWith('ja-')) return 'jp';
  return null;
}

export function detectBrowserLocale(): Locale {
  try {
    if (typeof navigator === 'undefined') return 'en';
    const candidates: string[] = [];
    if (Array.isArray(navigator.languages)) {
      candidates.push(...navigator.languages);
    }
    if (navigator.language) {
      candidates.push(navigator.language);
    }
    for (const raw of candidates) {
      const matched = normalizeLocale(raw);
      if (matched) return matched;
    }
  } catch {
    // Ignore navigator access errors.
  }
  return 'en';
}

function loadInitialPreference(): LocalePreference {
  try {
    if (typeof localStorage !== 'undefined') {
      const raw = localStorage.getItem(LOCALE_STORAGE_KEY);
      if (!raw || raw.trim().toLowerCase() === 'auto') return 'auto';
      const saved = normalizeLocale(raw);
      if (saved) return saved;
    }
  } catch {
    // Ignore storage access errors.
  }
  return 'auto';
}

function syncDocumentLang(loc: Locale): void {
  try {
    if (typeof document !== 'undefined' && document.documentElement) {
      const meta = SUPPORTED_LOCALES.find((l) => l.id === loc);
      document.documentElement.lang = meta?.htmlLang ?? 'en';
    }
  } catch {
    // Ignore DOM access errors.
  }
}

const initialPref = loadInitialPreference();
const initialDetected = detectBrowserLocale();
let localePref = $state<LocalePreference>(initialPref);
let detectedLocale = $state<Locale>(initialDetected);
const resolvedLocale = $derived<Locale>(localePref === 'auto' ? detectedLocale : localePref);
syncDocumentLang(initialPref === 'auto' ? initialDetected : initialPref);

if (typeof window !== 'undefined' && typeof window.addEventListener === 'function') {
  window.addEventListener('languagechange', () => {
    refreshDetectedLocale();
  });
}

export function refreshDetectedLocale(): Locale {
  const next = detectBrowserLocale();
  detectedLocale = next;
  if (localePref === 'auto') {
    syncDocumentLang(next);
  }
  return next;
}

export function setLocalePreference(pref: LocalePreference): void {
  if (pref === 'auto') {
    localePref = 'auto';
    detectedLocale = detectBrowserLocale();
    syncDocumentLang(detectedLocale);
  } else {
    const norm = normalizeLocale(pref) ?? 'en';
    localePref = norm;
    syncDocumentLang(norm);
  }
  try {
    if (typeof localStorage !== 'undefined') {
      if (localePref === 'auto') {
        localStorage.removeItem(LOCALE_STORAGE_KEY);
      } else {
        localStorage.setItem(LOCALE_STORAGE_KEY, localePref);
      }
    }
  } catch {
    // Ignore storage access errors.
  }
}

export const i18n = {
  get locale(): Locale {
    return resolvedLocale;
  },
  get preference(): LocalePreference {
    return localePref;
  },
  get detected(): Locale {
    return detectedLocale;
  },
  setPreference(pref: LocalePreference): void {
    setLocalePreference(pref);
  },
  setLocale(next: Locale): void {
    setLocalePreference(next);
  }
};

export function setLocale(next: Locale): void {
  setLocalePreference(next);
}

export function t(key: TranslationKey, params?: Record<string, string | number>): string {
  const dict = dictionaries[resolvedLocale] ?? en;
  let template = dict[key] ?? en[key] ?? key;
  if (params) {
    for (const [k, v] of Object.entries(params)) {
      template = template.replaceAll(`{${k}}`, String(v));
    }
  }
  return template;
}
