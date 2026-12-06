import { api, isAbort, isApiError } from '../api/client';
import { readAskEvents } from '../api/sse';
import type { AskEvent } from '../api/types';
import { isTerminal } from './reducer';

export type FollowResult = 'finished' | 'aborted' | 'lost';

export interface FollowOptions {
  sessionId: string;
  /** Opens the first stream: the `POST` of a new message, or a re-attach. Errors from it are thrown. */
  open: (signal: AbortSignal) => Promise<Response>;
  /** The assistant message id when it's already known, as it is when re-attaching. */
  messageId?: string;
  lastEventId?: string;
  onEvent: (event: AskEvent) => void;
  /** Called before each re-attach after the connection drops, with the attempt number from 1. */
  onReconnect?: (attempt: number) => void;
  signal: AbortSignal;
  maxAttempts?: number;
  sleep?: (ms: number, signal: AbortSignal) => Promise<void>;
}

function defaultSleep(ms: number, signal: AbortSignal): Promise<void> {
  return new Promise((resolve, reject) => {
    const timer = setTimeout(resolve, ms);
    signal.addEventListener(
      'abort',
      () => {
        clearTimeout(timer);
        reject(new DOMException('Aborted', 'AbortError'));
      },
      { once: true },
    );
  });
}

/**
 * Follows an answer's event stream to its `done` or `error` event. The answer keeps generating on the Mac when the
 * connection drops, so a dropped stream is re-attached from the last event id it delivered.
 */
export async function followAnswer(options: FollowOptions): Promise<FollowResult> {
  const { sessionId, signal, onEvent, maxAttempts = 30 } = options;
  const sleep = options.sleep ?? defaultSleep;
  let messageId = options.messageId;
  let lastEventId = options.lastEventId;
  let attempt = 0;

  let response: Response | null = await options.open(signal);

  for (;;) {
    try {
      if (response?.body) {
        for await (const { id, event } of readAskEvents(response.body, signal)) {
          if (id !== undefined) lastEventId = id;
          messageId = event.message_id;
          attempt = 0;
          onEvent(event);
          if (isTerminal(event)) return 'finished';
        }
      }
    } catch (err) {
      if (isAbort(err) || signal.aborted) return 'aborted';
    }
    if (signal.aborted) return 'aborted';
    if (!messageId || attempt >= maxAttempts) return 'lost';

    attempt += 1;
    options.onReconnect?.(attempt);
    try {
      await sleep(Math.min(500 * 2 ** (attempt - 1), 8000), signal);
      response = await api.answerEvents(sessionId, messageId, lastEventId, signal);
    } catch (err) {
      if (isAbort(err) || signal.aborted) return 'aborted';
      if (isApiError(err, 'not_found')) return 'lost';
      response = null;
    }
  }
}
