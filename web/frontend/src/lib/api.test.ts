import { afterEach, describe, expect, it, vi } from 'vitest';
import { ApiError, api, setUnauthorizedListener } from './api';

describe('api client', () => {
  afterEach(() => {
    vi.restoreAllMocks();
    setUnauthorizedListener(null);
  });

  it('adds X-Seki-CSRF header on mutating requests and omits it on GET', async () => {
    const fetchMock = vi.fn().mockImplementation(async () =>
      new Response(JSON.stringify({ results: [] }), { status: 200, headers: { 'Content-Type': 'application/json' } })
    );
    vi.stubGlobal('fetch', fetchMock);

    await api.ping();
    const getInit = fetchMock.mock.calls[0][1] as RequestInit;
    expect((getInit.headers as Record<string, string>)['X-Seki-CSRF']).toBeUndefined();
    expect(getInit.credentials).toBe('same-origin');

    await api.probeTerminals('0000');
    const postInit = fetchMock.mock.calls[1][1] as RequestInit;
    expect(postInit.method).toBe('POST');
    expect((postInit.headers as Record<string, string>)['X-Seki-CSRF']).toBe('1');
  });

  it('parses JSON error payloads into ApiError and invokes unauthorized listener on 401', async () => {
    const on401 = vi.fn();
    setUnauthorizedListener(on401);
    vi.stubGlobal(
      'fetch',
      vi.fn().mockImplementation(async () =>
        new Response(JSON.stringify({ error: 'session expired' }), { status: 401 })
      )
    );

    await expect(api.terminals()).rejects.toThrowError(ApiError);
    await expect(api.terminals()).rejects.toMatchObject({ status: 401, message: 'session expired' });
    expect(on401).toHaveBeenCalledTimes(2);
  });

  it('coalesces concurrent identical GET requests', async () => {
    let resolveFetch!: (res: Response) => void;
    const fetchMock = vi.fn().mockImplementation(
      () =>
        new Promise<Response>((resolve) => {
          resolveFetch = resolve;
        })
    );
    vi.stubGlobal('fetch', fetchMock);

    const p1 = api.doors();
    const p2 = api.doors();
    expect(fetchMock).toHaveBeenCalledTimes(1);

    resolveFetch(new Response(JSON.stringify({ doors: [{ door_id: '0000', address: '@@', index: 0, gid: 0, did: 0, active: true, access_enabled: true, source: 'config' }] }), { status: 200 }));
    const [r1, r2] = await Promise.all([p1, p2]);
    expect(r1).toHaveLength(1);
    expect(r2).toHaveLength(1);
  });

  it('downloads diagnostic bundle with X-Seki-CSRF header and parses Content-Disposition filename', async () => {
    const fetchMock = vi.fn().mockImplementation(async () =>
      new Response(new Uint8Array([0x1f, 0x8b]), {
        status: 200,
        headers: {
          'Content-Type': 'application/gzip',
          'Content-Disposition': 'attachment; filename="seki-bundle-20261229-120000Z.tar.gz"'
        }
      })
    );
    vi.stubGlobal('fetch', fetchMock);

    const res = await api.downloadBundle(true);
    expect(fetchMock).toHaveBeenCalledWith(
      '/api/v1/debug/bundle?redact_pii=true',
      expect.objectContaining({
        method: 'POST',
        headers: { 'X-Seki-CSRF': '1' },
        credentials: 'same-origin'
      })
    );
    expect(res.filename).toBe('seki-bundle-20261229-120000Z.tar.gz');
    expect(res.blob.size).toBe(2);
  });
});
