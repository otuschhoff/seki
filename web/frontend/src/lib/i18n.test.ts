import { flushSync, mount, unmount } from 'svelte';
import { afterEach, describe, expect, it, vi } from 'vitest';
import LanguageSwitcher from './components/LanguageSwitcher.svelte';
import LoginView from './components/LoginView.svelte';
import Sidebar from './components/Sidebar.svelte';
import {
  LOCALE_STORAGE_KEY,
  SUPPORTED_LOCALES,
  detectBrowserLocale,
  dictionaries,
  i18n,
  normalizeLocale,
  refreshDetectedLocale,
  setLocale,
  setLocalePreference,
  t,
  type TranslationKey
} from './i18n.svelte';

const mounted: Array<{ inst: Record<string, unknown>; host: HTMLElement }> = [];

afterEach(() => {
  while (mounted.length > 0) {
    const entry = mounted.pop()!;
    unmount(entry.inst);
    entry.host.remove();
  }
  vi.restoreAllMocks();
  localStorage.clear();
  setLocalePreference('auto');
});

describe('i18n (en / de / jp)', () => {
  it('maintains 100% key and placeholder parity across en, de, and jp dictionaries', () => {
    const enKeys = Object.keys(dictionaries.en) as TranslationKey[];
    expect(enKeys.length).toBeGreaterThan(80);
    const placeholderRe = /\{[a-zA-Z0-9_]+\}/g;

    for (const loc of SUPPORTED_LOCALES) {
      const dict = dictionaries[loc.id];
      expect(Object.keys(dict).sort()).toEqual([...enKeys].sort());
      for (const k of enKeys) {
        expect(dict[k].trim().length, `${loc.id}.${k} must be non-empty`).toBeGreaterThan(0);
        const enPlaceholders = (dictionaries.en[k].match(placeholderRe) ?? []).sort();
        const locPlaceholders = (dict[k].match(placeholderRe) ?? []).sort();
        expect(locPlaceholders, `${loc.id}.${k} placeholders`).toEqual(enPlaceholders);
      }
    }
  });

  it('normalizes browser locale tags, persists selection, interpolates params, and updates html lang', () => {
    expect(normalizeLocale('en-US')).toBe('en');
    expect(normalizeLocale('de-DE')).toBe('de');
    expect(normalizeLocale('ja-JP')).toBe('jp');
    expect(normalizeLocale('jp')).toBe('jp');
    expect(normalizeLocale('fr-FR')).toBeNull();

    setLocale('de');
    expect(i18n.locale).toBe('de');
    expect(localStorage.getItem(LOCALE_STORAGE_KEY)).toBe('de');
    expect(document.documentElement.lang).toBe('de');
    expect(t('pending.count', { count: 4 })).toBe('4 ausstehend');

    setLocale('jp');
    expect(i18n.locale).toBe('jp');
    expect(i18n.preference).toBe('jp');
    expect(localStorage.getItem(LOCALE_STORAGE_KEY)).toBe('jp');
    expect(document.documentElement.lang).toBe('ja');
    expect(t('pending.count', { count: 4 })).toBe('保留 4 件');

    // Auto mode detects ordered navigator.languages and clears localStorage override.
    vi.spyOn(navigator, 'languages', 'get').mockReturnValue(['fr-FR', 'de-AT', 'en-US']);
    vi.spyOn(navigator, 'language', 'get').mockReturnValue('fr-FR');
    expect(detectBrowserLocale()).toBe('de');

    // While explicitly overridden to 'jp', browser language change does NOT clobber override.
    refreshDetectedLocale();
    expect(i18n.locale).toBe('jp');

    // Switching preference back to 'auto' immediately adopts the detected browser locale.
    setLocalePreference('auto');
    expect(i18n.preference).toBe('auto');
    expect(i18n.locale).toBe('de');
    expect(localStorage.getItem(LOCALE_STORAGE_KEY)).toBeNull();
    expect(document.documentElement.lang).toBe('de');

    // Live browser languagechange event updates resolved locale in 'auto' mode.
    vi.spyOn(navigator, 'languages', 'get').mockReturnValue(['ja-JP']);
    window.dispatchEvent(new Event('languagechange'));
    expect(i18n.locale).toBe('jp');
    expect(document.documentElement.lang).toBe('ja');
  });

  it('reactively switches Sidebar and LoginView copy between en, de, jp, and Auto via LanguageSwitcher', () => {
    vi.spyOn(navigator, 'languages', 'get').mockReturnValue(['de-DE']);
    setLocalePreference('auto');

    const host = document.createElement('div');
    document.body.appendChild(host);
    const switcher = mount(LanguageSwitcher, { target: host });
    const sidebar = mount(Sidebar, {
      target: host,
      props: {
        active: 'dashboard',
        onNavigate: vi.fn(),
        onOpenPalette: vi.fn(),
        counts: { terminals: 5, terminalsOnline: 5, doors: 10, groups: 3, companies: 2, badges: 50, pending: 1, orders: 0 }
      }
    });
    const login = mount(LoginView, { target: host, props: { providers: { mode: 'oidc', oidc: true, spnego: true } } });
    flushSync();
    mounted.push(
      { inst: switcher as Record<string, unknown>, host },
      { inst: sidebar as Record<string, unknown>, host },
      { inst: login as Record<string, unknown>, host }
    );

    // Starts in Auto mode -> automatically renders German from navigator.languages.
    expect(host.textContent).toContain('Ausstehende Änderungen');
    expect(host.textContent).toContain('seki Admin-Konsole');

    // Manual override to Japanese.
    host.querySelector<HTMLButtonElement>('[data-testid="lang-btn-jp"]')!.click();
    flushSync();
    expect(host.textContent).toContain('承認待ち変更');
    expect(host.textContent).toContain('seki 管理コンソール');

    // Manual override to English.
    host.querySelector<HTMLButtonElement>('[data-testid="lang-btn-en"]')!.click();
    flushSync();
    expect(host.textContent).toContain('Pending Changes');

    // Clicking Auto restores browser-detected German.
    host.querySelector<HTMLButtonElement>('[data-testid="lang-btn-auto"]')!.click();
    flushSync();
    expect(host.textContent).toContain('Ausstehende Änderungen');
  });
});
