import { flushSync, mount, unmount } from 'svelte';
import { afterEach, describe, expect, it, vi } from 'vitest';
import type { Identity } from '../../types';
import { setLocale } from '../i18n.svelte';
import LoginView from './LoginView.svelte';

const mounted: Array<{ inst: Record<string, unknown>; host: HTMLElement }> = [];

afterEach(() => {
  while (mounted.length > 0) {
    const entry = mounted.pop()!;
    unmount(entry.inst);
    entry.host.remove();
  }
  window.history.replaceState(null, '', '/');
  vi.restoreAllMocks();
  setLocale('en');
});

async function flushMicrotasks(): Promise<void> {
  for (let i = 0; i < 6; i++) {
    await Promise.resolve();
  }
  flushSync();
}

const sampleIdentity: Identity = {
  subject: 'alice@EXAMPLE.COM',
  username: 'alice@EXAMPLE.COM',
  display_name: 'Alice Admin',
  role: 'admin',
  provider: 'spnego',
  issued_at: '2026-12-31T00:00:00Z',
  expires_at: '2026-12-31T08:00:00Z'
};

describe('LoginView SPNEGO UX', () => {
  it('calls onAuthenticated only when /auth/spnego returns 200 JSON', async () => {
    const onAuthenticated = vi.fn();
    vi.spyOn(globalThis, 'fetch').mockResolvedValue(
      new Response(JSON.stringify(sampleIdentity), {
        status: 200,
        headers: { 'Content-Type': 'application/json' }
      })
    );

    const host = document.createElement('div');
    document.body.appendChild(host);
    const inst = mount(LoginView, {
      target: host,
      props: { providers: { mode: 'spnego', oidc: false, spnego: true }, onAuthenticated }
    });
    flushSync();
    mounted.push({ inst: inst as Record<string, unknown>, host });

    host.querySelector<HTMLButtonElement>('[data-testid="spnego-login-btn"]')!.click();
    await flushMicrotasks();

    expect(globalThis.fetch).toHaveBeenCalledWith(
      '/auth/spnego',
      expect.objectContaining({
        method: 'GET',
        credentials: 'include',
        headers: { Accept: 'application/json' }
      })
    );
    expect(onAuthenticated).toHaveBeenCalledWith(sampleIdentity);
    expect(host.querySelector('[data-testid="login-error"]')).toBeNull();
  });

  it('shows helpful localized error feedback and never transitions on 401/403/503/network failure', async () => {
    const cases: Array<{ status?: number; body?: string; networkErr?: boolean; wantSub: string }> = [
      { status: 401, body: 'authentication required', wantSub: 'No Kerberos ticket' },
      { status: 401, body: 'NTLM authentication is not permitted', wantSub: 'NTLM fallback' },
      { status: 401, body: 'ticket expired', wantSub: 'rejected or expired' },
      { status: 403, body: 'forbidden', wantSub: 'not a member of an authorized seki AD role group' },
      { status: 503, body: 'directory unavailable', wantSub: 'temporarily unavailable' },
      { networkErr: true, wantSub: 'Could not reach the authentication endpoint' }
    ];

    for (const tc of cases) {
      const onAuthenticated = vi.fn();
      if (tc.networkErr) {
        vi.spyOn(globalThis, 'fetch').mockRejectedValue(new TypeError('Failed to fetch'));
      } else {
        vi.spyOn(globalThis, 'fetch').mockResolvedValue(new Response(tc.body, { status: tc.status }));
      }

      const host = document.createElement('div');
      document.body.appendChild(host);
      const inst = mount(LoginView, {
        target: host,
        props: { providers: { mode: 'both', oidc: true, spnego: true }, onAuthenticated }
      });
      flushSync();
      mounted.push({ inst: inst as Record<string, unknown>, host });

      const btn = host.querySelector<HTMLButtonElement>('[data-testid="spnego-login-btn"]')!;
      btn.click();
      await flushMicrotasks();

      expect(onAuthenticated).not.toHaveBeenCalled();
      const alert = host.querySelector('[data-testid="login-error"]');
      expect(alert?.textContent).toContain(tc.wantSub);
      expect(btn.className).toContain('border-rose-500/50');
    }
  });

  it('retains the current URL via ?next= on the Entra ID OIDC login link', () => {
    window.history.replaceState(null, '', '/terminals/0100');

    const host = document.createElement('div');
    document.body.appendChild(host);
    const inst = mount(LoginView, {
      target: host,
      props: { providers: { mode: 'oidc+spnego', oidc: true, spnego: true } }
    });
    flushSync();
    mounted.push({ inst: inst as Record<string, unknown>, host });

    const oidcLink = host.querySelector<HTMLAnchorElement>('[data-testid="oidc-login-link"]');
    expect(oidcLink).not.toBeNull();
    expect(oidcLink?.getAttribute('href')).toBe('/auth/login?next=%2Fterminals%2F0100');
  });
});
