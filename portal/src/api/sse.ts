import type { AskEvent } from './types';

export interface ServerSentEvent {
  event: string;
  data: string;
  /** The last event id seen on the stream, as the HTML spec defines it. */
  id: string | undefined;
}

/**
 * Reads a `text/event-stream` body following the HTML spec's parsing rules: `\r\n`, `\r` or `\n` line endings,
 * comment lines that start with `:`, multi-line `data:` and an `id:` that persists until changed.
 */
export async function* readServerSentEvents(
  body: ReadableStream<Uint8Array>,
  signal?: AbortSignal,
): AsyncGenerator<ServerSentEvent> {
  const reader = body.getReader();
  const decoder = new TextDecoder();
  let buffer = '';
  let event = '';
  let data: string[] = [];
  let lastId: string | undefined;
  let pendingCR = false;

  const onAbort = () => void reader.cancel().catch(() => undefined);
  signal?.addEventListener('abort', onAbort, { once: true });

  function* takeLines(final: boolean): Generator<string> {
    let start = 0;
    for (let i = 0; i < buffer.length; i++) {
      const ch = buffer[i];
      if (ch === '\n' && pendingCR) {
        pendingCR = false;
        start = i + 1;
        continue;
      }
      pendingCR = false;
      if (ch === '\r' || ch === '\n') {
        yield buffer.slice(start, i);
        if (ch === '\r') pendingCR = true;
        start = i + 1;
      }
    }
    buffer = buffer.slice(start);
    if (final && buffer) {
      yield buffer;
      buffer = '';
    }
  }

  function* processLine(line: string): Generator<ServerSentEvent> {
    if (line === '') {
      if (data.length) yield { event: event || 'message', data: data.join('\n'), id: lastId };
      event = '';
      data = [];
      return;
    }
    if (line.startsWith(':')) return;
    const colon = line.indexOf(':');
    const field = colon === -1 ? line : line.slice(0, colon);
    let value = colon === -1 ? '' : line.slice(colon + 1);
    if (value.startsWith(' ')) value = value.slice(1);
    if (field === 'event') event = value;
    else if (field === 'data') data.push(value);
    else if (field === 'id' && !value.includes('\0')) lastId = value;
  }

  try {
    for (;;) {
      const { value, done } = await reader.read();
      if (done) break;
      buffer += decoder.decode(value, { stream: true });
      for (const line of takeLines(false)) yield* processLine(line);
    }
    buffer += decoder.decode();
    for (const line of takeLines(true)) yield* processLine(line);
  } finally {
    signal?.removeEventListener('abort', onAbort);
    reader.releaseLock();
  }
}

export interface AskStreamEvent {
  id: string | undefined;
  event: AskEvent;
}

/** Parses each server-sent event's `data` as an AskEvent, skipping events that aren't valid JSON. */
export async function* readAskEvents(body: ReadableStream<Uint8Array>, signal?: AbortSignal): AsyncGenerator<AskStreamEvent> {
  for await (const sse of readServerSentEvents(body, signal)) {
    let parsed: AskEvent;
    try {
      parsed = JSON.parse(sse.data) as AskEvent;
    } catch {
      continue;
    }
    if (!parsed || typeof parsed !== 'object') continue;
    if (!parsed.type && sse.event) (parsed as { type: string }).type = sse.event;
    yield { id: sse.id, event: parsed };
  }
}
