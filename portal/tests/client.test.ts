import { afterEach, describe, expect, it, vi } from 'vitest';
import { buildUrl, isApiError, request, type ApiError } from '../src/api/client';

function json(status: number, body: unknown, headers: Record<string, string> = {}): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { 'Content-Type': 'application/problem+json', ...headers },
  });
}

afterEach(() => vi.unstubAllGlobals());

describe('buildUrl', () => {
  it('drops empty values and joins arrays with commas', () => {
    expect(buildUrl('/places/search', { q: 'water', lat: 44.5, lon: null, groups: ['places', 'addresses'], empty: '' })).toBe(
      '/api/v1/places/search?q=water&lat=44.5&groups=places%2Caddresses',
    );
    expect(buildUrl('/status', { groups: [] })).toBe('/api/v1/status');
  });
});

describe('request', () => {
  it('retries once when the Ask client cookie is missing', async () => {
    const fetch = vi
      .fn()
      .mockResolvedValueOnce(json(401, { type: 'about:blank', title: 'Client required', status: 401, code: 'client_required' }))
      .mockResolvedValueOnce(new Response('{"ok":true}', { status: 200 }));
    vi.stubGlobal('fetch', fetch);
    const res = await request('/ask/sessions');
    expect(await res.json()).toEqual({ ok: true });
    expect(fetch).toHaveBeenCalledTimes(2);
  });

  it('throws problems as ApiError with Retry-After', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn().mockResolvedValue(
        json(503, { type: 'about:blank', title: 'Busy', status: 503, code: 'queue_full', detail: 'Try again soon' }, { 'Retry-After': '12' }),
      ),
    );
    const err = await request('/ask/sessions/x/messages', { method: 'POST', json: {} }).catch((e: unknown) => e);
    expect(isApiError(err, 'queue_full')).toBe(true);
    expect((err as ApiError).retryAfter).toBe(12);
    expect((err as ApiError).message).toBe('Try again soon');
  });

  it('turns a non-JSON failure into a generic problem', async () => {
    vi.stubGlobal('fetch', vi.fn().mockResolvedValue(new Response('<html>bad gateway</html>', { status: 502, statusText: 'Bad Gateway' })));
    const err = (await request('/status').catch((e: unknown) => e)) as ApiError;
    expect(err.status).toBe(502);
    expect(err.code).toBe('internal');
    expect(err.message).toBe('Bad Gateway');
  });
});
