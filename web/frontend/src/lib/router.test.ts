import { afterEach, describe, expect, it, vi } from 'vitest';
import { buildOIDCLoginHref, formatRoute, parseRoute, syncBrowserURL } from './router';

describe('URL router & OIDC return-URL retention', () => {
  afterEach(() => {
    vi.restoreAllMocks();
    window.history.replaceState(null, '', '/');
  });

  it('parses and formats section, selectedId, and door query filters', () => {
    expect(parseRoute('/')).toEqual({
      section: 'dashboard',
      selectedId: null,
      doorTerminalFilter: null,
      doorGroupFilter: null
    });

    const termRoute = parseRoute('/terminals/0100');
    expect(termRoute).toEqual({
      section: 'terminals',
      selectedId: '0100',
      doorTerminalFilter: null,
      doorGroupFilter: null
    });
    expect(formatRoute(termRoute)).toBe('/terminals/0100');

    const doorsRoute = parseRoute('/doors', '?terminal=Main%20Gate&group=2');
    expect(doorsRoute).toEqual({
      section: 'doors',
      selectedId: null,
      doorTerminalFilter: 'Main Gate',
      doorGroupFilter: '2'
    });
    expect(formatRoute(doorsRoute)).toBe('/doors?terminal=Main+Gate&group=2');

    expect(parseRoute('/unknown-section/123').section).toBe('dashboard');
  });

  it('syncs browser URL via pushState and replaceState without redundant entries', () => {
    syncBrowserURL(
      { section: 'pending', selectedId: 'chg-42', doorTerminalFilter: null, doorGroupFilter: null },
      false
    );
    expect(window.location.pathname).toBe('/pending/chg-42');

    syncBrowserURL(
      { section: 'doors', selectedId: null, doorTerminalFilter: 'AC-0100', doorGroupFilter: null },
      true
    );
    expect(window.location.pathname).toBe('/doors');
    expect(window.location.search).toBe('?terminal=AC-0100');
  });

  it('passes a plain structured-cloneable state object even when given a Proxy ($state)', () => {
    const pushSpy = vi.spyOn(window.history, 'pushState');
    const replaceSpy = vi.spyOn(window.history, 'replaceState');

    const proxiedPush = new Proxy(
      { section: 'terminals' as const, selectedId: '0100', doorTerminalFilter: null, doorGroupFilter: null },
      {}
    );
    syncBrowserURL(proxiedPush, false);
    expect(pushSpy).toHaveBeenCalledTimes(1);
    expect(() => structuredClone(pushSpy.mock.calls[0][0])).not.toThrow();

    const proxiedReplace = new Proxy(
      { section: 'dashboard' as const, selectedId: null, doorTerminalFilter: null, doorGroupFilter: null },
      {}
    );
    syncBrowserURL(proxiedReplace, true);
    expect(replaceSpy).toHaveBeenCalledTimes(1);
    expect(() => structuredClone(replaceSpy.mock.calls[0][0])).not.toThrow();
  });

  it('builds /auth/login?next=... preserving current path and query while avoiding /auth loops', () => {
    expect(buildOIDCLoginHref({ pathname: '/', search: '' })).toBe('/auth/login');
    expect(buildOIDCLoginHref({ pathname: '/auth/login', search: '' })).toBe('/auth/login');
    expect(buildOIDCLoginHref({ pathname: '/auth/oidc/callback', search: '?code=1' })).toBe('/auth/login');
    expect(buildOIDCLoginHref({ pathname: '/terminals/0100', search: '' })).toBe(
      '/auth/login?next=%2Fterminals%2F0100'
    );
    expect(buildOIDCLoginHref({ pathname: '/doors', search: '?terminal=AC-0100' })).toBe(
      '/auth/login?next=%2Fdoors%3Fterminal%3DAC-0100'
    );
  });
});
