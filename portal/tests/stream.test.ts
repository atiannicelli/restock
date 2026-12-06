import { afterEach, describe, expect, it, vi } from 'vitest';
import type { AskEvent } from '../src/api/types';
import { followAnswer } from '../src/ask/stream';

function sse(events: { id: number; event: AskEvent }[], { end = true } = {}): Response {
  const encoder = new TextEncoder();
  const chunks = events.map(({ id, event }) => `event: ${event.type}\nid: ${id}\ndata: ${JSON.stringify(event)}\n\n`);
  // Pull-based so queued events are read before the simulated network error.
  const body = new ReadableStream<Uint8Array>({
    pull(controller) {
      const next = chunks.shift();
      if (next !== undefined) controller.enqueue(encoder.encode(next));
      else if (end) controller.close();
      else controller.error(new TypeError('network error'));
    },
  });
  return new Response(body, { status: 200, headers: { 'Content-Type': 'text/event-stream' } });
}

const start = { type: 'start', message_id: 'a1', model: 'm', user_message_id: 'u1' } as AskEvent;
const token = (text: string) => ({ type: 'token', message_id: 'a1', text }) as AskEvent;
const done = { type: 'done', message_id: 'a1', message: { id: 'a1' } } as unknown as AskEvent;
const noSleep = () => Promise.resolve();

afterEach(() => vi.unstubAllGlobals());

describe('followAnswer', () => {
  it('re-attaches from the last event id after the connection drops', async () => {
    const fetch = vi.fn().mockResolvedValue(sse([{ id: 3, event: token('world') }, { id: 4, event: done }]));
    vi.stubGlobal('fetch', fetch);
    const seen: AskEvent[] = [];
    const reconnects: number[] = [];
    const result = await followAnswer({
      sessionId: 's1',
      open: async () => sse([{ id: 1, event: start }, { id: 2, event: token('hello ') }], { end: false }),
      onEvent: (e) => seen.push(e),
      onReconnect: (n) => reconnects.push(n),
      signal: new AbortController().signal,
      sleep: noSleep,
    });
    expect(result).toBe('finished');
    expect(seen.map((e) => e.type)).toEqual(['start', 'token', 'token', 'done']);
    expect(reconnects).toEqual([1]);
    const [url, init] = fetch.mock.calls[0]!;
    expect(url).toBe('/api/v1/ask/sessions/s1/messages/a1/events');
    expect(new Headers(init.headers).get('Last-Event-ID')).toBe('2');
  });

  it('gives up when the answer no longer exists', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn().mockResolvedValue(
        new Response(JSON.stringify({ type: 'about:blank', title: 'Not found', status: 404, code: 'not_found' }), {
          status: 404,
          headers: { 'Content-Type': 'application/problem+json' },
        }),
      ),
    );
    const result = await followAnswer({
      sessionId: 's1',
      open: async () => sse([{ id: 1, event: start }]),
      onEvent: () => undefined,
      signal: new AbortController().signal,
      sleep: noSleep,
    });
    expect(result).toBe('lost');
  });

  it('stops when aborted', async () => {
    const controller = new AbortController();
    const result = await followAnswer({
      sessionId: 's1',
      open: async () => sse([{ id: 1, event: start }], { end: false }),
      onEvent: () => controller.abort(),
      signal: controller.signal,
      sleep: noSleep,
    });
    expect(result).toBe('aborted');
  });
});
