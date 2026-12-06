import { describe, expect, it } from 'vitest';
import { readAskEvents, readServerSentEvents } from '../src/api/sse';

function streamOf(chunks: string[]): ReadableStream<Uint8Array> {
  const encoder = new TextEncoder();
  return new ReadableStream({
    start(controller) {
      for (const chunk of chunks) controller.enqueue(encoder.encode(chunk));
      controller.close();
    },
  });
}

async function collect<T>(gen: AsyncGenerator<T>): Promise<T[]> {
  const out: T[] = [];
  for await (const item of gen) out.push(item);
  return out;
}

describe('readServerSentEvents', () => {
  it('parses events split across chunks with mixed line endings', async () => {
    const events = await collect(
      readServerSentEvents(streamOf([': ping\r\n\r\nevent: tok', 'en\r\nid: 1\r', '\ndata: {"a":', '1}\r\n\r\n', 'id: 2\ndata: x\ndata: y\n\n'])),
    );
    expect(events).toEqual([
      { event: 'token', id: '1', data: '{"a":1}' },
      { event: 'message', id: '2', data: 'x\ny' },
    ]);
  });

  it('keeps the last id for events without one and flushes a final event without a blank line', async () => {
    const events = await collect(readServerSentEvents(streamOf(['id: 7\ndata: a\n\ndata: b\n'])));
    expect(events.map((e) => e.id)).toEqual(['7']);
    const ended = await collect(readServerSentEvents(streamOf(['id: 7\ndata: a\n\ndata: b\n\n'])));
    expect(ended).toEqual([
      { event: 'message', id: '7', data: 'a' },
      { event: 'message', id: '7', data: 'b' },
    ]);
  });
});

describe('readAskEvents', () => {
  it('skips data that is not JSON and fills type from the event name', async () => {
    const events = await collect(
      readAskEvents(streamOf(['event: token\nid: 1\ndata: not json\n\n', 'event: token\nid: 2\ndata: {"message_id":"m","text":"hi"}\n\n'])),
    );
    expect(events).toEqual([{ id: '2', event: { type: 'token', message_id: 'm', text: 'hi' } }]);
  });
});
